package takeover

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"
)

// The Windows watcher's portable half: what a low-level hook message means and how one watcher
// run starts, reports and stops. It has no build tag so it is tested on every platform against a
// fake hookBackend; hook_windows.go supplies the real hooks. The macOS watcher (tap.go) reuses the
// sink and the run lifecycle, not the message classification or the hook replacement.
//
// Windows marks input that SendInput produced (fazai's own included) with an injected flag. Such
// input is never the human: the same rule as virtual uinput devices on Linux. A remote-control
// tool that injects input is therefore not seen either.

// Win32 values the classification uses (winuser.h).
const (
	wmKeyDown     = 0x0100
	wmKeyUp       = 0x0101
	wmSysKeyDown  = 0x0104
	wmSysKeyUp    = 0x0105
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmMouseHWheel = 0x020E

	llkhfLowerILInjected = 0x02
	llkhfInjected        = 0x10
	llkhfUp              = 0x80
	llmhfInjected        = 0x01
	llmhfLowerILInjected = 0x02

	vkEscape = 0x1B
)

const (
	hookHeartbeat    = 200 * time.Millisecond
	hookCoalesce     = 25 * time.Millisecond
	hookStartTimeout = 2 * time.Second
	hookStopTimeout  = 2 * time.Second
	hookStopRetry    = 50 * time.Millisecond
	// hookPulse is how often the hook thread's message loop proves it is turning; hookStall
	// without one means the hooks may no longer be serviced and health must not read healthy.
	hookPulse = 100 * time.Millisecond
	hookStall = time.Second
	hookQueue = 256
	// Windows removes a low-level hook whose callback once outlasted LowLevelHooksTimeout and
	// says nothing, and no call tells whether a hook is still in. So the hooks are replaced
	// every hookRearm, which bounds how long pause-on-touch and Esc can be dead in the middle of
	// a turn (a turn also asks for it as it starts, see Runner.Rearm). A replacement is four cheap
	// calls, so the bound is kept short; much shorter would only keep jumping ahead of other
	// programs' hooks in the chain for little gain. A failed replacement is retried sooner.
	hookRearm      = 5 * time.Second
	hookRearmRetry = time.Second
	// hookLate is a gap between two turns of the hook loop that a callback may have timed out in:
	// the pulse timer turns it every hookPulse, so a longer gap means the thread was stuck (in a
	// slow callback, or starved), which is what makes Windows drop a hook. The hooks are then
	// replaced at once rather than up to hookRearm later. It stays under the 1 s cap Windows 7 and
	// later put on LowLevelHooksTimeout; a false alarm costs only a replacement.
	hookLate = 2 * hookPulse
)

var (
	// errHooksBusy means another watcher in this process still owns the hooks (or is still
	// stopping): the callbacks are process-wide, so only one run may deliver at a time.
	errHooksBusy = errors.New("takeover: another watcher is running or still stopping")
	// errHooksStopTimeout means the hook thread did not exit in time; the hooks stay owned until
	// it does, so a later run is refused rather than doubled.
	errHooksStopTimeout = errors.New("takeover: the input hooks didn't stop in time")
)

// hookSink receives the hook callbacks' messages and queues human input for the run loop. key
// and mouse run only on the hook thread, one message at a time, so their state needs no lock.
type hookSink struct {
	now    func() time.Time
	events chan Event
	// escape holds an Escape that found events full: cancelling must never be lost.
	escape chan Event
	// pulse is signalled by the hook thread's message loop each time it turns.
	pulse chan struct{}
	// rearm asks the hook thread to replace its hooks now instead of when they are next due.
	rearm atomic.Bool
	// degraded is the health to report while a hook couldn't be replaced; nil while all is well.
	degraded atomic.Pointer[Health]
	// alerts carries health that must be reported at once, even if it has already recovered: input
	// may have been missed. Only the macOS watcher sends any.
	alerts chan Health

	down        [256]bool // physical keys held, so auto-repeat adds nothing (as on Linux)
	lastPointer time.Time
	lastWheel   time.Time
}

func newHookSink(now func() time.Time) *hookSink {
	return &hookSink{now: now, events: make(chan Event, hookQueue), escape: make(chan Event, 1), pulse: make(chan struct{}, 1), alerts: make(chan Health, 4)}
}

// loopAlive is called by the hook thread's message loop on every message it takes, timer
// ticks included. It never blocks.
func (s *hookSink) loopAlive() {
	select {
	case s.pulse <- struct{}{}:
	default:
	}
}

// alert queues h for an immediate report. It never blocks: when the queue is full, faults are
// already on their way.
func (s *hookSink) alert(h Health) {
	select {
	case s.alerts <- h:
	default:
	}
}

// health is what the watcher reports while the hook thread is up.
func (s *hookSink) health() Health {
	if h := s.degraded.Load(); h != nil {
		return *h
	}
	return Health{Alive: true, Keyboard: true, Pointer: true}
}

// key handles one WH_KEYBOARD_LL message.
func (s *hookSink) key(wParam uintptr, vk, flags uint32) {
	if flags&(llkhfInjected|llkhfLowerILInjected) != 0 {
		return
	}
	tracked := vk < uint32(len(s.down))
	if flags&llkhfUp != 0 || wParam == wmKeyUp || wParam == wmSysKeyUp {
		if tracked {
			s.down[vk] = false
		}
		return
	}
	if wParam != wmKeyDown && wParam != wmSysKeyDown {
		return
	}
	if tracked {
		if s.down[vk] {
			return // auto-repeat: the first press already signalled takeover
		}
		s.down[vk] = true
	}
	if vk == vkEscape {
		s.send(Escape)
		return
	}
	s.send(Key)
}

// mouse handles one WH_MOUSE_LL message. Button releases add nothing.
func (s *hookSink) mouse(wParam uintptr, flags uint32) {
	if flags&(llmhfInjected|llmhfLowerILInjected) != 0 {
		return
	}
	switch wParam {
	case wmMouseMove:
		s.coalesced(&s.lastPointer, Pointer)
	case wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown:
		s.send(Click)
	case wmMouseWheel, wmMouseHWheel:
		s.coalesced(&s.lastWheel, Wheel)
	}
}

func (s *hookSink) coalesced(last *time.Time, k Kind) {
	now := s.now()
	if !last.IsZero() && now.Sub(*last) < hookCoalesce {
		return
	}
	*last = now
	s.sendAt(k, now)
}

func (s *hookSink) send(k Kind) { s.sendAt(k, s.now()) }

// sendAt never blocks: Windows silently removes a hook that is slow to return, so a full queue
// loses an event rather than the hook. Any one event pauses, so losing the rest costs nothing;
// an Escape falls back to its own slot.
func (s *hookSink) sendAt(k Kind, at time.Time) {
	ev := Event{Kind: k, At: at}
	select {
	case s.events <- ev:
		return
	default:
	}
	if k == Escape {
		select {
		case s.escape <- ev:
		default: // an Escape is already pending
		}
	}
}

// hookBackend installs the native hooks. start returns at once; the session says when the hooks
// are in.
type hookBackend interface {
	start(sink *hookSink) hookSession
}

// hookSession is one hook thread.
type hookSession interface {
	// ready yields one value: nil once both hooks are installed, else why not (whatever was
	// installed already released).
	ready() <-chan error
	// stop asks the thread to unhook and exit. It may be called before ready and more than once.
	stop() error
	// done is closed after the thread has released its hooks and exited.
	done() <-chan struct{}
	// err is why the thread ended (nil after a clean requested stop); valid once done is closed.
	err() error
}

// activeHooks is the sink the process-wide hook callbacks deliver to; nil while no run owns them.
var activeHooks atomic.Pointer[hookSink]

// requestRearm asks the running watcher, if any, to replace its hooks. It never blocks; the hook
// thread sees the request at its next message, at most hookPulse later.
func requestRearm() {
	if s := activeHooks.Load(); s != nil {
		s.rearm.Store(true)
	}
}

// hookRunner is the lifecycle of the Windows and macOS watchers, over any backend.
type hookRunner struct {
	backend      hookBackend
	now          func() time.Time
	startTimeout time.Duration
	stopTimeout  time.Duration
	stopRetry    time.Duration
	heartbeat    time.Duration
	stall        time.Duration
}

func newHookRunner(b hookBackend) hookRunner {
	return hookRunner{
		backend:      b,
		now:          time.Now,
		startTimeout: hookStartTimeout,
		stopTimeout:  hookStopTimeout,
		stopRetry:    hookStopRetry,
		heartbeat:    hookHeartbeat,
		stall:        hookStall,
	}
}

// run installs the hooks, forwards human input to emit and reports health on start and every
// heartbeat until ctx ends or the hook thread dies. The hooks are released on every way out; if
// the thread outlives stopTimeout the hooks stay owned until it exits and run says so.
func (h hookRunner) run(ctx context.Context, emit func(Event), report func(Health)) error {
	sink := newHookSink(h.now)
	if !activeHooks.CompareAndSwap(nil, sink) {
		report(Health{Fault: errHooksBusy.Error()})
		return errHooksBusy
	}
	sess := h.backend.start(sink)

	start := time.NewTimer(h.startTimeout)
	defer start.Stop()
	select {
	case err := <-sess.ready():
		if err != nil {
			stopErr := h.release(sess, sink)
			fault := "takeover: " + err.Error()
			report(Health{Fault: fault})
			return errors.Join(fmt.Errorf("takeover: %w", err), stopErr)
		}
	case <-ctx.Done():
		return cancelled(ctx, h.release(sess, sink))
	case <-start.C:
		stopErr := h.release(sess, sink)
		const fault = "takeover: the input hooks didn't start in time"
		report(Health{Fault: fault})
		return errors.Join(errors.New(fault), stopErr)
	}

	report(sink.health())
	lastPulse := h.now()
	beat := time.NewTicker(h.heartbeat)
	defer beat.Stop()
	for {
		// An Escape that overflowed the queue goes out before anything else is waited on.
		select {
		case ev := <-sink.escape:
			emit(ev)
		default:
		}
		select {
		case <-ctx.Done():
			return cancelled(ctx, h.release(sess, sink))
		case <-sess.done():
			// The thread is gone, so release only hands the hooks back; its result is sess.err(),
			// already part of the error below.
			_ = h.release(sess, sink)
			err := errors.New("takeover: the input hook thread stopped")
			if cause := sess.err(); cause != nil {
				err = fmt.Errorf("takeover: the input hook thread stopped: %w", cause)
			}
			report(Health{Fault: err.Error()})
			return err
		case ev := <-sink.escape:
			emit(ev)
		case ev := <-sink.events:
			emit(ev)
		case a := <-sink.alerts:
			report(a)
		case <-sink.pulse:
			lastPulse = h.now()
		case <-beat.C:
			// A pulse already queued counts: the loop turned even if this select saw the tick first.
			select {
			case <-sink.pulse:
				lastPulse = h.now()
			default:
			}
			if h.now().Sub(lastPulse) > h.stall {
				const fault = "takeover: the input hooks stopped responding"
				report(Health{Fault: fault})
				return errors.Join(errors.New(fault), h.release(sess, sink))
			}
			report(sink.health())
		}
	}
}

// cancelled is a run's result when ctx ended it: ctx's error itself when the hooks came off
// cleanly, so callers comparing against context.Canceled keep working; otherwise both, so a
// cleanup failure is never mistaken for a clean stop.
func cancelled(ctx context.Context, stopErr error) error {
	if stopErr == nil {
		return ctx.Err()
	}
	return errors.Join(ctx.Err(), stopErr)
}

// release stops the session and waits, bounded, for its thread to exit, asking again while the
// request fails, and returns whatever went wrong taking the hooks off (sess.err()). Ownership of
// the hooks passes back only once the thread is gone; on timeout a watcher hands it back
// whenever the thread does exit, and until then new runs are refused.
func (h hookRunner) release(sess hookSession, sink *hookSink) error {
	giveBack := func() { activeHooks.CompareAndSwap(sink, nil) }
	stopErr := sess.stop()
	deadline := time.NewTimer(h.stopTimeout)
	defer deadline.Stop()
	retry := time.NewTicker(h.stopRetry)
	defer retry.Stop()
	for {
		select {
		case <-sess.done():
			giveBack()
			return sess.err()
		case <-retry.C:
			if stopErr != nil {
				stopErr = sess.stop()
			}
		case <-deadline.C:
			go func() {
				<-sess.done()
				giveBack()
			}()
			if stopErr != nil {
				return errors.Join(errHooksStopTimeout, stopErr)
			}
			return errHooksStopTimeout
		}
	}
}

// hookAPI is the native calls one hook thread makes to set up, so the order and the release of a
// partial setup are tested without Windows.
type hookAPI interface {
	installKeyboard() (uintptr, error)
	installMouse() (uintptr, error)
	uninstall(name string, h uintptr) error
	startPulse() (uintptr, error)
	stopPulse(id uintptr) error
	// keyHeld reports whether the system sees the virtual key as down now.
	keyHeld(vk uint32) bool
}

// hookSet is what one hook thread has installed. Only that thread may use it.
type hookSet struct {
	api             hookAPI
	keyboard, mouse uintptr
	timer           uintptr
	released        bool

	armed  time.Time // when the hooks were last replaced, or first seen by tick
	turned time.Time // when tick last ran
	failed bool      // the last replacement didn't fully succeed
}

// installHooks installs the keyboard hook, the mouse hook and the pulse timer, in that order.
// On failure whatever was installed is released before it returns.
func installHooks(api hookAPI) (*hookSet, error) {
	var undo []func() error
	fail := func(err error) (*hookSet, error) {
		errs := []error{err}
		for i := len(undo) - 1; i >= 0; i-- {
			errs = append(errs, undo[i]())
		}
		return nil, errors.Join(errs...)
	}
	s := &hookSet{api: api}
	var err error
	if s.keyboard, err = api.installKeyboard(); err != nil {
		return fail(fmt.Errorf("install keyboard hook: %w", err))
	}
	undo = append(undo, func() error { return api.uninstall("keyboard", s.keyboard) })
	if s.mouse, err = api.installMouse(); err != nil {
		return fail(fmt.Errorf("install mouse hook: %w", err))
	}
	undo = append(undo, func() error { return api.uninstall("mouse", s.mouse) })
	if s.timer, err = api.startPulse(); err != nil {
		return fail(fmt.Errorf("start the hook pulse timer: %w", err))
	}
	return s, nil
}

// release undoes everything in reverse order and reports every failure. It is idempotent.
func (s *hookSet) release() error {
	if s.released {
		return nil
	}
	s.released = true
	return errors.Join(
		s.api.stopPulse(s.timer),
		s.api.uninstall("mouse", s.mouse),
		s.api.uninstall("keyboard", s.keyboard),
	)
}

// pump is the hook thread's message loop, until next reports the end or quit is set. next waits for
// a message; hook callbacks run inside it, so nothing here needs dispatching.
func (s *hookSet) pump(sink *hookSink, next func() (bool, error), quit func() bool) error {
	for {
		more, err := next()
		if err != nil || !more {
			return err
		}
		sink.loopAlive()
		// stop sets quit before posting WM_QUIT. If the post failed, the pulse timer's next
		// WM_TIMER still brings the loop here within hookPulse, so the hooks come off anyway.
		if quit() {
			return nil
		}
		// The pulse timer brings the loop here even with no input at all.
		s.tick(sink)
	}
}

// tick runs on every turn of the hook thread's message loop and replaces the hooks when that is
// due, was asked for, or the loop has just come back late (see hookLate).
func (s *hookSet) tick(sink *hookSink) {
	now := sink.now()
	if s.armed.IsZero() {
		s.armed = now
	}
	late := !s.turned.IsZero() && now.Sub(s.turned) > hookLate
	s.turned = now
	wait := hookRearm
	if s.failed {
		wait = hookRearmRetry
	}
	if asked := sink.rearm.Swap(false); !asked && !late && now.Sub(s.armed) < wait {
		return
	}
	s.armed = now
	s.rearm(sink)
}

// rearm replaces both hooks, each on its own: the new one goes in before the old one comes out, so
// there is no uncovered gap, and a hook that can't be replaced keeps its old handle, which may
// well still work. While both of a pair are in, an event can reach the sink twice; that is
// harmless, since a second key press reads as auto-repeat, moves and scrolls are coalesced, and a
// second click pauses a turn that is already paused. Callbacks only run while the thread waits for
// messages, so in practice none runs in between.
func (s *hookSet) rearm(sink *hookSink) {
	kbdErr := s.replace("keyboard", &s.keyboard, s.api.installKeyboard)
	mouseErr := s.replace("mouse", &s.mouse, s.api.installMouse)
	s.forgetReleasedKeys(sink)
	s.failed = kbdErr != nil || mouseErr != nil
	if !s.failed {
		sink.degraded.Store(nil)
		return
	}
	sink.degraded.Store(&Health{
		Alive:    true,
		Keyboard: kbdErr == nil,
		Pointer:  mouseErr == nil,
		Fault:    "takeover: " + errors.Join(kbdErr, mouseErr).Error(),
	})
}

func (s *hookSet) replace(name string, h *uintptr, install func() (uintptr, error)) error {
	next, err := install()
	if err != nil {
		return fmt.Errorf("reinstall %s hook: %w", name, err)
	}
	old := *h
	*h = next
	if next == old {
		// Windows had freed the old hook and handed its handle to the new one: removing "the old"
		// would take the new hook out.
		return nil
	}
	// A failure most likely means Windows had removed the old hook already. The handle is dropped
	// rather than retried: its value may be reused, and whatever a thread still has installed goes
	// when the thread ends.
	if err := s.api.uninstall(name, old); err != nil {
		slog.Warn("takeover: couldn't remove the replaced hook", "err", err)
	}
	return nil
}

// forgetReleasedKeys drops the keys recorded as held that no longer are. A key-up that happened
// while a hook was out is never delivered, and the key's next press, Escape's included, would pass
// for auto-repeat. Asking the system, rather than clearing everything, keeps the auto-repeat of a
// key that really is held from counting as a new press. The system also answers "up" when it won't
// say (an elevated window in front) or when a later hook swallowed the press; such a held key then
// counts once more per replacement, which at worst pauses or cancels again.
func (s *hookSet) forgetReleasedKeys(sink *hookSink) {
	for vk, held := range sink.down {
		if held && !s.api.keyHeld(uint32(vk)) {
			sink.down[vk] = false
		}
	}
}
