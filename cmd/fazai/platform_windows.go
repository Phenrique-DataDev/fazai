//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop/uia"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/health"
)

// preparePlatform makes the process per-monitor DPI aware (v2) before the UI creates any window,
// so capture, input, window geometry and the HUD share one physical-pixel coordinate space.
func preparePlatform(opts daemonOptions) error {
	return prepareDPI(opts, win32.EnableDPIAwareness)
}

// prepareDPI is preparePlatform with the Win32 call injected for tests. Without per-monitor
// awareness Windows scales what fazai captures and where it clicks, so a real daemon refuses to
// start rather than click beside its target; the scripted demo only draws and just warns.
func prepareDPI(opts daemonOptions, enable func() error) error {
	err := enable()
	if err == nil {
		return nil
	}
	if opts.Demo {
		slog.Warn("win32: per-monitor DPI awareness unavailable; the demo may look scaled", "err", err)
		return nil
	}
	return fmt.Errorf("Windows didn't allow per-monitor DPI awareness, so clicks could land beside their targets: %w", err)
}

// desktopBackends builds the Win32 screen (DXGI with a GDI fallback), SendInput, window and UI
// Automation backends. preparePlatform already made the process DPI aware. Nothing is opened
// here: DXGI and UI Automation start on first use.
func desktopBackends() backends {
	in := win32.NewInput()
	wins := win32.NewWindows(in)
	return backends{Screen: &win32.Screen{}, Input: in, Windows: wins, A11y: uia.New(uia.Config{Windows: wins})}
}

// desktopProbes checks synthetic input and capture on the interactive desktop, and that UI
// Automation answers.
func desktopProbes() []health.Probe {
	return []health.Probe{
		health.DesktopProbe(health.DesktopOptions{Capabilities: win32.ProbeCapabilities}),
		health.A11yProbe(dialA11y),
	}
}

// dialA11y starts a UI Automation backend of its own, reads the desktop root and stops it, so
// a probe never shares or leaks the worker thread the tools use.
func dialA11y(ctx context.Context) error {
	return pingAndClose(ctx, uia.New(uia.Config{}))
}

type pingCloser interface {
	Ping(ctx context.Context) error
	Close() error
}

// pingAndClose pings b and always closes it. A close failure is reported next to the ping's
// outcome, never instead of it, and never as success.
func pingAndClose(ctx context.Context, b pingCloser) error {
	err := b.Ping(ctx)
	if cerr := b.Close(); cerr != nil {
		err = errors.Join(err, fmt.Errorf("closing UI Automation: %w", cerr))
	}
	return err
}

// platformSettings has nothing to change here.
func platformSettings(s core.Settings) core.Settings { return s }
