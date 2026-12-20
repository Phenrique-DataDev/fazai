//go:build !windows

package ui

import (
	"time"

	"github.com/diamondburned/gotk4/pkg/glib/v2"

	"github.com/nathabonfim59/fazai/internal/ui/canvas"
)

// gtkCanvases builds the overlay canvases on the GTK application the main loop activated.
// Every canvas registers with the capture coordinator before it can map.
func (a *App) gtkCanvases(paint canvas.Paint, cb canvas.Callbacks) (canvasSet, error) {
	set, err := canvas.New(a.gtkApp, a.surfaces.Coordinator(), paint, cb)
	if err != nil {
		return nil, err // not a typed nil inside the interface
	}
	return set, nil
}

// glibMonotonic is the clock GTK frame times are read from, in µs.
func glibMonotonic() int64 { return glib.GetMonotonicTime() }

// glibAfter arms a one-shot GLib timeout, rounded up to whole milliseconds so it never fires
// before its deadline. It and the returned cancel run on the GTK main thread; cancel after the
// timeout fired is a no-op, so a finished source is never removed twice.
func glibAfter(d time.Duration, fn func()) func() {
	ms := uint((d + time.Millisecond - 1) / time.Millisecond)
	done := false
	src := glib.TimeoutAdd(ms, func() bool {
		done = true
		fn()
		return false
	})
	return func() {
		if !done {
			done = true
			glib.SourceRemove(src)
		}
	}
}
