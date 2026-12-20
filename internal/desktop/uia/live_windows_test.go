//go:build windows

package uia

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop/win32"
)

// TestLiveSnapshot reads the accessibility tree of the focused window. It reads only: no action,
// no input. Opt in with FAZAI_LIVE_WIN32=1.
func TestLiveSnapshot(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_WIN32") == "" {
		t.Skip("set FAZAI_LIVE_WIN32=1")
	}
	_ = win32.EnableDPIAwareness()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	wins := win32.NewWindows(nil)
	b := New(Config{Windows: wins})
	q := desktopQuery()
	if _, ok, _ := wins.Focused(ctx); !ok {
		// The foreground may be a console or a shell surface List does not show: read any window.
		ws, err := wins.List(ctx)
		if err != nil || len(ws) == 0 {
			t.Skipf("no window to read: %v", err)
		}
		q.PID = ws[0].PID
	}
	start := time.Now()
	snap, err := b.Snapshot(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %q pid %d: %d nodes in %v", snap.App, snap.Window, snap.PID, len(snap.Nodes), time.Since(start))
	for i, n := range snap.Nodes {
		if i >= 15 {
			break
		}
		t.Logf("  %d<-%d d%d %s %q states=%v actions=%v bounds=%+v", n.Ref, n.Parent, n.Depth, n.Role, n.Name, n.States, n.Actions, n.Bounds)
	}
	if len(snap.Nodes) == 0 || snap.Nodes[0].Parent != -1 {
		t.Fatal("no root node")
	}
	// A second snapshot invalidates the first one's refs.
	again, err := b.Snapshot(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Do(ctx, snap.ID, 0, "focus"); err == nil {
		t.Error("a stale snapshot was accepted")
	}
	_ = again
}
