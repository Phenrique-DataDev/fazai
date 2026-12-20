//go:build windows

package winhud

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

var (
	procGetWindowDisplayAffinity = user32.NewProc("GetWindowDisplayAffinity")
	procGetClassNameW            = user32.NewProc("GetClassNameW")
)

func classOf(h uintptr) string {
	var b [256]uint16
	n, _, _ := procGetClassNameW.Call(h, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)))
	return windows.UTF16ToString(b[:n])
}

type hudState struct {
	s       scene
	shown   bool
	scale   float64
	pulses  int
	annOn   bool
	visible bool
}

// peek reads the UI thread's state from the test goroutine.
func peek(t *testing.T, u *UI) hudState {
	t.Helper()
	ch := make(chan hudState, 1)
	if !u.call(func() {
		r, _, _ := procIsWindowVisible.Call(u.hud.Load())
		ch <- hudState{s: u.scene, shown: u.shown, scale: u.scale, pulses: len(u.ov.pulses), annOn: u.ov.annOn, visible: r != 0}
	}) {
		t.Fatal("the UI is not running")
	}
	select {
	case st := <-ch:
		return st
	case <-time.After(5 * time.Second):
		t.Fatal("the UI thread did not answer")
	}
	return hudState{}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestSandboxHUD runs the HUD against the scripted controller, answers its approval by clicking
// Allow with real (injected) input, and checks the capsule never takes focus, stays out of
// screen captures, and draws pulses and annotations.
func TestSandboxHUD(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_WIN32_INPUT") == "" {
		t.Skip("set FAZAI_LIVE_WIN32_INPUT=1 inside Windows Sandbox (scripts/windows-sandbox)")
	}
	if !winsys.InWindowsSandbox() {
		t.Skip("clicks the HUD: runs only inside Windows Sandbox")
	}
	_ = win32.EnableDPIAwareness()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	w, err := wintest.Open("fazai hud test", 200, 300, 800, 500)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	ctl := fake.New()
	ctl.Speed = 0.3
	u := New()
	done := make(chan error, 1)
	go func() { done <- u.Run(ctx, ctl) }()
	waitFor(t, "the UI thread", func() bool { return u.running.Load() })

	hud := u.hud.Load()
	var aff uint32
	procGetWindowDisplayAffinity.Call(hud, uintptr(unsafe.Pointer(&aff)))
	t.Logf("excluded from capture: %v (affinity 0x%x)", u.excluded.Load(), aff)
	if u.excluded.Load() && aff != wdaExcludeCapture {
		t.Errorf("display affinity 0x%x, want 0x%x", aff, wdaExcludeCapture)
	}

	ctl.Submit("star fazai")
	var st hudState
	waitFor(t, "the approval with its buttons", func() bool {
		st = peek(t, u)
		_, ok := st.s.hit(-1, -1)
		return !ok && st.visible && len(st.s.buttons) == 2 && st.s.buttons[1].act == actAllow
	})
	t.Logf("approval capsule: %s at scale %v", st.s, st.scale)

	// Click Allow where it is on screen.
	x, y, _, _ := wintest.Rect(hud)
	allow := st.s.buttons[1].r
	p := desktop.Point{
		X: float64(x) + (float64(allow.X)+float64(allow.W)/2)*st.scale,
		Y: float64(y) + (float64(allow.Y)+float64(allow.H)/2)*st.scale,
	}
	in := win32.NewInput()
	wins := win32.NewWindows(in)
	if err := wins.Focus(ctx, "win32:"+strconv.FormatUint(uint64(w.Hwnd), 16)); err != nil {
		t.Fatalf("focus the test window: %v", err)
	}
	fg, _, _ := procGetForegroundWindow.Call()
	t.Logf("foreground before the click: %x %s (test window %x)", fg, classOf(fg), w.Hwnd)
	if err := in.Click(ctx, p, desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the turn to finish after Allow", func() bool { return ctl.Status().State == core.StateDone })
	if now, _, _ := procGetForegroundWindow.Call(); now != fg {
		t.Errorf("the foreground moved from %x %s to %x %s (HUD %x)", fg, classOf(fg), now, classOf(now), hud)
	}
	waitFor(t, "the Done capsule", func() bool {
		st = peek(t, u)
		return st.visible && len(st.s.texts) > 0 && st.s.texts[0].color == colDone
	})

	// Overlay: a pulse lives for its animation, an annotation until cleared.
	ov := u.Overlay()
	ov.Pulse(desktop.Point{X: 600, Y: 500}, core.PulseClick)
	waitFor(t, "a pulse window", func() bool { return peek(t, u).pulses == 1 })
	waitFor(t, "the pulse to end", func() bool { return peek(t, u).pulses == 0 })
	ov.Annotate(core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 300, Y: 350, W: 200, H: 80}})
	waitFor(t, "the annotation window", func() bool { return peek(t, u).annOn })
	ov.ClearAnnotations("")
	waitFor(t, "the annotation to clear", func() bool { return !peek(t, u).annOn })

	ran := false
	if err := ov.HideForCapture(ctx, func() error { ran = true; return nil }); err != nil || !ran {
		t.Errorf("HideForCapture: %v ran=%v", err, ran)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Run did not return after cancel")
	}
}
