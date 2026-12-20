package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func screenshotDef() *toolDef {
	return &toolDef{
		name: "screenshot",
		desc: "Take a screenshot of one output (monitor) and see what is on it. Returns an image " +
			"plus an inventory of every output. Pointer tools (click, drag, scroll, move) take " +
			"coordinates as pixels in the returned image: (0,0) is its top-left corner.",
		args: []argSpec{
			{name: "output", typ: "string", desc: "Output name to capture (see the inventory); default: the focused output"},
		},
		prepare: prepareScreenshot,
	}
}

func prepareScreenshot(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
	want := argStr(args, "output")
	gen := r.generation()
	return Prepared{
		Step: core.Step{Tool: "screenshot", Title: "Looking at the screen"},
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			if r.deps.Screen == nil {
				return mcp.CallResult{}, errors.New("tools: screen is unavailable")
			}
			if r.generation() != gen {
				return mcp.CallResult{}, errors.New("tools: conversation reset since this call was prepared; prepare again")
			}
			var outs []desktop.Output
			var cap desktop.Capture
			err := r.deps.Overlay.HideForCapture(ctx, func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				var err error
				if outs, err = r.deps.Screen.Outputs(ctx); err != nil {
					return fmt.Errorf("list outputs: %w", err)
				}
				name := want
				if name == "" {
					name = focusedOutput(outs)
				}
				if name != "" && findOutput(outs, name) == nil {
					return fmt.Errorf("no output %q", name)
				}
				if cap, err = r.deps.Screen.Capture(ctx, name); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			if err := checkCapture(outs, cap, want); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			img, err := scaleDown(ctx, cap.Image, maxImageEdge)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			var buf bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			if err := enc.Encode(&buf, img); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: encode screenshot: %w", err)
			}
			ib := img.Bounds()
			if err := r.recordShot(ctx, gen, cap.Output.Name, shot{
				rect: cap.Output.Logical, scale: cap.Output.Scale, w: ib.Dx(), h: ib.Dy(),
			}); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			return mcp.CallResult{Content: []mcp.Content{
				{Type: "text", Text: inventory(outs, cap.Output, ib)},
				{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/png"},
			}}, nil
		},
	}, nil
}

// checkCapture rejects a capture that is not exactly the requested output, is missing from the
// inventory, has unusable geometry, or carries empty or missing pixels.
func checkCapture(outs []desktop.Output, cap desktop.Capture, want string) error {
	if cap.Image == nil || cap.Image.Bounds().Empty() {
		return errors.New("empty capture")
	}
	if want != "" && cap.Output.Name != want {
		return fmt.Errorf("asked for output %q but captured %q", want, cap.Output.Name)
	}
	o := findOutput(outs, cap.Output.Name)
	if o == nil {
		return fmt.Errorf("captured output %q is not in the output inventory", cap.Output.Name)
	}
	if o.Logical != cap.Output.Logical || o.Scale != cap.Output.Scale {
		return fmt.Errorf("output %q geometry changed mid-capture", cap.Output.Name)
	}
	r := cap.Output.Logical
	if !(r.W > 0) || !(r.H > 0) || !finiteAll(r.X, r.Y, r.W, r.H) {
		return fmt.Errorf("output %q has invalid logical rectangle %v", cap.Output.Name, r)
	}
	if !(cap.Output.Scale > 0) || math.IsNaN(cap.Output.Scale) || math.IsInf(cap.Output.Scale, 0) {
		return fmt.Errorf("output %q has invalid scale %v", cap.Output.Name, cap.Output.Scale)
	}
	return nil
}

func finiteAll(v ...float64) bool {
	for _, f := range v {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

func findOutput(outs []desktop.Output, name string) *desktop.Output {
	for i := range outs {
		if outs[i].Name == name {
			return &outs[i]
		}
	}
	return nil
}

func focusedOutput(outs []desktop.Output) string {
	for _, o := range outs {
		if o.Focused {
			return o.Name
		}
	}
	if len(outs) > 0 {
		return outs[0].Name
	}
	return ""
}

// inventory describes every output and the returned image's pixel convention.
func inventory(outs []desktop.Output, imaged desktop.Output, ib image.Rectangle) string {
	var b strings.Builder
	b.WriteString("Outputs:\n")
	for _, o := range outs {
		fmt.Fprintf(&b, "- %s", o.Name)
		if o.Label != "" && o.Label != o.Name {
			fmt.Fprintf(&b, " (%s)", o.Label)
		}
		fmt.Fprintf(&b, ": logical rect (%g,%g) %gx%g", o.Logical.X, o.Logical.Y, o.Logical.W, o.Logical.H)
		if o.Focused {
			b.WriteString(", focused")
		}
		if o.Name == imaged.Name {
			b.WriteString(", this image")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "The image is %dx%d pixels of output %s. Give coordinates as pixels in this image: (0,0) is the top-left, (%d,%d) the bottom-right corner.\n",
		ib.Dx(), ib.Dy(), imaged.Name, ib.Dx()-1, ib.Dy()-1)
	return b.String()
}

// scaleDown returns src unchanged when its long edge already fits, else an aspect-preserving
// downscale to maxEdge by area averaging over independent x/y source ratios, with sampling
// bounded to the source rect. Checks ctx once per row so a cancel aborts promptly.
//
// Speed: the x footprint of every destination column (first source column and per-column
// weights) depends only on x, so it is computed once instead of once per row; pixels are read
// straight from Pix; rows are split across CPUs. Each pixel still sums the same terms in the same
// order (w = wx*wy, then R*w), so the result is bit-identical to the straightforward filter.
func scaleDown(ctx context.Context, src *image.RGBA, maxEdge int) (*image.RGBA, error) {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	long := max(sw, sh)
	if long <= maxEdge {
		return src, nil
	}
	f := float64(maxEdge) / float64(long)
	dw := max(1, int(math.Round(float64(sw)*f)))
	dh := max(1, int(math.Round(float64(sh)*f)))
	// Independent ratios: rounded odd dimensions make sw/dw and sh/dh differ slightly from f.
	rx := float64(sw) / float64(dw)
	ry := float64(sh) / float64(dh)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))

	cols := make([]span, dw)
	var colW []float64 // one backing array for every column's weights
	for x := range cols {
		x0, x1 := float64(x)*rx, math.Min(float64(x+1)*rx, float64(sw))
		cols[x], colW = footprint(colW, x0, x1, sw)
	}

	var next atomic.Int64
	var failed atomic.Bool
	row := func() {
		var rowW []float64 // reused by every row this worker filters
		for {
			y := int(next.Add(1) - 1)
			if y >= dh || failed.Load() {
				return
			}
			if ctx.Err() != nil {
				failed.Store(true)
				return
			}
			y0, y1 := float64(y)*ry, math.Min(float64(y+1)*ry, float64(sh))
			var r span
			r, rowW = footprint(rowW[:0], y0, y1, sh)
			out := dst.Pix[y*dst.Stride : y*dst.Stride+dw*4]
			for x, c := range cols {
				var rr, gg, bb, aa, tot float64
				for j, wy := range r.w {
					if wy <= 0 {
						continue
					}
					line := src.Pix[src.PixOffset(b.Min.X, b.Min.Y+r.first+j):]
					for i, wx := range c.w {
						w := wx * wy
						if w <= 0 {
							continue
						}
						p := line[(c.first+i)*4 : (c.first+i)*4+4 : (c.first+i)*4+4]
						rr += float64(p[0]) * w
						gg += float64(p[1]) * w
						bb += float64(p[2]) * w
						aa += float64(p[3]) * w
						tot += w
					}
				}
				if tot > 0 {
					o := out[x*4 : x*4+4 : x*4+4]
					o[0] = uint8(rr/tot + 0.5)
					o[1] = uint8(gg/tot + 0.5)
					o[2] = uint8(bb/tot + 0.5)
					o[3] = uint8(aa/tot + 0.5)
				}
			}
		}
	}
	workers := min(runtime.GOMAXPROCS(0), dh, maxScaleWorkers)
	var wg sync.WaitGroup
	for range workers - 1 {
		wg.Go(row)
	}
	row()
	wg.Wait()
	if failed.Load() {
		return nil, ctx.Err()
	}
	return dst, nil
}

// maxScaleWorkers caps the goroutines one screenshot uses: past a few the memory bandwidth, not
// the arithmetic, limits the filter, and the rest of the desktop keeps its CPUs.
const maxScaleWorkers = 8

// span is the source footprint of one destination column or row: the first source index and the
// coverage weight of each source index from there.
type span struct {
	first int
	w     []float64
}

// footprint is the per-pixel weight computation of the area filter, done once per column or row:
// the overlap of [s, s+1) with [a0, a1), for s from floor(a0) to ceil(a1) bounded to n. The weights
// are appended to buf, which is returned grown; the span keeps a full slice expression, so a later
// append never writes over it.
func footprint(buf []float64, a0, a1 float64, n int) (span, []float64) {
	s0, s1 := int(math.Floor(a0)), min(int(math.Ceil(a1)), n)
	start := len(buf)
	for s := s0; s < s1; s++ {
		buf = append(buf, math.Min(a1, float64(s+1))-math.Max(a0, float64(s)))
	}
	return span{first: s0, w: buf[start:len(buf):len(buf)]}, buf
}
