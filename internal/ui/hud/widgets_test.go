//go:build !windows

package hud

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Only a panel the output capped overflows; island and banner are fixed and never scroll.
func TestOverflows(t *testing.T) {
	const outH = 500
	capped := layout.Height(layout.Panel, 1<<20, outH)
	for _, c := range []struct {
		name     string
		shape    layout.Shape
		measured int
		want     bool
	}{
		{"short panel", layout.Panel, 120, false},
		{"panel exactly at the cap", layout.Panel, capped - 2*layout.Border, false},
		{"panel one past the cap", layout.Panel, capped - 2*layout.Border + 1, true},
		{"tall panel", layout.Panel, 4000, true},
		{"island", layout.Island, 4000, false},
		{"banner", layout.Banner, 4000, false},
		{"hidden", layout.Hidden, 4000, false},
	} {
		height := layout.Height(c.shape, c.measured, outH)
		if got := overflows(c.shape, c.measured, height); got != c.want {
			t.Errorf("%s: overflows(%d in %d) = %v, want %v", c.name, c.measured, height, got, c.want)
		}
	}
}

// The reply card's heights are caps from the type and layout tokens: collapsed it stops at
// three body lines, expanded at six rows. Shorter text sets its own height (TestLiveWidgets).
func TestReplyHeights(t *testing.T) {
	for _, c := range []struct {
		expanded bool
		want     int
	}{
		{false, 3 * style.TypeBody.Line},
		{true, 6 * style.CapsuleRowH},
	} {
		if got := replyHeight(c.expanded); got != c.want {
			t.Errorf("expanded %v: reply cap %d, want %d", c.expanded, got, c.want)
		}
	}
}
