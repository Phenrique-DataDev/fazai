//go:build !windows

package ui

import (
	"context"
	"maps"
	"math"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// canvasCalls is what the canvas set was last told, to show a switch made no calls.
type canvasCalls struct {
	draws        map[string]int
	ticking      map[string]bool
	visL, visR   bool
	timers, live int
}

func snapshotCalls(set *fakeCanvasSet, timers *fakeTimers) canvasCalls {
	return canvasCalls{
		draws:   maps.Clone(set.draws),
		ticking: maps.Clone(set.ticking),
		visL:    set.visible("L"),
		visR:    set.visible("R"),
		timers:  len(timers.all),
		live:    len(timers.live()),
	}
}

func (c canvasCalls) equal(o canvasCalls) bool {
	return maps.Equal(c.draws, o.draws) && maps.Equal(c.ticking, o.ticking) &&
		c.visL == o.visL && c.visR == o.visR && c.timers == o.timers && c.live == o.live
}

// Switching mid-pulse touches the scene only: no reconcile, no canvas intent, no redraw, no
// timeout. The ticking canvas picks the change up on its next frame.
func TestOverlayHostReducedSwitchMidPulse(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL, outR)
	h.annotate("stay", rectAnn(10, 10, 20, 20, 0), clk.now())
	h.pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, clk.now())
	h.frame(outL, frameAt(100*time.Millisecond))
	before := h.outs["L"].rings
	if len(before) != 1 || before[0].Radius >= scene.PulseRadius {
		t.Fatalf("control: rings at 100ms = %+v, want one still growing", before)
	}
	alpha := before[0].Alpha
	calls := snapshotCalls(set, timers)
	live := timers.live()
	if len(live) != 1 {
		t.Fatalf("control: %d live timeouts, want the pulse end", len(live))
	}
	pulseEnd := live[0]

	h.setReduced(true)
	if got := snapshotCalls(set, timers); !got.equal(calls) {
		t.Fatalf("switching on made canvas or timer calls: %+v → %+v", calls, got)
	}
	h.frame(outL, frameAt(100*time.Millisecond))
	if r := h.outs["L"].rings; len(r) != 1 || r[0].Radius != scene.PulseRadius || r[0].Alpha != alpha {
		t.Fatalf("next frame after switching on = %+v, want radius %v alpha %v", r, scene.PulseRadius, alpha)
	}

	h.setReduced(false)
	if got := snapshotCalls(set, timers); !got.equal(calls) {
		t.Fatalf("switching off made canvas or timer calls: %+v → %+v", calls, got)
	}
	h.frame(outL, frameAt(150*time.Millisecond))
	if r := h.outs["L"].rings; len(r) != 1 || r[0].Radius != scene.PulseRadius {
		t.Fatalf("after switching off the stilled ring moves again: %+v", r)
	}

	// The pulse still ends at its normal end, and the static layer stays.
	if live = timers.live(); len(live) != 1 || live[0] != pulseEnd {
		t.Fatalf("live timeouts = %+v, want the original pulse end", live)
	}
	clk.advance(scene.PulseDuration)
	timers.fire(t)
	if set.ticking["L"] || !set.visible("L") {
		t.Fatalf("after the pulse: ticking %v visible %v, want the static layer only", set.ticking["L"], set.visible("L"))
	}
}

func TestOverlayHostReducedPulseFromTheStart(t *testing.T) {
	h, _, timers, clk := newTestHost(t, outL)
	h.setReduced(true)
	start := clk.now()
	h.pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, start)
	if live := timers.live(); len(live) != 1 || live[0].d != scene.PulseDuration {
		t.Fatalf("live timeouts = %+v, want one at the normal pulse end", live)
	}
	// At the backend's ~300 ms input lead the ring is still and still clearly there.
	h.frame(outL, frameAt(300*time.Millisecond))
	if r := h.outs["L"].rings; len(r) != 1 || r[0].Radius != scene.PulseRadius || r[0].Alpha < 0.9 {
		t.Fatalf("ring at the input lead = %+v", r)
	}
}

func TestOverlayHostReducedFrameDoesNotAllocate(t *testing.T) {
	h, _, _, clk := newTestHost(t, outL, outR)
	for i := range 6 {
		if i == 3 {
			h.setReduced(true)
		}
		h.pulse(desktop.Point{X: float64(20 + 30*i), Y: 50}, core.PulseClick, clk.now())
	}
	var at time.Duration
	allocs := testing.AllocsPerRun(200, func() {
		at += time.Millisecond
		h.frame(outL, frameAt(at))
		h.frame(outR, frameAt(at))
	})
	if allocs != 0 {
		t.Fatalf("frame allocated %.1f times per run, want 0", allocs)
	}
	if len(h.outs["L"].rings) == 0 {
		t.Fatal("frame sampled nothing")
	}
}

func TestOverlayHostReducedAfterCloseIsInert(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL)
	h.close()
	n, draws := len(timers.all), maps.Clone(set.draws)
	h.setReduced(true)
	if len(timers.all) != n || !maps.Equal(set.draws, draws) {
		t.Fatal("a switch after close reached the canvases or armed a timeout")
	}
	// The closed host's scene did not take the switch either.
	h.model.Pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, clk.now())
	if r := h.model.Rings("L", clk.now(), nil); len(r) != 1 || r[0].Radius != 0 {
		t.Fatalf("a switch after close reached the scene: %+v", r)
	}
}

// A switch while a capture holds the canvases unmapped changes nothing they show: they stay
// unmapped, come back after the capture as before, and the ring is drawn still from then on.
func TestOverlayReducedSwitchDuringCapture(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	r.start(t)
	r.ov.Annotate(rectAnn(10, 10, 20, 20, 0))
	r.ov.Pulse(desktop.Point{X: 100, Y: 50}, core.PulseClick)
	r.loop.flush(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := r.ov.HideForCapture(ctx, func() error {
		r.onMain(t, func() {
			r.app.surfaces.host.setReduced(true)
			if r.set.mapped("L") {
				t.Error("a switch mapped a canvas during the capture")
			}
			if !r.set.visible("L") || !r.set.ticking["L"] {
				t.Error("a switch changed the canvas intent during the capture")
			}
		})
		return nil
	})
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	r.loop.flush(t)
	r.onMain(t, func() {
		if !r.set.mapped("L") {
			t.Error("the canvas was not restored after the capture")
		}
		h := r.app.surfaces.host
		h.frame(outL, frameAt(50*time.Millisecond))
		if rings := h.outs["L"].rings; len(rings) != 1 || rings[0].Radius != scene.PulseRadius || math.IsNaN(rings[0].Alpha) {
			t.Errorf("ring after the capture = %+v, want it still", rings)
		}
	})
}
