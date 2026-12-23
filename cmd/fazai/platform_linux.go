//go:build linux

package main

import (
	"context"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop/atspi"
	"github.com/nathabonfim59/fazai/internal/desktop/niri"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/health"
)

// preparePlatform readies the process before any window exists. Linux needs nothing.
func preparePlatform(daemonOptions) error { return nil }

// desktopBackends builds real Wayland screen and input, niri windows and AT-SPI. Nothing is
// opened here: the AT-SPI backend dials the accessibility bus on its first call, so a daemon
// without one still starts and elements fails in plain words.
func desktopBackends() backends {
	nc := &niri.Client{}
	screen := &wayland.Screen{}
	if nc.Available() {
		screen.FocusedOutput = nc.FocusedOutput
	}
	return backends{Screen: screen, Input: wayland.NewInput(), Windows: nc, A11y: atspi.New(atspi.Config{Windows: nc})}
}

// desktopProbes checks the compositor protocols and the accessibility bus.
func desktopProbes() []health.Probe {
	return []health.Probe{
		health.WaylandProbe(health.WaylandOptions{Capabilities: wayland.ProbeCapabilities}),
		health.A11yProbe(dialA11y),
	}
}

// dialA11y connects to the accessibility bus and closes the connection at once.
func dialA11y(ctx context.Context) error {
	t, err := atspi.Dial(ctx)
	if err != nil {
		return err
	}
	return t.Close()
}

// platformSettings has nothing to change here.
func platformSettings(s core.Settings) core.Settings { return s }
