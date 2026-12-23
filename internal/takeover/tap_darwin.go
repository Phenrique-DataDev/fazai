//go:build darwin && cgo

package takeover

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=14.0 -Wall
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework ApplicationServices -framework Foundation
#include "tap_darwin.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime/cgo"
	"syscall"

	"github.com/nathabonfim59/fazai/internal/macinput"
)

// macOS takeover runner: a listen-only event tap on its own thread and run loop sees the session's
// keyboard, mouse and trackpad events. tap.go holds the classification and the health checks. It
// needs the Input Monitoring permission and never asks for it.

// Runner watches the user's input through an event tap. One run owns it at a time per process.
type Runner struct {
	hooks hookRunner
}

// New returns the macOS takeover runner.
func New() *Runner { return &Runner{hooks: newHookRunner(newTapBackend(nativeTap{}))} }

// Run opens the tap, forwards human input to emit and reports health on start, every 200 ms and
// whenever input may have been missed, until ctx ends or the watch dies.
func (r *Runner) Run(ctx context.Context, emit func(Event), report func(Health)) error {
	return r.hooks.run(ctx, emit, report)
}

// Ready returns nil only while a Runner of this process is running and healthy. Synthetic input
// must ask it right before every batch of events. It never blocks.
func Ready() error { return tapReady() }

type nativeTap struct{}

func (nativeTap) state() macinput.State { return macinput.Read() }
func (nativeTap) listenAllowed() bool   { return macinput.ListenAllowed() }

func (nativeTap) counters() tapCounters {
	var n tapCounters
	for class, types := range [tapClasses][]C.uint32_t{
		tapKeys:   {cgKeyDown},
		tapClicks: {cgLeftMouseDown, cgRightMouseDown, cgOtherMouseDown},
		tapMoves:  {cgMouseMoved, cgLeftMouseDragged, cgRightMouseDragged, cgOtherMouseDragged},
		tapWheel:  {cgScrollWheel},
	} {
		for _, t := range types {
			n[class] += uint32(C.fz_takeover_counter(t))
		}
	}
	return n
}

func (nativeTap) spawn(w *tapWatch) error {
	h := cgo.NewHandle(w)
	if errno := C.fz_takeover_spawn(C.uintptr_t(h), C.uint64_t(tapMask), C.double(w.poll.Seconds())); errno != 0 {
		h.Delete()
		return fmt.Errorf("start the keyboard and mouse watch thread: %w", syscall.Errno(errno))
	}
	return nil
}

func watchOf(h C.uintptr_t) *tapWatch { return cgo.Handle(h).Value().(*tapWatch) }

//export fzTakeoverOpened
func fzTakeoverOpened(h C.uintptr_t, granted C.uint64_t, fault *C.char) C.bool {
	var err error
	if fault != nil {
		err = errors.New(C.GoString(fault))
	}
	return C.bool(watchOf(h).opened(uint64(granted), err))
}

//export fzTakeoverEvent
func fzTakeoverEvent(h C.uintptr_t, e C.fz_takeover_event) {
	watchOf(h).event(tapEvent{
		typ: uint32(e._type), pid: int64(e.pid), tag: int64(e.tag), key: int64(e.key),
		flags: uint64(e.flags), repeat: bool(e.repeat), subtype: int64(e.subtype),
	})
}

//export fzTakeoverDisabled
func fzTakeoverDisabled(h C.uintptr_t, back C.bool) { watchOf(h).disabled(bool(back)) }

//export fzTakeoverTurn
func fzTakeoverTurn(h C.uintptr_t) C.bool { return C.bool(watchOf(h).turn()) }

//export fzTakeoverClosed
func fzTakeoverClosed(h C.uintptr_t) {
	watchOf(h).closed()
	cgo.Handle(h).Delete()
}
