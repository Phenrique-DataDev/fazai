//go:build !windows

package pagetest

import (
	"context"
	"fmt"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// Capture grabs the focused output once the page is drawn and the compositor shows it:
// after a frame barrier, two consecutive full-size captures must pass checkFrame and be
// identical. That frame is written once as <scene>.<output>.png in the harness's capture
// dir and returned for pixel checks. Past the wait budget the last frame is written for
// diagnosis and the test fails.
func (w *Window) Capture(scene string) desktop.Capture {
	w.t.Helper()
	if w.win == nil {
		w.t.Fatal("Capture before Show")
	}
	deadline := time.Now().Add(waitBudget)
	var prev desktop.Capture
	stable := false // prev passed checkFrame
	for {
		w.Settle()
		cur := w.grab(scene)
		err := checkFrame(cur, w.out)
		ok := err == nil
		if ok && stable {
			err = sameFrame(prev, cur)
		} else if ok {
			err = fmt.Errorf("one good frame of %s, waiting for a second to match", w.out.Name)
		}
		if err == nil || time.Now().After(deadline) {
			w.write(scene, cur)
			if err != nil {
				w.t.Fatalf("scene %s: %v", scene, err)
			}
			return cur
		}
		prev, stable = cur, ok
	}
}

func (w *Window) grab(scene string) desktop.Capture {
	w.t.Helper()
	var c desktop.Capture
	name := w.out.Name
	w.off("capture "+scene, func(ctx context.Context) error {
		var err error
		c, err = w.screen.Capture(ctx, name)
		return err
	})
	return c
}

// write saves one scene's frame off the GTK thread. uitest.WriteCapture refuses to
// overwrite, so a scene name is used once per test.
func (w *Window) write(scene string, c desktop.Capture) {
	w.t.Helper()
	dir := w.env.Dir
	w.off("write "+scene, func(context.Context) error { return uitest.WriteCapture(dir, scene, c) })
}
