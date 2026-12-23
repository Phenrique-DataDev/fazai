package health

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

func TestTakeoverProbeInputMonitoring(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		err := fmt.Errorf("takeover: %w", takeover.ErrInputMonitoring)
		report(takeover.Health{Fault: err.Error()})
		return err
	}}
	got := checkTakeover(context.Background(), w, true)
	if got.Status != Failed || !strings.Contains(got.Fix, "Input Monitoring") {
		t.Errorf("got %+v", got)
	}
}
