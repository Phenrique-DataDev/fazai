package ax

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

var errTookOver = errors.New("the user took over")

// Nothing may change once fazai must not act, and reading still works.
func TestNoChangeWithoutLeave(t *testing.T) {
	f := form()
	var no error
	g := start(t, f, Config{Act: func() error { return no }})
	s := snap(t, g, desktop.A11yQuery{})
	send, to := find(t, s, "Send").Ref, find(t, s, "To").Ref
	no = errTookOver
	for name, err := range map[string]error{
		"click":    g.Do(ctxBG, s.ID, send, "click"),
		"focus":    g.Do(ctxBG, s.ID, to, "focus"),
		"set text": g.SetText(ctxBG, s.ID, to, "x"),
	} {
		if !errors.Is(err, errTookOver) || errors.Is(err, ErrActionUnconfirmed) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := f.done(); len(got) != 0 {
		t.Fatalf("changed all the same: %v", got)
	}
	snap(t, g, desktop.A11yQuery{})
}

// Leave is asked again before each request of a focus, so a takeover in the middle ends it.
func TestFocusStopsWhenTheUserTakesOver(t *testing.T) {
	f := background()
	fc := focusRig(t, f)
	fc.act = func() error {
		if slices.Contains(f.done(), "AXRaise 1") {
			return errTookOver
		}
		return nil
	}
	if err := fc.Focus(ctxBG, formWindow(), nil); !errors.Is(err, errTookOver) {
		t.Fatalf("%v", err)
	}
	if got := f.done(); !slices.Equal(got, []string{"AXRaise 1"}) {
		t.Fatalf("%v", got)
	}

	// Also while it looks for a window that is not listed.
	f = background()
	f.wins = nil
	fc = focusRig(t, f)
	fc.act = func() error { return errTookOver }
	if err := fc.Focus(ctxBG, formWindow(), nil); !errors.Is(err, errTookOver) || len(f.done()) != 0 {
		t.Fatalf("%v, %v", err, f.done())
	}
}

// Reading whether an application is hidden can take a second: a takeover or a cancel meanwhile must
// keep it hidden.
func TestFocusKeepsAnAppHiddenAfterATakeover(t *testing.T) {
	for _, listed := range []bool{true, false} {
		for _, cancelled := range []bool{true, false} {
			f := background()
			f.flags[attrHidden] = true
			if !listed {
				f.wins = nil
			}
			ctx, cancel := context.WithCancel(ctxBG)
			defer cancel()
			var took atomic.Bool
			f.reading = func(attr string) {
				if attr != attrHidden {
					return
				}
				if cancelled {
					cancel()
				} else {
					took.Store(true)
				}
			}
			fc := focusRig(t, f)
			fc.act = func() error {
				if took.Load() {
					return errTookOver
				}
				return nil
			}
			err, want := fc.Focus(ctx, formWindow(), nil), errTookOver
			if cancelled {
				want = context.Canceled
			}
			fc.gate <- struct{}{} // the request is over
			if got := f.done(); !errors.Is(err, want) || len(got) != 0 {
				t.Errorf("listed %t, cancelled %t: %v, %v", listed, cancelled, err, got)
			}
			<-fc.gate
		}
	}
}

func TestExportedBackendsNeedACheck(t *testing.T) {
	if err := required(nil)(); !errors.Is(err, errNoActCheck) {
		t.Fatalf("%v", err)
	}
}
