//go:build linux

package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

func TestTakeoverPermissionDenied(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		fault := "takeover: permission denied reading /dev/input (add your user to the 'input' group and log in again)"
		report(takeover.Health{Alive: true, Fault: fault})
		return fmt.Errorf("%w: %s", takeover.ErrPermission, fault)
	}}
	r := checkTakeover(context.Background(), w, true)
	if r.Status != Failed || !strings.Contains(r.Fix, "input group") || !strings.Contains(r.Fix, "log out") {
		t.Fatalf("%+v", r)
	}
}

func TestTakeoverPermissionRecognizedFromFaultAlone(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(takeover.Health{Fault: "takeover: Permission denied reading /dev/input"})
		return errors.New("stopped")
	}}
	if r := checkTakeover(context.Background(), w, true); !strings.Contains(r.Fix, "input group") {
		t.Fatalf("%+v", r)
	}
}
