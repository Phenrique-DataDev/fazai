//go:build !windows

package hud

import (
	"sync"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/glib/v2"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// iterate runs the main loop until done reports true, within settleBudget.
func (l *liveHUD) iterate(what string, done func() bool) {
	l.t.Helper()
	wake := coreglib.TimeoutAdd(10, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(settleBudget)
	for !done() {
		if time.Now().After(deadline) {
			l.t.Fatalf("%s: not within %v", what, settleBudget)
		}
		ctx.Iteration(true)
	}
}

// checkRaise remaps the shown capsule as the overlay does after a canvas maps, on the real
// window. GTK's map signal fires exactly once, the overlay hears of it, the entry keeps its
// text and focus and the placement stands. A window hidden for a capture and a faded-out
// capsule are left unmapped.
func (l *liveHUD) checkRaise() {
	l.t.Helper()
	h := l.h
	l.show(layout.Present(hudmodel.View{Visible: true, EntryOpen: true}), nil)
	// Counted from here, so a capsule the show had to map first is not mistaken for Raise's.
	win := coreglib.BaseObject(h.w.win)
	maps, tracked := 0, 0
	sig := h.w.win.ConnectMap(func() { maps++ })
	defer win.HandlerDisconnect(sig)
	h.Track(func(Placement) {}, func() { tracked++ })
	defer h.Track(func(Placement) {}, func() {})

	const text = "open the mail"
	h.w.entry.SetText(text)
	h.w.win.SetFocus(h.w.entry)
	focus := h.w.win.Focus()
	if focus == nil {
		l.t.Fatal("raise: nothing has focus in the open entry")
	}

	// The placement is exact against the top edge, with exclusive zone -1.
	before := h.placed
	g := before.Monitor
	if g == nil {
		l.t.Fatal("raise: the shown capsule has no placement")
	}
	geo := g.Geometry()
	on := before.On(geo.Width(), geo.Height())
	if d := geo.Width() - (2*on.X + on.W); on.Y != style.HUDMarginTop || d < -1 || d > 1 {
		l.t.Errorf("raise: capsule placed at %+v on a %d×%d monitor, want centred %d from the top",
			on, geo.Width(), geo.Height(), style.HUDMarginTop)
	}

	if !h.Raise() {
		l.t.Fatal("raise: Raise declined a mapped capsule")
	}
	if maps != 1 || tracked != 1 {
		l.t.Errorf("raise: %d GTK maps, %d reported; want 1 and 1", maps, tracked)
	}
	if got := h.w.entry.Text(); got != text {
		l.t.Errorf("raise: entry text %q, want %q", got, text)
	}
	if f := h.w.win.Focus(); f == nil || coreglib.BaseObject(f).Native() != coreglib.BaseObject(focus).Native() {
		l.t.Error("raise: the focused widget lost focus")
	}
	l.settle(nil)
	if after := h.placed; monitorID(after.Monitor) != monitorID(before.Monitor) || after.Rect != before.Rect ||
		after.WinW != before.WinW || after.WinH != before.WinH {
		l.t.Errorf("raise: placement moved from %+v to %+v", before, after)
	}

	// Hidden for a capture: Raise declines and nothing maps until the capture ends.
	entered, release, exit := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	done := func() { once.Do(func() { close(release) }) }
	defer done()
	go func() {
		exit <- l.coord.HideForCapture(l.t.Context(), func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	l.iterate("capture hide", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	maps = 0
	if h.Raise() || h.w.win.Visible() || maps != 0 {
		l.t.Errorf("raise during a capture: visible %v after %d maps, want hidden and none", h.w.win.Visible(), maps)
	}
	done()
	var err error
	l.iterate("capture end", func() bool {
		select {
		case err = <-exit:
			return true
		default:
			return false
		}
	})
	if err != nil {
		l.t.Fatalf("raise: capture: %v", err)
	}
	l.iterate("restore", h.w.win.Visible)
	if maps != 1 {
		l.t.Errorf("raise: the restore mapped %d times, want 1", maps)
	}
	l.settle(nil)
	if got := h.w.entry.Text(); got != text {
		l.t.Errorf("raise: entry text after the capture %q, want %q", got, text)
	}

	// Faded out: the capsule is gone and stays so.
	h.apply(layout.Scene{Shape: layout.Hidden})
	l.iterate("fade out", func() bool { return !h.w.win.Visible() })
	maps = 0
	if h.Raise() || h.w.win.Visible() || maps != 0 {
		l.t.Error("raise: a faded-out capsule was mapped again")
	}
	if h.placed != (Placement{}) {
		l.t.Errorf("raise: a faded-out capsule still reports %+v", h.placed)
	}

	// Leave-monitor is matched by monitor object: a stranger's leave keeps the HUD's monitor,
	// and GDK's own wrapper of the same monitor, a different Go value, clears it. Sway sends
	// no leave when a window unmaps, so these are driven by hand, and the monitor is put back
	// as the compositor still has it.
	seen := before.Monitor
	var same *gdk.Monitor
	list := h.display.Monitors()
	for i := uint(0); i < list.NItems(); i++ {
		if obj := list.Item(i); obj != nil && obj.Native() == monitorID(seen) {
			same = &gdk.Monitor{Object: obj}
		}
	}
	if same == nil || same == seen {
		l.t.Fatal("raise: no second wrapper of the HUD's monitor in the display's list")
	}
	h.entered(seen)
	h.left(&gdk.Monitor{})
	if monitorID(h.mon) != monitorID(seen) {
		l.t.Error("raise: leaving another monitor cleared the HUD's")
	}
	h.left(same)
	if h.mon != nil {
		l.t.Error("raise: leaving the HUD's monitor, through another wrapper, kept it")
	}
	h.entered(seen)

	l.checkRaiseAcrossOutputs(seen)
}
