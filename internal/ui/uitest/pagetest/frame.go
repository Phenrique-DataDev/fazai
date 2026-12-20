//go:build !windows

package pagetest

import (
	"errors"
	"fmt"
	"image/color"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// marker fills the simulated sidebar. It exists only in these tests: a fixed, exact color
// in a known place proves a capture shows this window at its place and size.
var marker = color.RGBA{R: 30, G: 36, B: 48, A: 255}

// markerTol absorbs rounding in the software renderer; a solid fill is otherwise exact.
const markerTol = 2

// probe is a logical point relative to the output's origin and whether the marker must
// (or must not) be there.
type probe struct {
	x, y   float64
	marker bool
}

// sidebarProbes: the marker spans the full height of the sidebar column, up to its last
// logical pixel, and is gone at the first panel pixel, so the spacer is exactly
// style.SidebarW wide.
func sidebarProbes(out desktop.Output) []probe {
	w, h := float64(style.SidebarW), out.Logical.H
	return []probe{
		{w / 2, 4, true},
		{w / 2, h / 2, true},
		{w / 2, h - 4, true},
		{1, h / 2, true},
		{w - 1, h / 2, true},
		{w, h / 2, false},
	}
}

// checkFrame proves c is a full-size capture of out showing the page window placed by
// Show: the output and geometry are the layout's, the image has the output's native pixel
// size, and the sidebar marker is where it belongs and nowhere right of it.
func checkFrame(c desktop.Capture, out desktop.Output) error {
	if c.Output.Name != out.Name || c.Output.Logical != out.Logical || c.Output.Scale != out.Scale {
		return fmt.Errorf("captured %s %+v @%v, want %s %+v @%v", c.Output.Name, c.Output.Logical,
			c.Output.Scale, out.Name, out.Logical, out.Scale)
	}
	if err := uitest.CheckFullSize(c); err != nil {
		return err
	}
	var bad []string
	for _, p := range sidebarProbes(out) {
		at := desktop.Point{X: out.Logical.X + p.x, Y: out.Logical.Y + p.y}
		px, err := uitest.CapturePixel(c, at)
		if err != nil {
			bad = append(bad, err.Error())
			continue
		}
		got := c.Image.RGBAAt(px.X, px.Y)
		if is := uitest.Near(got, marker, markerTol); is != p.marker {
			want := "the sidebar marker"
			if !p.marker {
				want = "not the sidebar marker"
			}
			bad = append(bad, fmt.Sprintf("%s at %v (pixel %v) is %v, want %s %v", out.Name, at, px, got, want, marker))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

// sameFrame: b repeats a pixel for pixel, so the compositor had presented the settled
// frame before the first of the two was taken.
func sameFrame(a, b desktop.Capture) error {
	if a.Image == nil || b.Image == nil {
		return errors.New("stable check of a missing image")
	}
	n, err := uitest.DiffPixels(a.Image, b.Image, a.Image.Bounds(), 0)
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%s still changing: %d pixels differ between consecutive frames", a.Output.Name, n)
	}
	return nil
}
