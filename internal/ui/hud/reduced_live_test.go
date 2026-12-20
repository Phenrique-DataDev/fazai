//go:build !windows

package hud

import (
	"fmt"
	"math"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
)

// frames iterates the main loop until n frames have run on the capsule's clock.
func (l *liveHUD) frames(n int) {
	l.t.Helper()
	seen := 0
	id := l.h.w.capsule.AddTickCallback(func(gtk.Widgetter, gdk.FrameClocker) bool {
		seen++
		return true
	})
	defer l.h.w.capsule.RemoveTickCallback(id)
	l.iterate(fmt.Sprintf("%d frames", n), func() bool { return seen >= n })
}

// checkReducedSwitch flips reduced motion while the capsule is visible and mid-morph: the
// next frame shows it at its target size with no spring left, and it stays mapped. Switching
// back moves nothing until the next morph, which springs again.
func (l *liveHUD) checkReducedSwitch() {
	l.t.Helper()
	island := layout.Scene{Shape: layout.Island, StateClass: "fazai-thinking", Label: "Thinking"}
	banner := layout.Scene{Shape: layout.Banner, StateClass: "fazai-acting", Label: "Opening the browser", Count: "Step 2"}
	l.show(island, nil)

	l.h.apply(banner)
	l.frames(2)
	tw, th := int(l.h.pose.W.Target), int(l.h.pose.H.Target)
	// Far enough from the target that no spring, reduced or not, closes it in one frame:
	// only the switch itself can land it there.
	if gap := max(math.Abs(l.h.pose.W.X-l.h.pose.W.Target), math.Abs(l.h.pose.H.X-l.h.pose.H.Target)); gap < 8 {
		l.t.Fatalf("reduced switch: control morph only %.1f px from its target after two frames", gap)
	}

	l.h.SetReduced(true)
	if !l.h.pose.Reduced {
		l.t.Fatal("reduced switch: the pose does not hold the setting")
	}
	l.frames(1)
	if w, h := l.h.pose.Size(); w != tw || h != th {
		l.t.Errorf("reduced switch: pose %d×%d one frame after switching, want the target %d×%d", w, h, tw, th)
	}
	if l.h.sizeW != tw || l.h.sizeH != th {
		l.t.Errorf("reduced switch: capsule asked for %d×%d, want the target %d×%d", l.h.sizeW, l.h.sizeH, tw, th)
	}
	if !l.h.w.win.Visible() || !l.h.pose.Shown() {
		l.t.Error("reduced switch: the capsule left the screen")
	}
	l.settle(nil)
	if got := l.height(); got != th {
		l.t.Errorf("reduced switch: capsule laid out %d high, want %d", got, th)
	}

	// A reduced morph lands on the first frame.
	l.h.apply(island)
	l.frames(1)
	if w, h := l.h.pose.Size(); w != int(l.h.pose.W.Target) || h != int(l.h.pose.H.Target) {
		l.t.Errorf("reduced morph: pose %d×%d after one frame, want the target", w, h)
	}
	l.settle(nil)

	l.h.SetReduced(false)
	if !l.h.pose.Settled() {
		l.t.Error("switching off moved a capsule at rest")
	}
	l.h.apply(banner)
	l.frames(2)
	if l.h.pose.Settled() {
		l.t.Error("after switching off the next morph did not spring")
	}
	l.settle(nil)
}
