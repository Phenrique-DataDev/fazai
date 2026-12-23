package ax

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// focusTime bounds one Focus: long enough for the animation between two Spaces.
	focusTime = 3 * time.Second
	focusPoll = 50 * time.Millisecond
	// listTime bounds Lists, which runs inside every window listing that needs it.
	listTime = 300 * time.Millisecond
)

// focuser brings windows to the front, one at a time.
type focuser[E comparable] struct {
	c       client[E]
	session func() error
	act     func() error // nil only in tests
	self    int
	limit   time.Duration
	gate    chan struct{}
}

func newFocuser[E comparable](c client[E], session, act func() error, self int) *focuser[E] {
	return &focuser[E]{c: c, session: session, act: act, self: self, limit: focusTime, gate: make(chan struct{}, 1)}
}

// Lists tells which of an application's windows Accessibility lists too. Those it doesn't are helpers
// attached to another window: a sheet, or the spelling suggestion under a word. All of ws must have
// the same PID. It never waits long: an application may be stuck, and Focus may be running.
func (f *focuser[E]) Lists(ctx context.Context, ws []Window) ([]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(ws) == 0 {
		return nil, nil
	}
	if !f.c.trusted() {
		return nil, ErrPermission
	}
	select {
	case f.gate <- struct{}{}:
	default:
		return nil, errBusy
	}
	type answer struct {
		listed []bool
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		defer func() { <-f.gate }()
		els, err := f.c.windows(ws[0].PID)
		listed := make([]bool, len(ws))
		for _, el := range els {
			for i, w := range ws {
				listed[i] = listed[i] || sameRect(el.bounds, w.Bounds)
			}
			f.c.release(el.el)
		}
		done <- answer{listed, err}
	}()
	t := time.NewTimer(listTime)
	defer t.Stop()
	select {
	case a := <-done:
		if a.err != nil {
			return nil, fmt.Errorf("ax: listing the application's windows: %w", a.err)
		}
		return a.listed, nil
	case <-t.C:
		return nil, errBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Focus un-minimizes and raises a window and activates its application, then checks that the
// window really has the focus: macOS treats activation as a request and may ignore it. confirm, if
// set, is a second opinion the caller asks for after Accessibility agrees. Nothing more is sent
// once ctx is done.
func (f *focuser[E]) Focus(ctx context.Context, want Window, confirm func() (bool, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if want.PID <= 0 || want.PID == f.self {
		return errors.New("ax: fazai doesn't focus its own windows")
	}
	if f.session != nil {
		if err := f.session(); err != nil {
			return fmt.Errorf("ax: %w", err)
		}
	}
	if !f.c.trusted() {
		return ErrPermission
	}
	select {
	case f.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	tctx, cancel := context.WithTimeout(ctx, f.limit)
	done := make(chan error, 1)
	go func() {
		defer func() { <-f.gate }()
		defer cancel()
		done <- f.focus(tctx, want, confirm)
	}()
	var err error
	select {
	case err = <-done:
	case <-tctx.Done():
		// Whoever cancelled gets an answer at once. After a mere timeout the reason is worth a
		// moment. A stuck application's last call ends by itself, and no other follows.
		grace := 100 * time.Millisecond
		if ctx.Err() != nil {
			grace = 0
		}
		select {
		case err = <-done:
		case <-time.After(grace):
			err = tctx.Err()
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return errors.New("ax: macOS did not bring the window to the front")
	}
	return err
}

func (f *focuser[E]) focus(ctx context.Context, want Window, confirm func() (bool, error)) error {
	el, minimized, err := f.find(ctx, want)
	if err != nil {
		return err
	}
	defer f.c.release(el)
	// step sends one request unless the caller left. Only a missing permission or a stuck or
	// vanished application ends it early: the check below decides what counts.
	step := func(call func() error) error {
		if err := f.may(ctx); err != nil {
			return err
		}
		err := call()
		if errors.Is(err, ErrPermission) || errors.Is(err, errGone) || errors.Is(err, errBusy) {
			return fmt.Errorf("ax: focusing the window: %w", err)
		}
		return nil
	}
	steps := []func() error{
		func() error { return f.unhide(ctx, want.PID) },
		func() error {
			if !minimized {
				return nil
			}
			return f.c.setBool(el, attrMinimized, false)
		},
		func() error { return f.c.perform(el, actionRaise) },
		func() error { return f.c.setBool(el, attrMain, true) },
		func() error { return f.c.activate(want.PID) },
		func() error { return f.c.setAppFlag(want.PID, attrFrontmost, true) },
	}
	for _, s := range steps {
		if err := step(s); err != nil {
			return err
		}
	}
	for {
		ok, err := f.has(want, minimized)
		if err != nil {
			return err
		}
		if ok && confirm != nil {
			if ok, err = confirm(); err != nil {
				return err
			}
		}
		if ok {
			return nil
		}
		if err := pause(ctx, focusPoll); err != nil {
			return err
		}
	}
}

// may is asked right before every request: the caller is still there and fazai may act.
func (f *focuser[E]) may(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.act != nil {
		if err := f.act(); err != nil {
			return fmt.Errorf("ax: %w", err)
		}
	}
	return nil
}

func (f *focuser[E]) unhide(ctx context.Context, pid int) error {
	hidden, err := f.c.appFlag(pid, attrHidden)
	if err != nil || !hidden {
		return err
	}
	if err := f.may(ctx); err != nil { // reading it may have taken a while
		return err
	}
	return f.c.setAppFlag(pid, attrHidden, false)
}

// find returns the window's element. Accessibility lists only the windows of the current Space, so
// when it is missing the application is activated, which usually switches to the Space holding its
// windows, and the search goes on until ctx ends.
func (f *focuser[E]) find(ctx context.Context, want Window) (E, bool, error) {
	var none E
	for try := 0; ; try++ {
		if err := ctx.Err(); err != nil {
			return none, false, fmt.Errorf("ax: %w", errNoWindow)
		}
		ws, err := f.c.windows(want.PID)
		if err != nil {
			return none, false, fmt.Errorf("ax: listing the application's windows: %w", err)
		}
		i, err := matchWindow(ws, want)
		for j := range ws {
			if err != nil || j != i {
				f.c.release(ws[j].el)
			}
		}
		if err == nil {
			return ws[i].el, ws[i].minimized, nil
		}
		if !errors.Is(err, errNoWindow) {
			return none, false, fmt.Errorf("ax: %w", err)
		}
		if try == 0 {
			if err := f.may(ctx); err != nil {
				return none, false, err
			}
			if err := f.unhide(ctx, want.PID); errors.Is(err, errBusy) || errors.Is(err, errGone) {
				return none, false, fmt.Errorf("ax: activating the application: %w", err)
			}
			if err := f.may(ctx); err != nil {
				return none, false, err
			}
			_ = f.c.activate(want.PID) // a refusal shows as a window that never appears
		}
		if err := pause(ctx, focusPoll); err != nil {
			return none, false, fmt.Errorf("ax: %w", errNoWindow)
		}
	}
}

// has reports whether the application is frontmost and the window is its focused one, or its main
// one while a sheet of it has the keyboard. A window coming out of the Dock may still be moving,
// so its place is not compared then.
func (f *focuser[E]) has(want Window, moving bool) (bool, error) {
	front, err := f.c.appFlag(want.PID, attrFrontmost)
	if err != nil || !front {
		return false, notBusy(err)
	}
	ws, err := f.c.windows(want.PID)
	if err != nil {
		return false, notBusy(err)
	}
	defer func() {
		for _, w := range ws {
			f.c.release(w.el)
		}
	}()
	for _, w := range ws {
		if (w.focused || w.main) && !w.minimized &&
			(sameRect(w.bounds, want.Bounds) || moving && want.Title != "" && sameTitle(w.title, want.Title)) {
			return true, nil
		}
	}
	return false, nil
}

// notBusy lets a poll go on over an application that is busy coming to the front.
func notBusy(err error) error {
	if errors.Is(err, errBusy) || errors.Is(err, errUnsupported) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ax: checking the focus: %w", err)
	}
	return nil
}

func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
