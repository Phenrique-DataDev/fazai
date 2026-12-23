package winhud

import (
	"errors"
	"fmt"
)

var errKeepsKeys = errors.New("still has the keyboard")

// macWindow is a window that takes the keyboard, as the overlay drives it: the prompt or the
// settings, on the main thread. A pointer guard always hides it, since without the mouse it would
// still get what fazai types.
//
// It takes the keyboard back after a guard only if it had it and the guard was a capture's.
// After a pointer guard the app fazai worked in has it, and must keep it.
type macWindow struct {
	name string
	// everywhere is a window that is on every Space, so one missing means something.
	everywhere bool
	shown      *macPresenter
	show       func(key bool) (visible bool, number int, err error)
	hide       func() (visible, key bool, err error)
	isKey      func() bool

	num   int
	key   bool // the next showing takes the keyboard
	yield bool // a pointer guard is why it goes
}

var _ surfaceOps = (*macWindow)(nil)

func (w *macWindow) handle() uintptr { return uintptr(max(w.num, 0)) }

func (w *macWindow) setVisible(on bool) error {
	if on {
		w.yield = false
		visible, number, err := w.show(w.key)
		if number > 0 {
			w.num = number
		}
		switch {
		case err != nil:
			return err
		case !visible || number <= 0:
			return fmt.Errorf("winhud: the %s did not show", w.name)
		}
		w.shown.meant(number, true, w.everywhere)
		return nil
	}
	w.key = w.isKey() && !w.yield
	w.shown.meant(w.num, false, w.everywhere)
	visible, key, err := w.hide()
	switch {
	case err != nil:
		return err
	case visible:
		return fmt.Errorf("winhud: the %s did not hide", w.name)
	case key:
		return fmt.Errorf("winhud: the %s %w", w.name, errKeepsKeys)
	}
	return nil
}

// setPassThrough always refuses, so the guard hides the window.
func (w *macWindow) setPassThrough(on bool) error {
	if on {
		w.key, w.yield = false, true
		return fmt.Errorf("winhud: the %s cannot let input through", w.name)
	}
	return nil
}

// bringUp shows the window for the user, with the keyboard, or as soon as the guards allow.
func (w *macWindow) bringUp(ref *surfaceRef) error {
	w.key = true
	if ref.intended && ref.shownNow() {
		return w.setVisible(true)
	}
	return ref.setIntended(true)
}

func (w *macWindow) present(*canvas, int, int) error {
	return fmt.Errorf("winhud: the %s draws itself", w.name)
}

func (w *macWindow) destroy() error {
	w.shown.meant(w.num, false, w.everywhere)
	return nil
}
