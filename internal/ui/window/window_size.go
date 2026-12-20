//go:build !windows

package window

import (
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// The size the window opens at on a roomy display, in logical px.
const (
	openW = 960
	openH = 650
)

// screenMargin is kept free around the window on each axis when the display is too small
// for the open size, so the compositor can still center it with some desktop around it.
const screenMargin = style.Space48

// monitorSize is one monitor's logical size.
type monitorSize struct{ w, h int }

// fitSize is the size the window maps at: want (openW x openH the first time, then the
// size it had when it was last unmapped, whatever the user resized it to), capped per axis
// by the smallest monitor less screenMargin, so it fits on whichever output the compositor
// picks. A monitor too small to spare the margin caps at its own size; tiny screens get a
// tiny window rather than one larger than the screen. Monitors with no size are ignored,
// and so is a want with no size, which means the open size.
func fitSize(want monitorSize, mons []monitorSize) (w, h int) {
	w, h = want.w, want.h
	if w <= 0 || h <= 0 {
		w, h = openW, openH
	}
	for _, m := range mons {
		if m.w <= 0 || m.h <= 0 {
			continue
		}
		w = min(w, capAxis(m.w))
		h = min(h, capAxis(m.h))
	}
	return w, h
}

func capAxis(size int) int {
	if size > 2*screenMargin {
		return size - screenMargin
	}
	return size
}

// displayMonitors lists the logical size of every monitor of d.
func displayMonitors(d *gdk.Display) []monitorSize {
	if d == nil {
		return nil
	}
	list := d.Monitors()
	if list == nil {
		return nil
	}
	n := list.NItems()
	out := make([]monitorSize, 0, n)
	for i := uint(0); i < n; i++ {
		obj := list.Item(i)
		if obj == nil {
			continue
		}
		g := (&gdk.Monitor{Object: obj}).Geometry()
		if g == nil {
			continue
		}
		out = append(out, monitorSize{g.Width(), g.Height()})
	}
	return out
}
