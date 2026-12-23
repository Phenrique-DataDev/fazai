//go:build darwin && cgo

package takeover

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/macinput"
)

// Without the permission nothing is opened, so this is the one real run that is safe anywhere.
func TestRunnerNeedsInputMonitoring(t *testing.T) {
	if macinput.ListenAllowed() {
		t.Skip("this process may watch input; the run would open a real event tap")
	}
	var got []Health
	err := New().Run(context.Background(), func(e Event) { t.Errorf("event %+v", e) }, func(h Health) { got = append(got, h) })
	if !errors.Is(err, ErrInputMonitoring) {
		t.Fatalf("err = %v, want ErrInputMonitoring", err)
	}
	if len(got) != 1 || got[0].OK() || got[0].Alive || got[0].Fault == "" {
		t.Fatalf("health = %+v, want one fault", got)
	}
	if Ready() == nil {
		t.Fatal("ready without a watch")
	}
}

// The hardware counters are only read. They never go back within a login session.
func TestCountersAnswer(t *testing.T) {
	a, b := (nativeTap{}).counters(), (nativeTap{}).counters()
	for c := range a {
		if b[c]-a[c] > 1<<20 {
			t.Errorf("class %d went from %d to %d", c, a[c], b[c])
		}
	}
}

// Watches the real keyboard and mouse for ten seconds and logs only the kind of each event. Use
// the keyboard, the mouse, a media key and Escape while it runs.
func TestLiveTap(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_MACOS_TAKEOVER") != "1" {
		t.Skip("set FAZAI_LIVE_MACOS_TAKEOVER=1 to open a real event tap")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	last := Health{Fault: "none yet"}
	healthy := false
	err := New().Run(ctx, func(e Event) { t.Logf("%v, delivered after %v", e.Kind, time.Since(e.At)) }, func(h Health) {
		if h != last {
			t.Logf("health %+v, Ready() = %v", h, Ready())
			last = h
		}
		healthy = healthy || h.OK()
	})
	if !errors.Is(err, context.DeadlineExceeded) || !healthy {
		t.Fatalf("run = %v, healthy = %v", err, healthy)
	}
}
