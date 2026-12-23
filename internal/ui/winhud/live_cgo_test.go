//go:build darwin && cgo

package winhud

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// TestLiveMacHUD shows the real HUD for a few seconds and asks the real window server about it.
// It injects no input, captures nothing, asks for no permission and takes no shortcut, but it
// does put windows and a menu bar item on the screen, so it only runs with FAZAI_LIVE_MACOS_UI=1.
func TestLiveMacHUD(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_MACOS_UI") != "1" {
		t.Skip("set FAZAI_LIVE_MACOS_UI=1 to show the HUD on this screen")
	}
	h := NewWith(Options{Shortcut: NoShortcut})
	ctl := newMacCtl()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ended := make(chan error, 1)
	go onMain(func() { ended <- h.Run(ctx, ctl) })

	count := func() (n int) {
		ws, err := cocoa.Windows()
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws {
			if w.Level != cocoa.StatusLevel {
				n++
			}
		}
		return n
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(testWait); !ok(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("never happened: %s", what)
			}
		}
	}
	ctl.waiting("q1")
	h.Overlay().Annotate(core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 200, Y: 300, W: 300, H: 100}})
	h.Show("window")
	// The capsule, its two answers, the annotation and the settings.
	wait("every window", func() bool { return count() >= 5 })
	for range 10 {
		began := time.Now()
		if err := h.Overlay().HideForCapture(ctx, func() error {
			if n := count(); n != 0 {
				t.Errorf("%d windows are in the capture", n)
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
		t.Log("a capture's guard took", time.Since(began))
		wait("the windows back", func() bool { return count() >= 5 })
	}
	if err := h.Overlay().PassThrough(ctx, func() error {
		if n := count(); n < 2 {
			t.Errorf("only %d windows stay during a click: is the server still giving them clicks?", n)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
	cancel()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	wait("no window left", func() bool { return count() == 0 })
}
