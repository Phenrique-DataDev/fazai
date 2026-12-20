//go:build !windows

package hud

// SetReduced switches reduced motion, as the host's one watch on the desktop's animation
// setting reports it. The pose holds the setting; the dot field follows it. A capsule on
// screen takes it at once: a morph lands at its target on the next frame and a fade finishes
// short, from where it is. It never maps or unmaps the window, so a capsule hidden for a
// capture stays hidden. Must be called on the GTK main thread; inert after Close.
func (h *HUD) SetReduced(on bool) {
	if h.closed || h.pose.Reduced == on {
		return
	}
	h.pose.SetReduced(on)
	h.field.SetReduced(on)
	if h.pose.Gone() {
		return
	}
	h.present()
	h.animate()
}
