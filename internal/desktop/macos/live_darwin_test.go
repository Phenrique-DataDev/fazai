//go:build darwin && cgo

package macos

import (
	"os"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// live skips unless the user asked for tests on the real desktop. They read the screen, the windows
// and the focused app into memory and log sizes and counts only. Nothing is clicked, typed or
// focused.
func live(t *testing.T) Desktop {
	t.Helper()
	if os.Getenv("FAZAI_LIVE_MACOS_DESKTOP") != "1" {
		t.Skip("set FAZAI_LIVE_MACOS_DESKTOP=1 to read the real screen and windows")
	}
	d := NewDesktop(nil)
	t.Cleanup(func() { d.A11y.Close() })
	return d
}

func TestLiveCapture(t *testing.T) {
	d := live(t)
	outs, err := d.Screen.Outputs(ctxBG)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outs {
		c, err := d.Screen.Capture(ctxBG, o.Name)
		if err != nil {
			t.Fatalf("%s: %v", o.Name, err)
		}
		distinct := map[[4]byte]bool{}
		for i := 0; i+4 <= len(c.Image.Pix); i += 4 * 997 {
			distinct[[4]byte(c.Image.Pix[i:i+4])] = true
		}
		t.Logf("%s (%s): %+v scale %g, image %v, %d distinct colors sampled", o.Name, o.Label, o.Logical, o.Scale, c.Image.Bounds(), len(distinct))
		if len(distinct) < 2 {
			t.Errorf("%s: a single color", o.Name)
		}
	}
}

func TestLiveWindows(t *testing.T) {
	d := live(t)
	ws, err := d.Windows.List(ctxBG)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range ws {
		t.Logf("%s %s on %q focused=%v titled=%v %+v", w.ID, w.AppID, w.Output, w.Focused, w.Title != "", w.Bounds)
	}
}

func TestLiveSnapshot(t *testing.T) {
	d := live(t)
	s, err := d.A11y.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]int{}
	for _, n := range s.Nodes {
		roles[n.Role]++
	}
	t.Logf("%s: %d nodes, %v", s.App, len(s.Nodes), roles)
}
