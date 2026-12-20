//go:build windows

package main

import (
	"log/slog"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/health"
)

// backends is the platform's desktop services for the daemon core.
type backends struct {
	Screen  desktop.Screen
	Input   desktop.Input
	Windows desktop.Windows
	A11y    desktop.A11y // nil until the UI Automation backend lands: elements reports it unavailable
}

// desktopBackends builds the Win32 screen, SendInput and window backends. The process becomes
// per-monitor DPI aware first, so every backend speaks the same physical-pixel coordinates.
func desktopBackends() backends {
	if err := win32.EnableDPIAwareness(); err != nil {
		slog.Warn("win32: per-monitor DPI awareness unavailable; coordinates may be scaled", "err", err)
	}
	in := win32.NewInput()
	return backends{Screen: &win32.Screen{}, Input: in, Windows: win32.NewWindows(in)}
}

// desktopProbes checks synthetic input and capture on the interactive desktop. UI Automation is
// reported as skipped until its backend exists.
func desktopProbes() []health.Probe {
	return []health.Probe{
		health.DesktopProbe(health.DesktopOptions{Capabilities: win32.ProbeCapabilities}),
		health.A11yProbe(nil),
	}
}
