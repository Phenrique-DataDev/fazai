//go:build windows

package takeover

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestHookSinkCoalescesMotion(t *testing.T) {
	s := &hookSink{events: make(chan Kind, 8)}
	for i := 0; i < 5; i++ {
		s.coalesced(&s.lastPointer, Pointer)
	}
	s.send(Click)
	if got := len(s.events); got != 2 {
		t.Fatalf("%d events, want one pointer and one click", got)
	}
	time.Sleep(coalesce + 5*time.Millisecond)
	s.coalesced(&s.lastPointer, Pointer)
	if got := len(s.events); got != 3 {
		t.Fatalf("%d events after the window, want 3", got)
	}
}

func TestHookSinkNeverBlocks(t *testing.T) {
	s := &hookSink{events: make(chan Kind, 1)}
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			s.send(Key)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("send blocked on a full queue")
	}
}

func TestRunRefusesASecondWatcher(t *testing.T) {
	activeSink.Store(&hookSink{events: make(chan Kind, 1)})
	defer activeSink.Store(nil)
	var got Health
	err := New().Run(context.Background(), func(Event) {}, func(h Health) { got = h })
	if err == nil || got.OK() {
		t.Fatalf("err %v health %+v, want a refusal", err, got)
	}
}

// TestLiveHooks installs the real hooks for a moment and checks they report healthy and come off
// cleanly. It only observes input. Opt in with FAZAI_LIVE_WIN32=1.
func TestLiveHooks(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_WIN32") == "" {
		t.Skip("set FAZAI_LIVE_WIN32=1")
	}
	for round := 0; round < 2; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 450*time.Millisecond)
		var reports []Health
		err := New().Run(ctx, func(Event) {}, func(h Health) { reports = append(reports, h) })
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("round %d: %v", round, err)
		}
		if len(reports) < 2 || !reports[0].OK() {
			t.Fatalf("round %d: reports %+v", round, reports)
		}
	}
	if activeSink.Load() != nil {
		t.Fatal("sink left active")
	}
}
