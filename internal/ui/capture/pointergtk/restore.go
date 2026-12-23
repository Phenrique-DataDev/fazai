//go:build linux

package pointergtk

import (
	"errors"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

// RestoreNormal is the RestoreRegion callback for an ordinary GTK toplevel. There is no
// public getter for GtkWindow's decorated hit shape (the visible window plus resize edges,
// not the transparent shadow), so instead of mirroring its offsets this queues a real
// allocation and layout; GtkWindow reinstalls the exact region itself before the
// participant's confirmed commit. Returning a nil region leaves GDK's default in place
// until that same-frame layout replaces it.
func RestoreNormal(win *gtk.Window) (*cairo.Region, error) {
	if win == nil {
		return nil, errors.New("pointergtk: restore needs a GTK window")
	}
	win.QueueAllocate()
	native := win.Widget.Native()
	if native == nil {
		return nil, nil
	}
	surface := native.Surface()
	if surface == nil {
		return nil, nil
	}
	gdk.BaseSurface(surface).RequestLayout()
	return nil, nil
}
