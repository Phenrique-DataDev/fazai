//go:build linux

package hud

import (
	"github.com/diamondburned/gotk4/pkg/cairo"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
)

// restoreInputRegion reads the capsule bounds as last laid out. Motion keeps h.region
// current even while suppression stops writes, so restoration does not reuse the bounds the
// capsule had when the pass started.
func (h *HUD) restoreInputRegion() (*cairo.Region, error) {
	return capsuleInputRegion(h.region)
}

func capsuleInputRegion(r layout.Rect) (*cairo.Region, error) {
	if r.Empty() {
		return cairo.RegionCreate()
	}
	// CreateRectangle ignores its receiver: it wraps cairo_region_create_rectangle.
	return (*cairo.Region)(nil).CreateRectangle(cairo.RectangleNew(r.X, r.Y, r.W, r.H))
}
