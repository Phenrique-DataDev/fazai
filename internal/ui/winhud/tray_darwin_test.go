package winhud

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// openMenu clicks the menu bar item now and reports whether its menu opened.
func (r *macRig) openMenu() (open bool) {
	r.t.Helper()
	time.Sleep(2 * time.Millisecond)
	r.main(func() { open = r.m.status.click(r.m.uptime(), false) })
	return open
}

func TestMacMenu(t *testing.T) {
	r := newMacRig(t)
	if !r.openMenu() {
		t.Fatal("the menu did not open")
	}
	r.main(func() {
		s := r.m.status
		for _, a := range []tray.Action{tray.Talk, tray.NewConversation, tray.Open, tray.ToggleYolo, tray.PauseResume, tray.Quit} {
			if it, ok := s.item(a); !ok || it.Label == "" {
				t.Errorf("action %d is missing", a)
			}
		}
		if it, _ := s.item(tray.PauseResume); it.Enabled {
			t.Error("Pause is offered with nothing running")
		}
		s.choose(tray.NewConversation, false)
	})
	r.idle()
	if got := r.ctl.calls(); !slices.Equal(got, []string{"new"}) {
		t.Errorf("New conversation did %v", got)
	}
	r.openMenu()
	r.main(func() { r.m.status.choose(tray.ToggleYolo, false) })
	r.until("Yolo mode", func() bool { return r.ctl.Settings().Approvals == core.ApproveYolo })
	r.openMenu()
	r.main(func() { r.m.status.choose(tray.Quit, false) })
	if err := r.wait(); err != nil {
		t.Errorf("Quit: %v", err)
	}
	if !r.m.status.closed {
		t.Error("the menu bar item stayed")
	}
}

func TestMacMenuIgnoresFazai(t *testing.T) {
	r := newMacRig(t)
	r.main(func() {
		if r.m.status.click(r.m.uptime(), true) {
			t.Error("fazai's own click opened the menu")
			r.m.status.leave()
		}
	})
	r.openMenu()
	r.main(func() { r.m.status.choose(tray.NewConversation, true) })
	before := r.m.uptime()
	err := r.h.Overlay().PassThrough(context.Background(), func() error {
		if r.openMenu() {
			t.Error("the menu opened during a click of fazai's")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.main(func() {
		if r.m.status.click(before, false) {
			t.Error("a click from before the guard opened the menu")
		}
	})
	if got := r.ctl.calls(); len(got) != 0 {
		t.Errorf("the controller heard %v", got)
	}
	if !r.openMenu() {
		t.Error("the user can't open the menu after the guard")
	}
}

func TestMacGuardClosesMenu(t *testing.T) {
	for _, stubborn := range []int{0, 3} {
		r := newMacRig(t)
		r.openMenu()
		r.main(func() { r.m.status.stubborn = stubborn })
		ran := false
		err := r.h.Overlay().HideForCapture(context.Background(), func() error {
			ran = true
			if left := r.m.onServer(); len(left) != 0 {
				t.Errorf("windows %v in the capture", left)
			}
			return nil
		})
		if err != nil || !ran {
			t.Errorf("stubborn %d: ran %t, %v", stubborn, ran, err)
		}
		// What the closed menu offered is void.
		r.main(func() { r.m.status.ev.Choose(int(tray.NewConversation), false) })
		if got := r.ctl.calls(); len(got) != 0 {
			t.Errorf("a choice from a closed menu did %v", got)
		}
	}
	r := newMacRig(t)
	r.openMenu()
	r.main(func() { r.m.status.stubborn = 1 << 30; r.h.menu.wait = 50 * time.Millisecond })
	err := r.h.Overlay().HideForCapture(context.Background(), func() error { t.Error("captured with the menu open"); return nil })
	if !errors.Is(err, errMenuOpen) {
		t.Errorf("a menu that stays: %v", err)
	}
	r.main(func() { r.m.status.stubborn = 0 })
}

// The HUD keeps working while the menu's own loop runs, which posts and timers reach too.
func TestMacMenuFollowsState(t *testing.T) {
	r := newMacRig(t)
	r.openMenu()
	icons := 0
	r.main(func() { icons = len(r.m.status.icons) })
	r.ctl.state(core.StateThinking)
	r.until("the menu closed over a new state", func() bool { return !r.m.status.open && len(r.m.status.icons) > icons })
	r.openMenu()
	r.main(func() {
		if it, ok := r.m.status.item(tray.PauseResume); !ok || !it.Enabled {
			t.Error("Pause is not offered while a turn runs")
		}
		r.m.status.choose(tray.PauseResume, false)
	})
	r.until("Pause", func() bool { return slices.Contains(r.ctl.calls(), "pause") })
}

func TestMacWithoutMenuBarItem(t *testing.T) {
	m := newFakeMac()
	m.noStatus = errors.New("no room")
	r := startMacRig(t, m, newHUD(m, Options{}), newMacCtl())
	r.ctl.state(core.StateThinking)
	r.until("the capsule", func() bool { return r.capsule().visible })
	r.h.Overlay().Pulse(desktop.Point{X: 1, Y: 1}, core.PulseClick)
	if err := r.h.Overlay().HideForCapture(context.Background(), func() error { return nil }); err != nil {
		t.Error(err)
	}
}

func TestMenuIcon(t *testing.T) {
	icon, err := menuIcon(tray.Snapshot{State: core.StateWaiting, Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(icon.Small) != 18*18*4 || len(icon.Large) != 36*36*4 || icon.Title == "" {
		t.Errorf("icon of %d and %d bytes, %q", len(icon.Small), len(icon.Large), icon.Title)
	}
	for i := 0; i < len(icon.Large); i += 4 {
		if a := icon.Large[i+3]; icon.Large[i] > a || icon.Large[i+1] > a || icon.Large[i+2] > a {
			t.Fatalf("pixel %d is not premultiplied: %v", i/4, icon.Large[i:i+4])
		}
	}
	if got := bgraFromARGB([]byte{128, 255, 0, 64}); !slices.Equal(got, []byte{32, 0, 128, 128}) {
		t.Errorf("premultiplied %v", got)
	}
}
