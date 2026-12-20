//go:build !windows

package ui

import (
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/hud"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// The HUD and the canvases share the overlay layer, so both cover fullscreen windows, and a
// layer surface stacks above everything already mapped on its layer when it maps. Canvases
// map whenever an annotation first reaches an output and again after every capture, in an
// order the capture coordinator does not fix, so the host keeps the HUD readable two ways:
//
//   - every canvas leaves the capsule, and a style.Space8 margin round it, clear: on the
//     HUD's own monitor only, matched by identity, so other outputs stay dim at the same
//     local coordinates;
//   - when a canvas mapped after the HUD, one queued raise maps the HUD again on top. Every
//     canvas map of one main-loop iteration shares it, and it checks the order when it runs:
//     a HUD that mapped last in the meantime is left alone, and its own remap counts as its
//     latest map, so a raise never asks for another.

// hudTracker is what the overlay needs from the HUD. *hud.HUD implements it.
type hudTracker interface {
	Track(placed func(hud.Placement), mapped func())
	Raise() bool
}

var _ hudTracker = (*hud.HUD)(nil)

// hudStack is the host's view of the HUD. GTK main thread only.
type hudStack struct {
	hud hudTracker // bound at activation, before any canvas can map
	// soon, called with a zero delay, runs fn once on the main thread before the next frame
	// is drawn, so the HUD's remap lands with the canvases that caused it.
	soon afterFunc

	at  hud.Placement // as the HUD last reported it
	key string        // the output the cut-out is on, "" when none

	// Map order: seq counts every map seen; canvasSeq and hudSeq are the latest of each.
	seq, canvasSeq, hudSeq uint64
	pending                func() // cancels the queued raise, nil when none is queued
}

// close drops a queued raise.
func (s *hudStack) close() {
	if s.pending != nil {
		cancel := s.pending
		s.pending = nil
		cancel()
	}
}

// bindHUD starts following t.
func (h *overlayHost) bindHUD(t hudTracker) {
	h.stack.hud = t
	t.Track(h.hudPlaced, h.hudMapped)
}

// hudPlaced moves the cut-out to where the HUD now is, touching only the outputs it leaves
// and reaches: during a morph this runs every frame.
func (h *overlayHost) hudPlaced(p hud.Placement) {
	if h.closed {
		return
	}
	h.stack.at = p
	key, r := h.cutOut()
	old := h.stack.key
	h.stack.key = key
	if old != key {
		h.exclude(old, desktop.Rect{})
	}
	h.exclude(key, r)
}

// recut applies the cut-out to every output, after the output list changed.
func (h *overlayHost) recut() {
	key, r := h.cutOut()
	h.stack.key = key
	for name := range h.outs {
		if name == key {
			h.exclude(name, r)
		} else {
			h.exclude(name, desktop.Rect{})
		}
	}
}

// cutOut is the output and area the HUD needs kept clear, "" when it is gone or on no output
// the host draws. The capsule is placed on the output's current size, so a monitor resized
// under a still HUD moves the cut-out with the compositor's centring.
func (h *overlayHost) cutOut() (string, desktop.Rect) {
	p := h.stack.at
	key, ok := h.set.MonitorKey(p.Monitor) // the zero Placement has no monitor
	st := h.outs[key]
	if !ok || st == nil {
		return "", desktop.Rect{}
	}
	// Output sizes come from GdkRectangle's integers (canvas describe), so the conversion
	// back is exact.
	r := p.On(int(st.out.Logical.W), int(st.out.Logical.H))
	if r.Empty() {
		return "", desktop.Rect{}
	}
	const m = style.Space8
	return key, desktop.Rect{
		X: float64(r.X - m),
		Y: float64(r.Y - m),
		W: float64(r.W + 2*m),
		H: float64(r.H + 2*m),
	}
}

// exclude sets an output's excluded area and redraws it if that changed what it shows.
func (h *overlayHost) exclude(name string, r desktop.Rect) {
	st := h.outs[name]
	if st == nil {
		return
	}
	if st.painter.SetExclude(r) && st.visible {
		h.set.QueueDraw(name)
	}
}

// canvasMapped records a canvas map and queues one raise for this iteration's maps.
func (h *overlayHost) canvasMapped(desktop.Output) {
	if h.closed {
		return
	}
	h.stack.seq++
	h.stack.canvasSeq = h.stack.seq
	if h.stack.pending != nil {
		return
	}
	h.stack.pending = h.stack.soon(0, h.raiseHUD)
}

// hudMapped records a HUD map, its own raise included.
func (h *overlayHost) hudMapped() {
	if h.closed {
		return
	}
	h.stack.seq++
	h.stack.hudSeq = h.stack.seq
}

// raiseHUD remaps the HUD unless it already mapped after the last canvas. The HUD itself
// declines when it is not on screen: hidden for a capture, faded out or closed.
func (h *overlayHost) raiseHUD() {
	h.stack.pending = nil
	if h.closed || h.stack.hudSeq > h.stack.canvasSeq {
		return
	}
	h.stack.hud.Raise()
}
