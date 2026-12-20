//go:build windows

package win32

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	gwOwner                  = 4
	gwlExStyle               = -20
	wsExToolWindow           = 0x00000080
	wsExNoActivate           = 0x08000000
	dwmwaExtendedFrameBounds = 9
	dwmwaCloaked             = 14
	swRestore                = 9
	idPrefix                 = "win32:"
)

// Windows lists and focuses top-level windows: the ones Alt+Tab would show.
type Windows struct {
	screen Screen
	input  *Input // focus nudges the foreground lock with an empty input; nil skips it
}

// NewWindows returns the window lister. in, when non-nil, lets Focus pass Windows' foreground
// lock the documented way: the process that sent the last input may take the foreground.
func NewWindows(in *Input) *Windows { return &Windows{input: in} }

var _ desktop.Windows = (*Windows)(nil)

var enumWindowsCallback = windows.NewCallback(func(hwnd uintptr, list *[]uintptr) uintptr {
	*list = append(*list, hwnd)
	return 1
})

// List returns the Alt+Tab windows, top of the z-order first.
func (w *Windows) List(ctx context.Context) ([]desktop.Window, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var hwnds []uintptr
	if r, _, err := procEnumWindows.Call(enumWindowsCallback, uintptr(unsafe.Pointer(&hwnds))); r == 0 {
		return nil, fmt.Errorf("win32: list windows: %w", err)
	}
	ms, err := monitors()
	if err != nil {
		return nil, err
	}
	fg, _, _ := procGetForegroundWindow.Call()
	var out []desktop.Window
	for _, h := range hwnds {
		if !switchable(h) {
			continue
		}
		out = append(out, describe(h, fg, ms))
	}
	return out, nil
}

// switchable is the Alt+Tab rule: visible, not cloaked (other virtual desktops, suspended Store
// apps), unowned, not a tool window, and titled.
func switchable(h uintptr) bool {
	if r, _, _ := procIsWindowVisible.Call(h); r == 0 {
		return false
	}
	if owner, _, _ := procGetWindow.Call(h, gwOwner); owner != 0 {
		return false
	}
	ex, _, _ := procGetWindowLongPtrW.Call(h, uintptr(gwlExStyleArg()))
	if ex&(wsExToolWindow|wsExNoActivate) != 0 {
		return false
	}
	var cloaked uint32
	if r, _, _ := procDwmGetWindowAttribute.Call(h, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4); r == 0 && cloaked != 0 {
		return false
	}
	n, _, _ := procGetWindowTextLengthW.Call(h)
	return n > 0
}

// gwlExStyleArg passes the negative index through a uintptr argument.
func gwlExStyleArg() int { return gwlExStyle }

func describe(h, fg uintptr, ms []monitor) desktop.Window {
	win := desktop.Window{ID: idPrefix + strconv.FormatUint(uint64(h), 16), Title: windowText(h), Focused: h == fg}
	var pid uint32
	procGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
	win.PID = int(pid)
	win.AppID = processName(pid)
	hm, _, _ := procMonitorFromWindow.Call(h, monitorDefaultNearest)
	for _, m := range ms {
		if m.handle == hm {
			win.Output = m.out.Name
		}
	}
	if minimized, _, _ := procIsIconic.Call(h); minimized == 0 {
		var r rect
		if res, _, _ := procDwmGetWindowAttribute.Call(h, dwmwaExtendedFrameBounds, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r)); res == 0 {
			win.Bounds = desktop.Rect{X: float64(r.Left), Y: float64(r.Top), W: float64(r.Right - r.Left), H: float64(r.Bottom - r.Top)}
		}
	}
	return win
}

func windowText(h uintptr) string {
	n, _, _ := procGetWindowTextLengthW.Call(h)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&buf[0])), n+1)
	return windows.UTF16ToString(buf)
}

// processName is the executable's base name without ".exe", the closest thing to an app ID that
// every window has ("msedge", "notepad", "Code").
func processName(pid uint32) string {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(p, 0, &buf[0], &n); err != nil {
		return ""
	}
	base := filepath.Base(windows.UTF16ToString(buf[:n]))
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// Focused returns the foreground window when it is one List would show.
func (w *Windows) Focused(ctx context.Context) (desktop.Window, bool, error) {
	ws, err := w.List(ctx)
	if err != nil {
		return desktop.Window{}, false, err
	}
	for _, win := range ws {
		if win.Focused {
			return win, true, nil
		}
	}
	return desktop.Window{}, false, nil
}

// FocusedOutput returns the monitor holding the foreground window.
func (w *Windows) FocusedOutput(ctx context.Context) (string, error) {
	return w.screen.FocusedOutput(ctx)
}

// Focus restores a minimized window and brings it to the foreground. Windows lets a process take
// the foreground only in some cases; the input nudge and the thread-input attach are the two
// documented ways, tried in that order, and the result is checked rather than assumed.
func (w *Windows) Focus(ctx context.Context, id string) error {
	h, err := parseID(id)
	if err != nil {
		return err
	}
	if r, _, _ := procIsWindow.Call(h); r == 0 {
		return fmt.Errorf("win32: window %s no longer exists", id)
	}
	if minimized, _, _ := procIsIconic.Call(h); minimized != 0 {
		procShowWindow.Call(h, swRestore)
	}
	if w.input != nil {
		_ = w.input.nudge()
	}
	if foreground(h) {
		return nil
	}
	fg, _, _ := procGetForegroundWindow.Call()
	self := windows.GetCurrentThreadId()
	fgThread, _, _ := procGetWindowThreadProcessId.Call(fg, 0)
	if fgThread != 0 && uint32(fgThread) != self {
		procAttachThreadInput.Call(uintptr(self), fgThread, 1)
		defer procAttachThreadInput.Call(uintptr(self), fgThread, 0)
	}
	procBringWindowToTop.Call(h)
	if foreground(h) {
		return nil
	}
	return fmt.Errorf("win32: Windows did not let fazai bring %s to the front", id)
}

func foreground(h uintptr) bool {
	procSetForegroundWindow.Call(h)
	for i := 0; i < 10; i++ {
		if fg, _, _ := procGetForegroundWindow.Call(); fg == h {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return false
}

func parseID(id string) (uintptr, error) {
	s, ok := strings.CutPrefix(id, idPrefix)
	if !ok {
		return 0, errors.New("win32: not a Windows window id: " + id)
	}
	v, err := strconv.ParseUint(s, 16, 64)
	if err != nil || v == 0 {
		return 0, errors.New("win32: malformed window id: " + id)
	}
	return uintptr(v), nil
}

// Handle returns the window handle behind a window ID from List, for other Win32 backends (UI
// Automation) that start from a window.
func Handle(id string) (uintptr, error) { return parseID(id) }
