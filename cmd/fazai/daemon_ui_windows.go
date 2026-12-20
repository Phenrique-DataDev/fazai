//go:build windows

package main

// The GTK UI is Linux-only. Until the native layered-window HUD exists (docs/windows.md, step 5)
// the Windows daemon runs headless: events go to the log and fazai is driven with `fazai ctl`.
func newUI(daemonOptions) uiPart { return &headlessUI{} }
