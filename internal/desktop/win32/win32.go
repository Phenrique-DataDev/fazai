//go:build windows

// Package win32 implements fazai's desktop contracts on Windows with Win32 calls only: monitors
// and GDI capture (Screen), top-level windows and focus (Windows), SendInput (Input).
//
// Coordinates: the process is per-monitor DPI aware (EnableDPIAwareness), so Windows reports and
// accepts physical pixels on one virtual-desktop plane. That plane is fazai's desktop layout here:
// each output's Logical rectangle is its physical rectangle and Scale is 1. Windows has no single
// logical plane once monitors use different DPIs, and capture, hit-testing and SendInput all agree
// on physical pixels.
package win32

import (
	"errors"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procEnumDisplayMonitors           = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW               = user32.NewProc("GetMonitorInfoW")
	procMonitorFromWindow             = user32.NewProc("MonitorFromWindow")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procGetForegroundWindow           = user32.NewProc("GetForegroundWindow")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procBringWindowToTop              = user32.NewProc("BringWindowToTop")
	procShowWindow                    = user32.NewProc("ShowWindow")
	procIsIconic                      = user32.NewProc("IsIconic")
	procIsWindow                      = user32.NewProc("IsWindow")
	procIsWindowVisible               = user32.NewProc("IsWindowVisible")
	procEnumWindows                   = user32.NewProc("EnumWindows")
	procGetWindowTextW                = user32.NewProc("GetWindowTextW")
	procGetWindowTextLengthW          = user32.NewProc("GetWindowTextLengthW")
	procGetWindowLongPtrW             = user32.NewProc("GetWindowLongPtrW")
	procGetWindow                     = user32.NewProc("GetWindow")
	procGetWindowThreadProcessId      = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput             = user32.NewProc("AttachThreadInput")
	procSendInput                     = user32.NewProc("SendInput")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	procCloseDesktop                  = user32.NewProc("CloseDesktop")

	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procBitBlt             = gdi32.NewProc("BitBlt")

	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

type rect struct{ Left, Top, Right, Bottom int32 }

type point struct{ X, Y int32 }

// perMonitorAwareV2 is DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2.
const perMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4

// EnableDPIAwareness makes Windows report and accept physical pixels on every monitor. Call it
// once at startup, before any window exists; afterwards the call fails and the earlier mode stays.
// ERROR_ACCESS_DENIED means the mode was already set (an earlier call, or the manifest): not a
// failure.
func EnableDPIAwareness() error {
	if err := procSetProcessDpiAwarenessContext.Find(); err != nil {
		return err // Windows older than 10 1703
	}
	if r, _, err := procSetProcessDpiAwarenessContext.Call(perMonitorAwareV2); r == 0 && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return err
	}
	return nil
}
