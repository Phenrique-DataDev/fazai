package winhud

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

func TestMacPulseAndMarks(t *testing.T) {
	r := newMacRig(t)
	ov := r.h.Overlay()
	id := ov.Annotate(core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 200, W: 300, H: 50}})
	if id == "" {
		t.Fatal("no annotation id")
	}
	var marks *fakePanel
	r.until("the annotation", func() bool {
		for _, v := range r.h.ov.draw.views {
			if v.marks.ops != nil {
				marks = v.marks.ops.(*macPanel).p.(*fakePanel)
				return marks.visible
			}
		}
		return false
	})
	r.main(func() {
		at := marks.at
		if at.X > 100 || at.Y > 200 || at.X+at.W < 400 || at.Y+at.H < 250 || at.X < 80 || at.W > 340 || !marks.ignores {
			t.Errorf("an annotation at 100,200 300×50 is drawn at %+v", at)
		}
	})
	ov.ClearAnnotations(id)
	r.until("the annotation gone", func() bool { return !marks.visible })
	ov.Pulse(desktop.Point{X: 700, Y: 400}, core.PulseClick)
	var ring *fakePanel
	r.until("the pulse", func() bool {
		for _, v := range r.h.ov.draw.views {
			if v.rings.ops != nil {
				ring = v.rings.ops.(*macPanel).p.(*fakePanel)
				return ring.visible
			}
		}
		return false
	})
	r.main(func() {
		if x, y := ring.at.X+ring.at.W/2, ring.at.Y+ring.at.H/2; x < 699 || x > 701 || y < 399 || y > 401 {
			t.Errorf("a pulse at 700,400 is centred on %v,%v", x, y)
		}
	})
	r.until("the pulse over", func() bool { return !ring.visible })
}

// everySurface has the capsule with its buttons, an annotation and a pulse on screen.
func everySurface(t *testing.T, r *macRig) {
	t.Helper()
	r.ctl.waiting("q1")
	r.button(ActionAllow)
	r.h.Overlay().Annotate(core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 300, Y: 500}, Text: "here"})
	r.h.Overlay().Annotate(core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 300, Y: 500, W: 20, H: 20}})
	r.until("every kind of surface", func() bool { return len(r.m.onServer()) >= 4 })
}

func TestMacCaptureSeesNoSurface(t *testing.T) {
	r := newMacRig(t)
	everySurface(t, r)
	r.m.set(func() { r.m.lag = 4 })
	before := r.m.onServer()
	ov := r.h.Overlay()
	ran := 0
	err := ov.HideForCapture(context.Background(), func() error {
		ran++
		if left := r.m.onServer(); len(left) != 0 {
			t.Errorf("windows %v are in the capture", left)
		}
		// Drawn during the capture: nothing may come up before it ends.
		ov.Pulse(desktop.Point{X: 10, Y: 10}, core.PulseClick)
		r.idle()
		if left := r.m.onServer(); len(left) != 0 {
			t.Errorf("windows %v came up during the capture", left)
		}
		return ov.HideForCapture(context.Background(), func() error { ran++; return nil })
	})
	if err != nil || ran != 2 {
		t.Fatalf("captured %d times: %v", ran, err)
	}
	r.until("the surfaces back", func() bool { return len(r.m.onServer()) >= len(before) })
}

func TestMacCaptureRefused(t *testing.T) {
	never := func() error { t.Error("captured with fazai on screen"); return nil }
	t.Run("a panel stays", func(t *testing.T) {
		r := newMacRig(t)
		everySurface(t, r)
		r.m.set(func() { r.m.lag = 1 << 30 })
		if err := r.h.Overlay().HideForCapture(context.Background(), never); !errors.Is(err, errStillOnScreen) {
			t.Errorf("guard: %v", err)
		}
	})
	t.Run("AppKit does not hide it", func(t *testing.T) {
		r := newMacRig(t)
		everySurface(t, r)
		r.main(func() { r.capsule().hideFails = true })
		if err := r.h.Overlay().HideForCapture(context.Background(), never); err == nil {
			t.Error("the guard passed")
		}
		r.main(func() { r.capsule().hideFails = false })
		r.until("the restoration", func() bool { return r.h.ov.inputAllowed() })
	})
	t.Run("a window nobody registered", func(t *testing.T) {
		r := newMacRig(t)
		r.m.order(900, 101, true) // a menu, say
		if err := r.h.Overlay().HideForCapture(context.Background(), never); !errors.Is(err, errStillOnScreen) {
			t.Errorf("guard: %v", err)
		}
	})
	t.Run("the server gives no answer", func(t *testing.T) {
		r := newMacRig(t)
		r.m.set(func() { r.m.listErr = errors.New("no session") })
		if err := r.h.Overlay().HideForCapture(context.Background(), never); err == nil {
			t.Error("the guard passed")
		}
		if err := r.h.Overlay().PassThrough(context.Background(), never); err == nil {
			t.Error("the pointer guard passed")
		}
	})
	t.Run("the HUD ends meanwhile", func(t *testing.T) {
		r := newMacRig(t)
		everySurface(t, r)
		r.m.set(func() { r.m.lag = 1 << 30 })
		done := make(chan error, 1)
		go func() { done <- r.h.Overlay().HideForCapture(context.Background(), never) }()
		time.Sleep(10 * time.Millisecond)
		if err := r.stop(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err == nil {
				t.Error("the guard passed")
			}
		case <-time.After(testWait):
			t.Error("the guard outlived the HUD")
		}
	})
}

func TestMacMenuBarIconMayStay(t *testing.T) {
	r := newMacRig(t)
	r.m.order(901, cocoa.StatusLevel, true)
	ran := false
	if err := r.h.Overlay().HideForCapture(context.Background(), func() error { ran = true; return nil }); err != nil || !ran {
		t.Errorf("ran %t: %v", ran, err)
	}
}

func TestMacPassThrough(t *testing.T) {
	r := newMacRig(t)
	r.ctl.waiting("q1")
	allow := r.button(ActionAllow).p.(*fakePanel)
	err := r.h.Overlay().PassThrough(context.Background(), func() error {
		r.main(func() {
			if !allow.visible || !allow.ignores {
				t.Errorf("during a click the button is visible %t, ignores the mouse %t", allow.visible, allow.ignores)
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.main(func() {
		if allow.ignores {
			t.Error("the button stayed deaf")
		}
		// The next guard finds the server still giving it clicks: it has to go.
		allow.sticky = true
	})
	err = r.h.Overlay().PassThrough(context.Background(), func() error {
		if on := r.m.onServer(); len(on) == 0 {
			t.Error("the whole HUD went for one button")
		}
		r.main(func() {
			if allow.visible {
				t.Error("a button that still takes clicks stayed under the pointer")
			}
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.until("the button back", func() bool { return allow.visible && !allow.ignores })
}

// Captures, clicks, drawings and events from many goroutines at once: nothing deadlocks and no
// capture ever sees a surface.
func TestMacGuardsUnderLoad(t *testing.T) {
	r := newMacRig(t)
	r.m.set(func() { r.m.lag = 1 })
	ov := r.h.Overlay()
	var wg sync.WaitGroup
	for i := range 3 {
		wg.Go(func() {
			for range 6 {
				ov.Pulse(desktop.Point{X: float64(100 * i), Y: 300}, core.PulseClick)
				if err := ov.HideForCapture(context.Background(), func() error {
					if left := r.m.onServer(); len(left) != 0 {
						t.Errorf("windows %v are in a capture", left)
					}
					return nil
				}); err != nil {
					t.Error(err)
				}
				if err := ov.PassThrough(context.Background(), func() error { return nil }); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() {
		for i := range 40 {
			r.ctl.state([]core.State{core.StateThinking, core.StateActing}[i%2])
			time.Sleep(5 * time.Millisecond)
		}
	})
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("deadlock")
	}
}
