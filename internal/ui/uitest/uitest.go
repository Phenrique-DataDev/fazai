//go:build !windows

// Package uitest holds test-only helpers for verifying the fazai UI on real
// captures: WCAG contrast sampling of full-size grim PNGs, per-output scene
// loading with stale-frame detection, and decoding of the base64 PNG stream
// that internal/ui/testdata/live-capture.sh prints on Boat. It is pure Go and
// never touches GTK, a compositor or the user's desktop.
//
// Live UI tests must call Live first so they only run when explicitly opted in.
package uitest

import (
	"os"
	"testing"
)

// Contrast minimums from the WCAG: normal text needs 4.5:1 against its fill,
// large text and non-text components (status dot, focus ring) need 3:1 against
// the adjacent surface.
const (
	MinTextContrast      = 4.5
	MinComponentContrast = 3.0
)

// Live skips the test unless FAZAI_LIVE_UI=1. Live tests start or attach to a
// headless compositor on Boat and must never run against the user's session.
func Live(t *testing.T) {
	t.Helper()
	if os.Getenv("FAZAI_LIVE_UI") != "1" {
		t.Skip("set FAZAI_LIVE_UI=1 to run live UI tests")
	}
}
