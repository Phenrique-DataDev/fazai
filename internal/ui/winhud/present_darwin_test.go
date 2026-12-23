package winhud

import (
	"errors"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// presenterRig is a presenter over a scripted window server and a clock that only sleeping moves.
type presenterRig struct {
	p      *macPresenter
	t      time.Time
	list   func(look int) ([]cocoa.Window, error)
	looks  int
	slept  time.Duration
	shorts int // sleeps shorter than the frames' wait
}

func newPresenterRig(list func(look int) ([]cocoa.Window, error)) *presenterRig {
	r := &presenterRig{t: time.Unix(1000, 0), list: list}
	r.p = newMacPresenter(func() ([]cocoa.Window, error) { r.looks++; return r.list(r.looks) })
	r.p.now = func() time.Time { return r.t }
	r.p.sleep = func(d time.Duration) {
		r.t = r.t.Add(d)
		r.slept += d
		if d < settleFrames*r.p.frame() {
			r.shorts++
		}
	}
	return r
}

func capsuleWindow(n int) cocoa.Window { return cocoa.Window{Number: n, Level: cocoa.StatusLevel + 1} }

func TestFlushWaitsForTheWindowServer(t *testing.T) {
	r := newPresenterRig(func(look int) ([]cocoa.Window, error) {
		if look <= 3 {
			return []cocoa.Window{capsuleWindow(7)}, nil
		}
		return nil, nil
	})
	if err := r.p.flush(); err != nil {
		t.Fatal(err)
	}
	if r.shorts != 3 || r.looks != 5 {
		t.Errorf("%d looks and %d short waits, want three until it left and one after the frames", r.looks, r.shorts)
	}
	if r.slept < 2*time.Second/60 {
		t.Errorf("waited %v, less than two frames", r.slept)
	}
}

func TestFlushFailsClosed(t *testing.T) {
	stuck := newPresenterRig(func(int) ([]cocoa.Window, error) { return []cocoa.Window{capsuleWindow(7)}, nil })
	if err := stuck.p.flush(); !errors.Is(err, errStillOnScreen) {
		t.Errorf("a window that never leaves: %v", err)
	}
	if stuck.slept < serverWait || stuck.slept > 2*serverWait {
		t.Errorf("gave up after %v", stuck.slept)
	}
	broken := errors.New("no answer")
	deaf := newPresenterRig(func(int) ([]cocoa.Window, error) { return nil, broken })
	if err := deaf.p.flush(); !errors.Is(err, broken) || deaf.looks != 1 {
		t.Errorf("a server that can't say: %v after %d looks", err, deaf.looks)
	}
	// One that turns up while the frames pass, such as a tooltip, is seen too.
	late := newPresenterRig(func(look int) ([]cocoa.Window, error) {
		if look == 1 {
			return nil, nil
		}
		return []cocoa.Window{{Number: 9, Level: 0}}, nil
	})
	if err := late.p.flush(); !errors.Is(err, errStillOnScreen) {
		t.Errorf("a window that came up late: %v", err)
	}
}

func TestFlushKnowsWhatBelongs(t *testing.T) {
	r := newPresenterRig(func(int) ([]cocoa.Window, error) {
		return []cocoa.Window{capsuleWindow(7), {Number: 8, Level: cocoa.StatusLevel}}, nil
	})
	r.p.meant(7, true, true)
	if err := r.p.flush(); err != nil {
		t.Errorf("a panel meant to be there and the menu bar icon: %v", err)
	}
	r.p.meant(7, false, true)
	if err := r.p.flush(); !errors.Is(err, errStillOnScreen) {
		t.Errorf("a panel meant to be gone: %v", err)
	}
}

func TestConfirmNeedsThePanels(t *testing.T) {
	r := newPresenterRig(func(int) ([]cocoa.Window, error) { return nil, nil })
	r.p.meant(3, true, false) // on another Space, perhaps
	if err := r.p.confirm(); err != nil {
		t.Errorf("a window of one Space: %v", err)
	}
	r.p.meant(7, true, true)
	if err := r.p.flush(); err != nil {
		t.Errorf("flush minds a missing panel: %v", err)
	}
	if err := r.p.confirm(); !errors.Is(err, errNotOnScreen) {
		t.Errorf("a panel that is not on screen: %v", err)
	}
}

func TestSlowDisplayWaitsLonger(t *testing.T) {
	r := newPresenterRig(func(int) ([]cocoa.Window, error) { return nil, nil })
	r.p.setFPS(24)
	if err := r.p.flush(); err != nil {
		t.Fatal(err)
	}
	if r.slept < 2*time.Second/24 {
		t.Errorf("waited %v for a 24 Hz display", r.slept)
	}
	r.p.setFPS(240)
	if r.p.frame() < time.Second/defaultFPS {
		t.Error("a fast display shortened the wait")
	}
}
