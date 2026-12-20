//go:build windows

package takeover

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows takeover runner: low-level keyboard and mouse hooks see every physical event before any
// window does. Events Windows marks as injected (LLKHF_INJECTED / LLMHF_INJECTED) come from
// SendInput, fazai's own included, and are not the human: the same rule as isVirtualDevice on
// Linux. A remote-control tool that injects input is therefore not seen either.

const (
	whKeyboardLL = 13
	whMouseLL    = 14

	wmQuit        = 0x0012
	wmKeyDown     = 0x0100
	wmSysKeyDown  = 0x0104
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmMouseHWheel = 0x020E

	llkhfInjected = 0x10
	llmhfInjected = 0x01
	vkEscape      = 0x1B

	winHeartbeat = 200 * time.Millisecond
	coalesce     = 25 * time.Millisecond
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procPostThreadMessageW  = user32.NewProc("PostThreadMessageW")
	procPeekMessageW        = user32.NewProc("PeekMessageW")
)

type kbdLLHook struct {
	vkCode, scanCode, flags, time uint32
	extra                         uintptr
}

type msLLHook struct {
	x, y                   int32
	mouseData, flags, time uint32
	extra                  uintptr
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	x, y    int32
	private uint32
}

// Runner watches physical input through low-level hooks. One runs at a time per process: the
// hook callbacks are process-wide.
type Runner struct {
	now func() time.Time
}

// New returns the Windows takeover runner.
func New() *Runner { return &Runner{now: time.Now} }

// hookSink is where the process-wide callbacks deliver; nil while no runner is active.
type hookSink struct {
	events      chan Kind
	lastPointer atomic.Int64
	lastWheel   atomic.Int64
}

var (
	activeSink    atomic.Pointer[hookSink]
	callbackOnce  sync.Once
	kbdCallback   uintptr
	mouseCallback uintptr
)

func makeCallbacks() {
	kbdCallback = windows.NewCallback(func(code int32, wParam uintptr, h *kbdLLHook) uintptr {
		if code >= 0 && (wParam == wmKeyDown || wParam == wmSysKeyDown) {
			if s := activeSink.Load(); s != nil {
				if h.flags&llkhfInjected == 0 {
					k := Key
					if h.vkCode == vkEscape {
						k = Escape
					}
					s.send(k)
				}
			}
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(h)))
		return r
	})
	mouseCallback = windows.NewCallback(func(code int32, wParam uintptr, h *msLLHook) uintptr {
		if code >= 0 {
			if s := activeSink.Load(); s != nil {
				if h.flags&llmhfInjected == 0 {
					switch wParam {
					case wmMouseMove:
						s.coalesced(&s.lastPointer, Pointer)
					case wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown:
						s.send(Click)
					case wmMouseWheel, wmMouseHWheel:
						s.coalesced(&s.lastWheel, Wheel)
					}
				}
			}
		}
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, uintptr(unsafe.Pointer(h)))
		return r
	})
}

// send never blocks: Windows drops a hook that is slow to return, so a full queue loses an event
// rather than the hook. The queue holds far more than the controller needs to react.
func (s *hookSink) send(k Kind) {
	select {
	case s.events <- k:
	default:
	}
}

func (s *hookSink) coalesced(last *atomic.Int64, k Kind) {
	now := time.Now().UnixNano()
	if prev := last.Load(); now-prev < int64(coalesce) {
		return
	}
	last.Store(now)
	s.send(k)
}

// Run installs the hooks on a dedicated OS thread with its own message loop, forwards human input
// to emit and reports health on start and every 200 ms, until ctx ends.
func (r *Runner) Run(ctx context.Context, emit func(Event), report func(Health)) error {
	callbackOnce.Do(makeCallbacks)
	sink := &hookSink{events: make(chan Kind, 256)}
	if !activeSink.CompareAndSwap(nil, sink) {
		report(Health{Fault: "takeover: another watcher is already running"})
		return errors.New("takeover: another watcher is already running")
	}
	defer activeSink.Store(nil)

	type started struct {
		tid uint32
		err error
	}
	ready := make(chan started, 1)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		// A message queue must exist before PostThreadMessage can stop the loop.
		var m msg
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 0)
		var mod windows.Handle
		_ = windows.GetModuleHandleEx(0, nil, &mod)
		kh, _, kerr := procSetWindowsHookExW.Call(whKeyboardLL, kbdCallback, uintptr(mod), 0)
		if kh == 0 {
			ready <- started{err: fmt.Errorf("install keyboard hook: %w", kerr)}
			return
		}
		defer procUnhookWindowsHookEx.Call(kh)
		mh, _, merr := procSetWindowsHookExW.Call(whMouseLL, mouseCallback, uintptr(mod), 0)
		if mh == 0 {
			ready <- started{err: fmt.Errorf("install mouse hook: %w", merr)}
			return
		}
		defer procUnhookWindowsHookEx.Call(mh)
		ready <- started{tid: windows.GetCurrentThreadId()}
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
		}
	}()

	st := <-ready
	if st.err != nil {
		<-loopDone
		report(Health{Alive: true, Fault: "takeover: " + st.err.Error()})
		return fmt.Errorf("takeover: %w", st.err)
	}
	defer func() {
		procPostThreadMessageW.Call(uintptr(st.tid), wmQuit, 0, 0)
		<-loopDone
	}()

	healthy := Health{Alive: true, Keyboard: true, Pointer: true}
	report(healthy)
	beat := time.NewTicker(winHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-loopDone:
			report(Health{Fault: "takeover: the input hook thread stopped"})
			return errors.New("takeover: the input hook thread stopped")
		case k := <-sink.events:
			emit(Event{Kind: k, At: r.now()})
		case <-beat.C:
			report(healthy)
		}
	}
}
