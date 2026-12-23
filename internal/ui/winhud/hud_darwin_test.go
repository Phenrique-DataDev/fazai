package winhud

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

func (r *macRig) capsule() *fakePanel { return r.h.loop.passive.ops.(*macPanel).p.(*fakePanel) }

func TestMacCapsuleOnScreen(t *testing.T) {
	r := newMacRig(t)
	r.ctl.state(core.StateThinking)
	r.until("the capsule", func() bool { return r.capsule().visible })
	r.main(func() {
		c := r.capsule()
		if c.in != nil || !c.ignores {
			t.Error("the capsule takes the mouse")
		}
		// 12 points under the menu bar, centred, in points of a 2x display.
		if c.at.Y != 37 || c.at.X+c.at.W/2 < 719 || c.at.X+c.at.W/2 > 721 || c.at.W*2 != float64(c.w) {
			t.Errorf("capsule of %d pixels at %+v", c.w, c.at)
		}
		for _, tg := range r.h.loop.targets {
			b := tg.ops.(*macPanel).p.(*fakePanel)
			if tg.inUse && (b.ignores || b.at.X < c.at.X || b.at.X+b.at.W > c.at.X+c.at.W || b.at.Y < c.at.Y || b.at.Y+b.at.H > c.at.Y+c.at.H) {
				t.Errorf("button %+v outside its capsule %+v", b.at, c.at)
			}
		}
	})
	r.click(r.button(ActionStop), false)
	if got := r.ctl.calls(); !slices.Contains(got, "cancel") {
		t.Errorf("a click on Stop did %v", got)
	}
}

// ask shows a question and returns its Allow button once an Allow counts: hudmodel ignores one in
// the first half second.
func (r *macRig) ask(id string) *macPanel {
	r.t.Helper()
	r.ctl.waiting(id)
	allow := r.button(ActionAllow)
	time.Sleep(600 * time.Millisecond)
	return allow
}

func TestMacAnswerIsTheUsers(t *testing.T) {
	r := newMacRig(t)
	allow := r.ask("q1")
	r.click(allow, true)
	r.idle()
	if got := r.ctl.answered(); len(got) != 0 {
		t.Fatalf("fazai's own click answered: %v", got)
	}
	r.click(allow, false)
	if got := r.ctl.answered(); !slices.Equal(got, []loopAnswer{{"q1", true}}) {
		t.Errorf("the user's click answered %v", got)
	}
}

// Input that was on its way when a guard began is void after it, whoever sent it.
func TestMacStaleClickIsVoid(t *testing.T) {
	r := newMacRig(t)
	allow := r.ask("q1")
	fp := allow.p.(*fakePanel)
	before := r.m.uptime()
	if err := r.h.Overlay().PassThrough(context.Background(), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	r.until("the guard's end", func() bool { return !fp.ignores && r.h.ov.inputAllowed() })
	r.main(func() {
		fp.in(cocoa.Pointer{Kind: cocoa.PointerDown, X: 5, Y: 5, At: before})
		fp.in(cocoa.Pointer{Kind: cocoa.PointerUp, X: 5, Y: 5, At: before})
	})
	r.idle()
	if got := r.ctl.answered(); len(got) != 0 {
		t.Errorf("a click from before the guard answered %v", got)
	}
}

func TestMacRunEnds(t *testing.T) {
	r := newMacRig(t)
	r.ctl.state(core.StateThinking)
	r.until("the capsule", func() bool { return r.capsule().visible })
	if err := r.stop(); err != nil {
		t.Fatal(err)
	}
	if !r.m.finished {
		t.Error("the application was not finished")
	}
	for i, p := range r.m.panels {
		if !p.closed {
			t.Errorf("panel %d left open", i)
		}
	}
	if err := r.h.Overlay().HideForCapture(context.Background(), func() error { t.Error("captured"); return nil }); err == nil {
		t.Error("a guard passed after the HUD ended")
	}
	if err := r.h.Run(context.Background(), r.ctl); err == nil {
		t.Error("the HUD ran twice")
	}
}

func TestMacQuitRequest(t *testing.T) {
	r := newMacRig(t)
	r.main(func() { r.m.h.Quit() })
	if err := r.wait(); err != nil {
		t.Errorf("Run: %v", err)
	}
}

// Shutting down does not wait for the user to close the menu.
func TestMacEndClosesTheMenu(t *testing.T) {
	r := newMacRig(t)
	if !r.openMenu() {
		t.Fatal("the menu did not open")
	}
	if err := r.stop(); err != nil {
		t.Error(err)
	}
	if r.m.status.open {
		t.Error("the menu stayed open")
	}
}

// The events may end before Run does once the user quit: that is no failure of the HUD's.
func TestMacQuitOutlivesTheStream(t *testing.T) {
	r := newMacRig(t)
	r.main(func() {
		r.m.h.Quit()
		close(r.ctl.events)
		time.Sleep(20 * time.Millisecond) // the pump sees it while the main thread is here
	})
	if err := r.wait(); err != nil {
		t.Errorf("Run: %v", err)
	}
}

func TestMacEndedStreamStopsTheHUD(t *testing.T) {
	r := newMacRig(t)
	close(r.ctl.events)
	if err := r.wait(); !errors.Is(err, errStreamEnded) {
		t.Errorf("Run: %v", err)
	}
}

type offMainHost struct{ *fakeMac }

func (offMainHost) onMain() bool { return false }

type noCocoaHost struct{ *fakeMac }

func (noCocoaHost) available() error { return cocoa.ErrUnavailable }

func TestMacRunRefuses(t *testing.T) {
	never := func() error { t.Error("a guard ran its function"); return nil }
	h := newHUD(offMainHost{newFakeMac()}, Options{})
	if err := h.Run(context.Background(), newMacCtl()); err == nil || !strings.Contains(err.Error(), "main thread") {
		t.Errorf("off the main thread: %v", err)
	}
	if err := h.Overlay().HideForCapture(context.Background(), never); err == nil {
		t.Error("a guard passed without a HUD")
	}
	h = newHUD(noCocoaHost{newFakeMac()}, Options{})
	if err := h.Run(context.Background(), newMacCtl()); !errors.Is(err, cocoa.ErrUnavailable) {
		t.Errorf("without cgo: %v", err)
	}
	if err := h.Overlay().PassThrough(context.Background(), never); !errors.Is(err, cocoa.ErrUnavailable) {
		t.Errorf("a guard without cgo: %v", err)
	}
	h = newHUD(newFakeMac(), Options{})
	if err := h.Run(context.Background(), nil); err == nil {
		t.Error("ran without a controller")
	}
	h = newHUD(newFakeMac(), Options{})
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.Run(ended, newMacCtl()); err != nil {
		t.Errorf("Run with an ended context: %v", err)
	}
}

// A display can be gone for a moment. The HUD waits for it instead of ending the daemon.
func TestMacDisplaysComeAndGo(t *testing.T) {
	r := newMacRig(t)
	r.ctl.state(core.StateThinking)
	r.until("the capsule", func() bool { return r.capsule().visible })
	r.main(func() { r.m.ss = nil; r.m.h.Screens() })
	r.idle()
	small := cocoa.Screen{Name: "display-2", Frame: cocoa.Rect{W: 1024, H: 768}, Visible: cocoa.Rect{W: 1024, H: 743}, Scale: 1, FPS: 60}
	r.main(func() { r.m.ss = []cocoa.Screen{small}; r.m.h.Screens() })
	r.until("the capsule on the new display", func() bool {
		c := r.capsule()
		return c.visible && c.at.W == float64(c.w) && c.at.X+c.at.W/2 > 511 && c.at.X+c.at.W/2 < 513
	})
}

// AppKit may tell of new displays in the middle of a pass. The HUD follows them after it.
func TestMacDisplaysChangeInsideAPass(t *testing.T) {
	r := newMacRig(t)
	r.ctl.state(core.StateThinking)
	r.until("the capsule", func() bool { return r.capsule().visible })
	small := cocoa.Screen{Name: "display-2", Frame: cocoa.Rect{W: 1024, H: 768}, Visible: cocoa.Rect{W: 1024, H: 743}, Scale: 1, FPS: 60}
	r.main(func() {
		r.h.pass(func() {
			r.m.ss = []cocoa.Screen{small}
			r.m.h.Screens()
		})
	})
	r.until("the capsule on the new display", func() bool { return r.capsule().at.W == float64(r.capsule().w) })
}

// A wake or a timer that arrives while a pass runs is put off, not lost and not run inside it.
func TestMacPassesDoNotNest(t *testing.T) {
	r := newMacRig(t)
	inside, nested := false, false
	r.main(func() {
		r.h.pass(func() {
			inside = true
			if err := r.h.q.post(func() { nested = nested || !r.h.busy }); err != nil {
				t.Error(err)
			}
			r.m.h.Wake()
			r.m.h.Timer()
			inside = false
		})
	})
	r.idle()
	if inside || nested {
		t.Error("a pass ran inside another")
	}
}

func TestMacGuardTimeout(t *testing.T) {
	// Before Run nothing serves the guards: they wait for it, bounded by their caller.
	h := newHUD(newFakeMac(), Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := h.Overlay().HideForCapture(ctx, func() error { t.Error("captured before the HUD ran"); return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("guard before Run: %v", err)
	}
	h.q.stop()
}
