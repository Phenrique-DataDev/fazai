//go:build linux

package window

import (
	"github.com/diamondburned/gotk4/pkg/cairo"

	"github.com/nathabonfim59/fazai/internal/ui/capture/pointergtk"
)

// restoreInputRegion hands normal hit testing back to GTK through the shared normal-window
// restore helper: GtkWindow owns the exact decorated shape, so nothing here mirrors its
// shadow or resize offsets.
func (w *Window) restoreInputRegion() (*cairo.Region, error) {
	return pointergtk.RestoreNormal(w.win)
}
