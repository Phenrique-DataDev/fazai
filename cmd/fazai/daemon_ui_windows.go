//go:build windows

package main

import "github.com/nathabonfim59/fazai/internal/ui/winhud"

// newUI is the native HUD: layered Win32 windows drawn in Go (internal/ui/winhud). `--headless`
// still runs without it.
func newUI(daemonOptions) uiPart { return winhud.New() }
