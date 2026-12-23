package macos

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// display is one active display as macOS lists it.
type display struct {
	id     uint32
	uuid   string // survives restarts and other ports; "" when macOS has none
	bounds desktop.Rect
	// modeW and pixelW are the width of the current mode in points and in pixels, 0 when unknown.
	modeW, pixelW float64
	main          bool
	mirrors       uint32 // the display this one repeats, 0 for none
}

// screenOutput is one output of the layout with what capturing it takes.
type screenOutput struct {
	desktop.Output
	id     uint32
	w, h   int // native pixels, as displayed
	isMain bool
}

const (
	// maxCaptureSide and maxCapturePixels bound one capture: 1 GiB of RGBA.
	maxCaptureSide   = 1 << 15
	maxCapturePixels = 1 << 28
)

// layout turns the displays into outputs, left to right and then top to bottom. A display that
// repeats another shows nothing of its own and is left out. labels are the names people know the
// displays by, where known.
func layout(ds []display, labels map[uint32]string) []screenOutput {
	var out []screenOutput
	var kept []display
	for _, d := range ds {
		if d.mirrors != 0 || !usable(d.bounds) {
			continue
		}
		// A software mirror may be listed as a display of its own in the same place. macOS lists
		// the main one first.
		same := false
		for _, k := range kept {
			same = same || k.bounds == d.bounds
		}
		if same {
			continue
		}
		scale := scaleOf(d)
		w, h := math.Round(d.bounds.W*scale), math.Round(d.bounds.H*scale)
		if w > maxCaptureSide || h > maxCaptureSide || w*h > maxCapturePixels {
			continue
		}
		kept = append(kept, d)
		out = append(out, screenOutput{
			Output: desktop.Output{Label: labels[d.id], Logical: d.bounds, Scale: scale},
			id:     d.id, w: int(w), h: int(h), isMain: d.main,
		})
	}
	for i, n := range names(kept) {
		out[i].Name = n
		if out[i].Label == "" {
			out[i].Label = n
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Logical, out[j].Logical
		if a.X != b.X {
			return a.X < b.X
		}
		return a.Y < b.Y
	})
	return out
}

func usable(r desktop.Rect) bool {
	for _, v := range []float64{r.X, r.Y, r.W, r.H} {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1<<20 {
			return false
		}
	}
	return r.W >= 1 && r.H >= 1
}

// scaleOf is how many pixels a point of the display has. It is a ratio of the mode alone: the
// bounds of a display turned by 90 degrees have their sides swapped, and the mode's may not. Without
// a usable mode it is 1, which only makes captures coarser.
func scaleOf(d display) float64 {
	s := d.pixelW / d.modeW
	if d.modeW <= 0 || math.IsNaN(s) || s < 0.25 || s > 8 {
		return 1
	}
	return s
}

// names gives each display a short name that stays the same across restarts and rearrangements,
// from the UUID macOS keeps for it. Two displays with the same short name get their whole UUID, and
// their number too when even that is equal.
func names(ds []display) []string {
	short := func(d display) string {
		u := strings.ToLower(d.uuid)
		if len(u) < 8 {
			return fmt.Sprintf("display-id%d", d.id)
		}
		return "display-" + u[:8]
	}
	long := func(d display) string { return "display-" + strings.ToLower(d.uuid) }
	full := func(d display) string { return fmt.Sprintf("%s-id%d", long(d), d.id) }
	out := make([]string, len(ds))
	for i, d := range ds {
		out[i] = short(d)
		for _, next := range []func(display) string{long, full} {
			clash := false
			for j, o := range ds {
				clash = clash || (j != i && (short(o) == out[i] || long(o) == out[i]))
			}
			if !clash {
				break
			}
			out[i] = next(d)
		}
	}
	return out
}

// outputOf returns the name of the output that shows most of r, "" for none.
func outputOf(outs []screenOutput, r desktop.Rect) string {
	name, most := "", 0.0
	for _, o := range outs {
		l := o.Logical
		w := min(r.X+r.W, l.X+l.W) - max(r.X, l.X)
		h := min(r.Y+r.H, l.Y+l.H) - max(r.Y, l.Y)
		if w > 0 && h > 0 && w*h > most {
			name, most = o.Name, w*h
		}
	}
	return name
}

// markFocused marks the output named focused, or the main display when that is unknown.
func markFocused(outs []screenOutput, focused string) {
	found := false
	for i := range outs {
		outs[i].Focused = focused != "" && outs[i].Name == focused
		found = found || outs[i].Focused
	}
	if !found {
		for i := range outs {
			outs[i].Focused = outs[i].isMain
		}
	}
}

// pickOutput returns the output named name, or for "" the focused one, or the first when none is.
// A name that is not listed (a display just unplugged) is an error, never another display.
func pickOutput(outs []screenOutput, name string) (screenOutput, error) {
	if len(outs) == 0 {
		return screenOutput{}, errNoDisplays
	}
	for _, o := range outs {
		if (name == "" && o.Focused) || (name != "" && o.Name == name) {
			return o, nil
		}
	}
	if name != "" {
		return screenOutput{}, fmt.Errorf("macos: no output named %q", name)
	}
	return outs[0], nil
}
