//go:build darwin && cgo

package cocoa

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func noop() {}

func quietHandler() Handler { return Handler{Wake: noop, Timer: noop, Screens: noop, Quit: noop} }

func TestMainThreadIsMains(t *testing.T) {
	if OnMain() {
		t.Error("a test goroutine runs on the main thread")
	}
	onMain(func() {
		if !OnMain() {
			t.Error("the main goroutine left the main thread")
		}
	})
}

func TestAppKitRefusesOtherThreads(t *testing.T) {
	if err := Start(quietHandler()); err == nil {
		t.Error("the application started off the main thread")
	}
	if _, err := Screens(); err == nil {
		t.Error("displays were read off the main thread")
	}
	if _, err := NewPanel(nil); err == nil {
		t.Error("a panel was made off the main thread")
	}
}

func TestStartNeedsEveryCallback(t *testing.T) {
	onMain(func() {
		if err := Start(Handler{Wake: noop}); err == nil {
			t.Error("a handler without callbacks was taken")
		}
		if err := Run(); err == nil {
			t.Error("an application never started ran")
		}
		Finish() // nothing to finish
	})
	Signal() // nobody to wake
}

// The loop runs posted work and timers on the main thread, any goroutine can wake it, and Stop
// ends it. It can start again after Finish.
func TestRunLoop(t *testing.T) {
	const posters, each = 8, 200
	for round := range 2 {
		var (
			mu            sync.Mutex
			queued, ran   int
			wakes, ticks  int
			offMain       atomic.Bool
			runErr, start error
			armed         time.Time
			tickAfter     time.Duration
		)
		var wg sync.WaitGroup
		onMain(func() {
			h := quietHandler()
			h.Wake = func() {
				wakes++
				if !OnMain() {
					offMain.Store(true)
				}
				mu.Lock()
				ran += queued
				queued = 0
				mu.Unlock()
				if ran == posters*each && armed.IsZero() {
					armed = time.Now()
					if err := SetTimer(20 * time.Millisecond); err != nil {
						t.Error(err)
						Stop()
					}
				}
			}
			h.Timer = func() {
				ticks++
				tickAfter = time.Since(armed)
				Stop()
			}
			if start = Start(h); start != nil {
				return
			}
			defer Finish()
			for range posters {
				wg.Go(func() {
					for range each {
						mu.Lock()
						queued++
						mu.Unlock()
						Signal()
					}
				})
			}
			runErr = Run()
		})
		wg.Wait()
		if start != nil {
			t.Skipf("no window server session: %v", start)
		}
		if runErr != nil {
			t.Fatal(runErr)
		}
		if ran != posters*each || ticks != 1 {
			t.Errorf("round %d: ran %d of %d posts and %d timers", round, ran, posters*each, ticks)
		}
		if wakes > posters*each {
			t.Errorf("round %d: %d wakes for %d signals", round, wakes, posters*each)
		}
		if tickAfter < 15*time.Millisecond {
			t.Errorf("round %d: a 20 ms timer fired after %v", round, tickAfter)
		}
		if offMain.Load() {
			t.Error("a callback ran off the main thread")
		}
	}
}

func TestStopBeforeRun(t *testing.T) {
	onMain(func() {
		if err := Start(quietHandler()); err != nil {
			t.Log(err)
			return
		}
		defer Finish()
		Stop()
		if err := Run(); err != nil {
			t.Error(err)
		}
	})
}

func TestScreens(t *testing.T) {
	var ss []Screen
	var err error
	onMain(func() { ss, err = Screens() })
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) == 0 {
		t.Skip("no display")
	}
	if ss[0].Frame.X != 0 || ss[0].Frame.Y != 0 {
		t.Errorf("the main display starts at %v", ss[0].Frame)
	}
	for _, s := range ss {
		if s.Name == "" || s.Scale < 1 || s.Frame.W <= 0 || s.Visible.W <= 0 || s.Visible.H > s.Frame.H {
			t.Errorf("odd display %+v", s)
		}
	}
}

func TestWindowsListsOnlyOurs(t *testing.T) {
	ws, err := Windows()
	if err != nil {
		t.Skipf("no window server session: %v", err)
	}
	if len(ws) != 0 {
		t.Errorf("a test process with nothing on screen has windows %v", ws)
	}
}

func TestUptimeAdvances(t *testing.T) {
	a := Uptime()
	time.Sleep(5 * time.Millisecond)
	if b := Uptime(); a == 0 || b <= a || b-a > 5000 {
		t.Errorf("uptime went from %d to %d in 5 ms", a, b)
	}
}
