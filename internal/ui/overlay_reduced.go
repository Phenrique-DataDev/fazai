//go:build !windows

package ui

// setReduced switches reduced motion for the rings. It touches the scene only: lifetimes,
// deadlines and draw lists stay as they are, so nothing is reconciled, and a canvas already
// ticking for a ring samples the change on its next frame. Canvas intent is untouched, so a
// capture keeps its canvases unmapped. Inert after close.
func (h *overlayHost) setReduced(on bool) {
	if h.closed {
		return
	}
	h.model.SetReduced(on)
}
