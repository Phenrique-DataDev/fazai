//go:build !windows

package ui

import (
	"slices"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

func reducedOns(calls []reducedCall) []bool {
	ons := make([]bool, len(calls))
	for i, c := range calls {
		ons[i] = c.on
	}
	return ons
}

// pulseIsStill starts a ring through the facade and reports whether the overlay's scene drew
// it still, as reduced motion does, at its first instant.
func pulseIsStill(t *testing.T, r *overlayRig, x float64) bool {
	t.Helper()
	r.ov.Pulse(desktop.Point{X: x, Y: 50}, core.PulseClick)
	r.loop.flush(t)
	found, still := false, false
	r.onMain(t, func() {
		for _, ring := range r.app.surfaces.host.model.Rings("L", r.clk.now(), nil) {
			if ring.X == x {
				found, still = true, ring.Radius == scene.PulseRadius
			}
		}
	})
	if !found {
		t.Fatalf("no ring at x=%v: the pulse was not drawn, so stillness says nothing", x)
	}
	return still
}

// The seed the GTK loop read before activation reaches the HUD and the overlay before the
// HUD's first Refresh, so nothing is drawn with the wrong motion.
func TestAppReducedSeedReachesHUDAndOverlayBeforeFirstRefresh(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	r.app.reduced = true // what runGTKLoop's watch read from gtk-enable-animations
	r.start(t)
	h := r.loop.currentHUD()
	if got := h.setReducedCalls(); !slices.Equal(got, []reducedCall{{on: true, before: 0}}) {
		t.Fatalf("HUD SetReduced calls = %+v, want one true before any Refresh", got)
	}
	if !pulseIsStill(t, r, 100) {
		t.Fatal("the overlay did not get the seed: its ring grows")
	}
}

// Later changes reach both once each; a repeated value is dropped.
func TestAppReducedFollowsChangesOnce(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	r.start(t)
	h := r.loop.currentHUD()
	if pulseIsStill(t, r, 60) {
		t.Fatal("control: a ring is still with reduced motion off")
	}
	r.onMain(t, func() {
		for _, on := range []bool{true, true, false, false, true} {
			r.app.setReduced(on)
		}
	})
	if got := reducedOns(h.setReducedCalls()); !slices.Equal(got, []bool{false, true, false, true}) {
		t.Fatalf("HUD SetReduced calls = %v, want the seed then each change once", got)
	}
	if !pulseIsStill(t, r, 100) {
		t.Fatal("the overlay did not follow the change: its ring grows")
	}
}

// After shutdown a late change reaches neither the HUD nor the overlay.
func TestAppReducedAfterShutdownIsInert(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	stop := r.start(t)
	h := r.loop.currentHUD()
	n := len(h.setReducedCalls())
	if err := stop(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// The loop has returned, so this goroutine is the only one touching the app.
	r.app.setReduced(true)
	if got := h.setReducedCalls(); len(got) != n {
		t.Fatalf("a change after shutdown reached the HUD: calls %+v, want the %d before shutdown", got, n)
	}
	m := r.app.surfaces.host.model
	if !m.Pulse(desktop.Point{X: 100, Y: 50}, core.PulseClick, r.clk.now()) {
		t.Fatal("control: the scene refused a valid pulse")
	}
	if rings := m.Rings("L", r.clk.now(), nil); len(rings) != 1 || rings[0].Radius != 0 {
		t.Fatalf("a change after shutdown reached the overlay's scene: %+v", rings)
	}
}

// Only a bool is a setting: anything else leaves the preference as it was.
func TestReducedFromProperty(t *testing.T) {
	for _, c := range []struct {
		v           any
		reduced, ok bool
	}{
		{true, false, true},
		{false, true, true},
		{nil, false, false},
		{1, false, false},
		{"false", false, false},
	} {
		if r, ok := reducedFrom(c.v); r != c.reduced || ok != c.ok {
			t.Errorf("reducedFrom(%#v) = %v, %v; want %v, %v", c.v, r, ok, c.reduced, c.ok)
		}
	}
}
