//go:build darwin && cgo

package cocoa

/*
#include <stdlib.h>
#include "app.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"time"
)

// AppKit only works on the process's first thread, and only an init function can keep main.main
// there. Every other goroutine moves between the remaining threads as usual.
func init() { runtime.LockOSThread() }

// Available is nil when this build can show anything.
func Available() error { return nil }

// OnMain reports whether the caller runs on the main thread.
func OnMain() bool { return C.fz_ui_on_main() != 0 }

// Uptime is the milliseconds since startup, on the clock input is stamped with. Any goroutine.
func Uptime() uint64 { return uint64(C.fz_ui_uptime()) }

// handler is set by Start on the main thread and read there by the callbacks.
var handler Handler

// faceless keeps the application from ever showing anything. Tests set it.
var faceless bool

// Start makes the application, without a Dock icon, and shows nothing. Call Finish after it.
func Start(h Handler) error {
	if h.Wake == nil || h.Timer == nil || h.Screens == nil || h.Quit == nil {
		return errors.New("cocoa: a handler is missing")
	}
	if err := failure("start the application", C.fz_ui_app_start(flag(faceless))); err != nil {
		return err
	}
	handler = h
	return nil
}

// Run runs the application's events until Stop. Only the Handler and the callbacks of what was
// made here run meanwhile.
func Run() error { return failure("run the application", C.fz_ui_app_run()) }

// Stop has Run return. Main thread; before Run, Run returns at once.
func Stop() { C.fz_ui_app_stop() }

// Finish ends what Start began, after Run returned. No callback comes after it.
func Finish() {
	C.fz_ui_app_finish()
	handler = Handler{}
}

// Signal has Handler.Wake called soon, once for any number of signals. It never blocks, works
// from any goroutine and does nothing outside Start and Finish.
func Signal() { C.fz_ui_signal() }

// SetTimer has Handler.Timer called once after d, replacing an earlier deadline.
func SetTimer(d time.Duration) error {
	return failure("set the timer", C.fz_ui_timer(C.double(max(d, 0).Seconds())))
}

// StopTimer drops the deadline.
func StopTimer() error { return failure("stop the timer", C.fz_ui_timer(-1)) }

const maxScreens = 32

// Screens lists the displays, the main one first; none is not an error.
func Screens() ([]Screen, error) {
	var raw [maxScreens]C.fz_ui_screen
	var n C.int
	if err := failure("list the displays", C.fz_ui_screens(&raw[0], maxScreens, &n)); err != nil {
		return nil, err
	}
	out := make([]Screen, int(n))
	for i, s := range raw[:n] {
		out[i] = Screen{
			Name:    fmt.Sprintf("display-%d", uint32(s.display)),
			Frame:   Rect{float64(s.x), float64(s.y), float64(s.w), float64(s.h)},
			Visible: Rect{float64(s.vx), float64(s.vy), float64(s.vw), float64(s.vh)},
			Safe:    Insets{float64(s.top), float64(s.left), float64(s.bottom), float64(s.right)},
			Scale:   float64(s.scale),
			FPS:     int(s.fps),
		}
	}
	return out, nil
}

const maxWindows = 256

// Windows lists this process's windows on screen, as the window server has them now. It is a
// question to the server, so it needs no permission and works from any goroutine.
func Windows() ([]Window, error) {
	var raw [maxWindows]C.fz_ui_window
	var n C.int
	if err := failure("list the windows on screen", C.fz_ui_windows(&raw[0], maxWindows, &n)); err != nil {
		return nil, err
	}
	if n > maxWindows {
		return nil, fmt.Errorf("cocoa: %d windows of fazai's on screen", int(n))
	}
	out := make([]Window, int(n))
	for i, w := range raw[:n] {
		out[i] = Window{Number: int(w.number), Level: int(w.level)}
	}
	return out, nil
}

// lastID names what calls back: C keeps the number, never a Go pointer.
var lastID atomic.Uint64

//export fz_ui_go_wake
func fz_ui_go_wake() {
	if handler.Wake != nil {
		handler.Wake()
	}
}

//export fz_ui_go_timer
func fz_ui_go_timer() {
	if handler.Timer != nil {
		handler.Timer()
	}
}

//export fz_ui_go_screens
func fz_ui_go_screens() {
	if handler.Screens != nil {
		handler.Screens()
	}
}

//export fz_ui_go_quit
func fz_ui_go_quit() {
	if handler.Quit != nil {
		handler.Quit()
	}
}
