package tools

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"math"
	"testing"
)

// referenceScaleDown is the straightforward area filter scaleDown replaced: every destination
// pixel recomputes its footprint and reads through RGBAAt. scaleDown must match it byte for byte.
func referenceScaleDown(src *image.RGBA, maxEdge int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	long := max(sw, sh)
	if long <= maxEdge {
		return src
	}
	f := float64(maxEdge) / float64(long)
	dw := max(1, int(math.Round(float64(sw)*f)))
	dh := max(1, int(math.Round(float64(sh)*f)))
	rx := float64(sw) / float64(dw)
	ry := float64(sh) / float64(dh)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := float64(y)*ry, math.Min(float64(y+1)*ry, float64(sh))
		sy0, sy1 := int(math.Floor(y0)), min(int(math.Ceil(y1)), sh)
		for x := 0; x < dw; x++ {
			x0, x1 := float64(x)*rx, math.Min(float64(x+1)*rx, float64(sw))
			sx0, sx1 := int(math.Floor(x0)), min(int(math.Ceil(x1)), sw)
			var rr, gg, bb, aa, tot float64
			for sy := sy0; sy < sy1; sy++ {
				wy := math.Min(y1, float64(sy+1)) - math.Max(y0, float64(sy))
				if wy <= 0 {
					continue
				}
				for sx := sx0; sx < sx1; sx++ {
					wx := math.Min(x1, float64(sx+1)) - math.Max(x0, float64(sx))
					w := wx * wy
					if w <= 0 {
						continue
					}
					c := src.RGBAAt(b.Min.X+sx, b.Min.Y+sy)
					rr += float64(c.R) * w
					gg += float64(c.G) * w
					bb += float64(c.B) * w
					aa += float64(c.A) * w
					tot += w
				}
			}
			if tot > 0 {
				dst.SetRGBA(x, y, color.RGBA{R: uint8(rr/tot + 0.5), G: uint8(gg/tot + 0.5), B: uint8(bb/tot + 0.5), A: uint8(aa/tot + 0.5)})
			}
		}
	}
	return dst
}

// noisy fills an image with a deterministic pattern that has sharp edges and translucent pixels,
// so rounding differences in the filter would show.
func noisy(r image.Rectangle) *image.RGBA {
	img := image.NewRGBA(r)
	s := uint32(2463534242)
	for i := range img.Pix {
		s ^= s << 13
		s ^= s >> 17
		s ^= s << 5
		img.Pix[i] = uint8(s >> 24)
	}
	return img
}

func TestScaleDownMatchesReferenceFilter(t *testing.T) {
	cases := []struct {
		name    string
		r       image.Rectangle
		maxEdge int
	}{
		{"1080p", image.Rect(0, 0, 1920, 1080), 1280},
		{"odd sizes", image.Rect(0, 0, 1283, 721), 1280},
		{"tall", image.Rect(0, 0, 700, 3001), 1280},
		{"4x", image.Rect(0, 0, 5120, 40), 1280},
		{"one pixel out", image.Rect(0, 0, 3, 1), 1},
		{"offset bounds", image.Rect(37, -11, 37+1999, -11+1003), 1280},
		{"small edge", image.Rect(0, 0, 1000, 1000), 7},
	}
	for _, c := range cases {
		src := noisy(c.r)
		if c.name == "offset bounds" {
			src = noisy(image.Rect(0, -20, 2100, 1100)).SubImage(c.r).(*image.RGBA)
		}
		got, err := scaleDown(context.Background(), src, c.maxEdge)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want := referenceScaleDown(src, c.maxEdge)
		if got.Bounds() != want.Bounds() || got.Stride != want.Stride || !bytes.Equal(got.Pix, want.Pix) {
			t.Fatalf("%s: scaleDown differs from the reference filter (bounds %v vs %v)", c.name, got.Bounds(), want.Bounds())
		}
	}
}

func TestScaleDownLeavesSourceUntouched(t *testing.T) {
	src := noisy(image.Rect(0, 0, 1500, 900))
	before := bytes.Clone(src.Pix)
	if _, err := scaleDown(context.Background(), src, 1280); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(src.Pix, before) {
		t.Fatal("scaleDown wrote to its source")
	}
}
