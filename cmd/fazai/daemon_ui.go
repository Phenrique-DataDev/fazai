//go:build !windows

package main

import "github.com/nathabonfim59/fazai/internal/ui"

// Part B (UI lead) owns this file: build the GTK UI here.

func newUI(daemonOptions) uiPart { return ui.NewApp() }
