//go:build linux

package pointergtk

import (
	"errors"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
)

func iterateMain(d time.Duration) {
	wake := coreglib.TimeoutAdd(10, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		ctx.Iteration(true)
	}
}

func TestPendingTimeoutIsOneAsyncFailure(t *testing.T) {
	p := &Participant{timeout: 20 * time.Millisecond}
	calls := 0
	var got error
	p.pending = &pendingApply{done: func(err error) {
		calls++
		got = err
	}}
	p.armTimer()
	iterateMain(150 * time.Millisecond)
	if calls != 1 {
		t.Fatalf("done calls = %d, want 1", calls)
	}
	if !errors.Is(got, errUnconfirmed) {
		t.Fatalf("done error = %v, want %v", got, errUnconfirmed)
	}
	// A late finish path (unmap, replacement or teardown) must not acknowledge again.
	p.finishPending(nil)
	if calls != 1 {
		t.Fatalf("done calls after late finish = %d, want 1", calls)
	}
}

func TestFinishPendingCancelsDeadlineAndIsExact(t *testing.T) {
	p := &Participant{timeout: 30 * time.Millisecond}
	calls := 0
	var got error
	p.pending = &pendingApply{done: func(err error) {
		calls++
		got = err
	}}
	p.armTimer()
	p.finishPending(nil)
	iterateMain(80 * time.Millisecond)
	if calls != 1 {
		t.Fatalf("done calls = %d, want 1", calls)
	}
	if got != nil {
		t.Fatalf("done error = %v, want nil", got)
	}
	if p.timer != 0 {
		t.Fatalf("deadline source %d survived finish", p.timer)
	}
	p.finishPending(errUnconfirmed)
	if calls != 1 {
		t.Fatalf("done calls after repeated finish = %d, want 1", calls)
	}
}
