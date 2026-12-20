//go:build windows

package win32

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/winsys"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

// sandboxOnly skips unless the test may inject input: FAZAI_LIVE_WIN32_INPUT=1 and the process is
// inside Windows Sandbox. Input must never reach the user's own desktop.
func sandboxOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("FAZAI_LIVE_WIN32_INPUT") == "" {
		t.Skip("set FAZAI_LIVE_WIN32_INPUT=1 inside Windows Sandbox (scripts/windows-sandbox)")
	}
	if !winsys.InWindowsSandbox() {
		t.Skip("injects input: runs only inside Windows Sandbox")
	}
}

// TestSandboxInput drives fazai's own test window with every Input method and checks the window
// received exactly what was sent, while the takeover hooks see none of it as physical input.
func TestSandboxInput(t *testing.T) {
	sandboxOnly(t)
	_ = EnableDPIAwareness()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	w, err := wintest.Open("fazai input test", 100, 100, 900, 600)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// Takeover watches the whole run: fazai's SendInput is injected, so nothing may be reported.
	var physical []takeover.Event
	tctx, tstop := context.WithCancel(ctx)
	tdone := make(chan struct{})
	go func() {
		defer close(tdone)
		_ = takeover.New().Run(tctx, func(e takeover.Event) { physical = append(physical, e) }, func(takeover.Health) {})
	}()
	time.Sleep(300 * time.Millisecond)

	in := NewInput()
	wins := NewWindows(in)
	id := idPrefix + strconv.FormatUint(uint64(w.Hwnd), 16)
	if err := wins.Focus(ctx, id); err != nil {
		t.Fatalf("focus own window: %v", err)
	}
	if fw, ok, err := wins.Focused(ctx); err != nil || !ok || fw.ID != id {
		t.Fatalf("focused = %+v %v %v, want %s", fw, ok, err, id)
	}

	at := func(cx, cy int) desktop.Point {
		return desktop.Point{X: float64(w.OriginX + cx), Y: float64(w.OriginY + cy)}
	}
	expect := func(what string, ok func(wintest.Event) bool) wintest.Event {
		t.Helper()
		e, err := w.Wait(3*time.Second, ok)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return e
	}
	is := func(msg uint32, x, y int) func(wintest.Event) bool {
		return func(e wintest.Event) bool { return e.Msg == msg && e.X == x && e.Y == y }
	}

	w.Drain()
	if err := in.Click(ctx, at(200, 150), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	expect("left down at (200,150)", is(wintest.WMLButtonDown, 200, 150))
	expect("left up at (200,150)", is(wintest.WMLButtonUp, 200, 150))

	if err := in.Click(ctx, at(300, 200), desktop.ButtonLeft, 2); err != nil {
		t.Fatal(err)
	}
	expect("double click at (300,200)", is(wintest.WMLButtonDblClk, 300, 200))

	if err := in.Click(ctx, at(320, 220), desktop.ButtonRight, 1); err != nil {
		t.Fatal(err)
	}
	expect("right down", is(wintest.WMRButtonDown, 320, 220))

	w.Drain()
	if err := in.Drag(ctx, at(100, 100), at(400, 300)); err != nil {
		t.Fatal(err)
	}
	expect("drag press", is(wintest.WMLButtonDown, 100, 100))
	expect("drag move", func(e wintest.Event) bool { return e.Msg == wintest.WMMouseMove && e.WParam&1 != 0 })
	expect("drag release", is(wintest.WMLButtonUp, 400, 300))

	w.Drain()
	if err := in.Scroll(ctx, at(250, 250), 0, 2); err != nil {
		t.Fatal(err)
	}
	total := 0
	for total > -240 {
		e := expect("wheel", func(e wintest.Event) bool { return e.Msg == wintest.WMMouseWheel })
		total += int(int16(e.WParam >> 16))
	}
	if total != -240 {
		t.Errorf("wheel total %d, want -240 (two notches down)", total)
	}

	w.Drain()
	text := "Olá, 世界 🙂\tok\n"
	if err := in.Type(ctx, text); err != nil {
		t.Fatal(err)
	}
	var units []uint16
	want := utf16.Encode([]rune("Olá, 世界 🙂\tok\r"))
	for len(units) < len(want) {
		e := expect("typed character", func(e wintest.Event) bool { return e.Msg == wintest.WMChar })
		units = append(units, uint16(e.WParam))
	}
	if got := string(utf16.Decode(units)); got != string(utf16.Decode(want)) {
		t.Errorf("typed %q, want %q", got, string(utf16.Decode(want)))
	}

	w.Drain()
	if err := in.Keys(ctx, []string{"ctrl", "shift", "a"}); err != nil {
		t.Fatal(err)
	}
	expect("ctrl down", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyDown && e.WParam == 0x11 })
	expect("shift down", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyDown && e.WParam == 0x10 })
	expect("a down", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyDown && e.WParam == 'A' })
	expect("ctrl up last", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyUp && e.WParam == 0x11 })

	if err := in.Move(ctx, desktop.Point{X: -100000, Y: -100000}); !errors.Is(err, desktop.ErrOffscreen) {
		t.Errorf("offscreen move: %v, want ErrOffscreen", err)
	}
	if err := in.ReleaseAll(ctx); err != nil {
		t.Errorf("release all: %v", err)
	}

	time.Sleep(300 * time.Millisecond)
	tstop()
	<-tdone
	if len(physical) > 0 {
		t.Errorf("takeover reported fazai's own input as physical: %v", physical)
	}
}
