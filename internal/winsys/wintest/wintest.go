//go:build windows

// Package wintest opens plain Win32 windows for live tests and records the messages they get, so a
// test can send input or accessibility actions to its own window and check what arrived. It is
// imported by tests only.
package wintest

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procClientToScreen      = user32.NewProc("ClientToScreen")
	procSendMessageW        = user32.NewProc("SendMessageW")
	procGetWindowTextW      = user32.NewProc("GetWindowTextW")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
)

// Messages recorded.
const (
	WMKeyDown       = 0x0100
	WMKeyUp         = 0x0101
	WMChar          = 0x0102
	WMCommand       = 0x0111
	WMMouseMove     = 0x0200
	WMLButtonDown   = 0x0201
	WMLButtonUp     = 0x0202
	WMLButtonDblClk = 0x0203
	WMRButtonDown   = 0x0204
	WMRButtonUp     = 0x0205
	WMMouseWheel    = 0x020A
	WMMouseHWheel   = 0x020E

	wmClose   = 0x0010
	wmDestroy = 0x0002

	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	wsChild            = 0x40000000
	wsTabStop          = 0x00010000
	wsBorder           = 0x00800000
	csDblClks          = 0x0008

	BSPushButton   = 0x0000
	BSAutoCheckBox = 0x0003
	BMGetCheck     = 0x00F0
	ESAutoHScroll  = 0x0080
)

// Event is one recorded message. X and Y are client coordinates for mouse messages (screen
// coordinates for the wheel), or the character / virtual key for keyboard messages.
type Event struct {
	Msg    uint32
	X, Y   int
	WParam uintptr
}

// Child is a control created inside the window.
type Child struct {
	Class, Text string
	ID          int
	Style       uint32
	X, Y, W, H  int
}

// Window is a test window running its own message loop on a locked thread.
type Window struct {
	Hwnd     uintptr
	Children map[int]uintptr
	Events   chan Event
	OriginX  int // client origin on the screen
	OriginY  int
	done     chan struct{}
}

var (
	mu      sync.Mutex
	byHwnd  = map[uintptr]*Window{}
	regOnce sync.Once
	regErr  error
	clsName = windows.StringToUTF16Ptr("fazai-wintest")
)

func wndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	mu.Lock()
	w := byHwnd[hwnd]
	mu.Unlock()
	if w != nil {
		m := uint32(msg)
		switch m {
		case WMLButtonDown, WMLButtonUp, WMLButtonDblClk, WMRButtonDown, WMRButtonUp, WMMouseMove, WMMouseWheel, WMMouseHWheel:
			w.record(Event{Msg: m, X: int(int16(lParam & 0xffff)), Y: int(int16(lParam >> 16 & 0xffff)), WParam: wParam})
		case WMKeyDown, WMKeyUp, WMChar, WMCommand:
			w.record(Event{Msg: m, WParam: wParam})
		case wmDestroy:
			procPostQuitMessage.Call(0)
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func (w *Window) record(e Event) {
	select {
	case w.Events <- e:
	default: // a test that stopped reading must not hang the window
	}
}

type wndClassEx struct {
	size, style        uint32
	wndProc            uintptr
	clsExtra, wndExtra int32
	instance, icon     uintptr
	cursor, background uintptr
	menuName           *uint16
	className          *uint16
	iconSm             uintptr
}

type msgT struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ X, Y int32 }
	private uint32
}

// Open shows a top-level window with the given title and screen rectangle, and its children.
func Open(title string, x, y, w, h int, children ...Child) (*Window, error) {
	regOnce.Do(func() {
		inst, _, _ := procGetModuleHandleW.Call(0)
		wc := wndClassEx{size: uint32(unsafe.Sizeof(wndClassEx{})), style: csDblClks, wndProc: windows.NewCallback(wndProc),
			instance: inst, background: 6 /* COLOR_WINDOW+1 */, className: clsName}
		if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			regErr = err
		}
	})
	if regErr != nil {
		return nil, fmt.Errorf("wintest: register class: %w", regErr)
	}
	win := &Window{Events: make(chan Event, 4096), Children: map[int]uintptr{}, done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer close(win.done)
		inst, _, _ := procGetModuleHandleW.Call(0)
		t, _ := windows.UTF16PtrFromString(title)
		hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsName)), uintptr(unsafe.Pointer(t)),
			wsOverlappedWindow|wsVisible, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, inst, 0)
		if hwnd == 0 {
			ready <- fmt.Errorf("wintest: create window: %w", err)
			return
		}
		mu.Lock()
		win.Hwnd = hwnd
		byHwnd[hwnd] = win
		mu.Unlock()
		for _, c := range children {
			cls, _ := windows.UTF16PtrFromString(c.Class)
			txt, _ := windows.UTF16PtrFromString(c.Text)
			ch, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(txt)),
				uintptr(wsChild|wsVisible|wsTabStop|c.Style), uintptr(c.X), uintptr(c.Y), uintptr(c.W), uintptr(c.H), hwnd, uintptr(c.ID), inst, 0)
			if ch == 0 {
				ready <- fmt.Errorf("wintest: create %s: %w", c.Class, err)
				return
			}
			win.Children[c.ID] = ch
		}
		var pt struct{ X, Y int32 }
		procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
		win.OriginX, win.OriginY = int(pt.X), int(pt.Y)
		procSetForegroundWindow.Call(hwnd)
		ready <- nil
		var m msgT
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		mu.Lock()
		delete(byHwnd, hwnd)
		mu.Unlock()
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return win, nil
}

// Close destroys the window and waits for its thread to end.
func (w *Window) Close() {
	procPostMessageW.Call(w.Hwnd, wmClose, 0, 0)
	select {
	case <-w.done:
	case <-time.After(5 * time.Second):
	}
}

// Wait returns the first event that satisfies ok, or an error after timeout. Other events are
// dropped.
func (w *Window) Wait(timeout time.Duration, ok func(Event) bool) (Event, error) {
	deadline := time.After(timeout)
	for {
		select {
		case e := <-w.Events:
			if ok(e) {
				return e, nil
			}
		case <-deadline:
			return Event{}, errors.New("wintest: timed out waiting for the window to receive the event")
		}
	}
}

// Drain discards recorded events.
func (w *Window) Drain() {
	for {
		select {
		case <-w.Events:
		default:
			return
		}
	}
}

// Text returns a control's window text.
func Text(hwnd uintptr) string {
	var buf [512]uint16
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

// Checked reports a check box's state.
func Checked(hwnd uintptr) bool {
	r, _, _ := procSendMessageW.Call(hwnd, BMGetCheck, 0, 0)
	return r == 1
}

// Rect returns a window's screen rectangle.
func Rect(hwnd uintptr) (x, y, w, h int) {
	var r struct{ L, T, R, B int32 }
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	return int(r.L), int(r.T), int(r.R - r.L), int(r.B - r.T)
}
