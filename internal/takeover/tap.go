package takeover

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/macinput"
)

// The macOS watcher's portable half: what an event from a listen-only CGEventTap means, and when
// the watch can be trusted. Like hooks.go, whose sink and lifecycle it reuses, it has no build tag
// so it is tested on every platform against a fake tapAPI; tap_darwin.go supplies the real tap.
//
// fazai's own events come back through the tap. One is ignored only when it carries both fazai's
// process id and macinput.EventTag; everything else, another program's synthetic input included,
// counts as the user.

// CGEventType values (CGEventTypes.h, IOLLEvent.h).
const (
	cgLeftMouseDown     = 1
	cgRightMouseDown    = 3
	cgMouseMoved        = 5
	cgLeftMouseDragged  = 6
	cgRightMouseDragged = 7
	cgKeyDown           = 10
	cgFlagsChanged      = 12
	cgSystemDefined     = 14 // NX_SYSDEFINED: media, brightness, eject and power keys
	cgScrollWheel       = 22
	cgTabletPointer     = 23
	cgTabletProximity   = 24
	cgOtherMouseDown    = 25
	cgOtherMouseDragged = 27
	cgGesture           = 29 // NSEventTypeGesture: fingers on a trackpad

	// System-defined subtypes that are keys. The others (aux mouse buttons, sleep, sticky keys)
	// repeat other events or happen on their own.
	sysPowerKey = 1
	sysAuxKey   = 8
	sysEjectKey = 10

	macEscape = 0x35
)

const (
	// tapRequired is what a watch can't do without. macOS quietly clears the bits a process may not
	// see, so the mask it really granted is compared with this one.
	tapRequired uint64 = 1<<cgLeftMouseDown | 1<<cgRightMouseDown | 1<<cgOtherMouseDown |
		1<<cgMouseMoved | 1<<cgLeftMouseDragged | 1<<cgRightMouseDragged | 1<<cgOtherMouseDragged |
		1<<cgKeyDown | 1<<cgFlagsChanged | 1<<cgScrollWheel
	tapMask = tapRequired | 1<<cgSystemDefined | 1<<cgTabletPointer | 1<<cgTabletProximity | 1<<cgGesture

	// tapPoll is how often the permission, session and tap are checked. The tap thread turns at the
	// same pace, and the hook runner's stall limit covers both.
	tapPoll = 100 * time.Millisecond
	// tapFresh is how old the last check, or turn of the tap thread, may be for Ready to trust it.
	tapFresh = 500 * time.Millisecond
	// tapPermission is how often Input Monitoring is asked again: the answer takes 15 to 35 ms.
	tapPermission = 2 * time.Second
)

var (
	// ErrInputMonitoring means macOS doesn't let fazai watch the keyboard and mouse.
	ErrInputMonitoring = errors.New("macOS hasn't allowed fazai to watch the keyboard and mouse (System Settings, Privacy & Security, Input Monitoring)")

	errTapNotWatching = errors.New("takeover: nothing is watching the keyboard and mouse")
	errTapStale       = errors.New("takeover: the keyboard and mouse watch stopped responding")
	errTapDead        = errors.New("macOS ended the keyboard and mouse watch")
)

const (
	tapDisabledText = "takeover: macOS turned off the keyboard and mouse watch"
	tapMissedText   = "takeover: some of your keyboard or mouse input may have been missed"
	tapSecureText   = "takeover: a password field or another app is hiding the keyboard (Secure Input)"
)

// tapEvent is what the watcher reads from one CGEvent. The key code only tells Escape and
// modifiers apart; it is never kept.
type tapEvent struct {
	typ     uint32
	pid     int64 // kCGEventSourceUnixProcessID
	tag     int64 // kCGEventSourceUserData
	key     int64
	flags   uint64
	repeat  bool
	subtype int64 // system-defined events only
}

// tapClass groups events the way the hardware counters are read.
type tapClass int

const (
	tapNoClass tapClass = iota - 1
	tapKeys
	tapClicks
	tapMoves
	tapWheel
	tapClasses int = iota - 1
)

// tapCounters is how many hardware events of each class macOS has seen, whether or not a tap did.
// Only differences mean anything; the counts wrap.
type tapCounters [tapClasses]uint32

var tapClassKind = [tapClasses]Kind{Key, Click, Pointer, Wheel}

// macModifier is one modifier key in an event's flags: its own left/right bit, the other side's,
// and the bit that means either.
type macModifier struct{ own, other, any uint64 }

var macModifiers = map[int64]macModifier{
	0x37: {0x08, 0x10, 0x100000}, 0x36: {0x10, 0x08, 0x100000}, // command
	0x38: {0x02, 0x04, 0x020000}, 0x3C: {0x04, 0x02, 0x020000}, // shift
	0x3A: {0x20, 0x40, 0x080000}, 0x3D: {0x40, 0x20, 0x080000}, // option
	0x3B: {0x01, 0x2000, 0x040000}, 0x3E: {0x2000, 0x01, 0x040000}, // control
	0x3F: {0, 0, 0x800000}, // fn
}

// modifierPressed reports whether a flags-changed event is a press. When the flags can't tell, it
// is one: a key it doesn't know, a source that sets no left/right bits, and Caps Lock, which sends
// a single event per press.
func modifierPressed(key int64, flags uint64) bool {
	m, ok := macModifiers[key]
	switch {
	case !ok || flags&m.own != 0:
		return true
	case flags&m.any == 0:
		return false
	}
	return flags&m.other == 0
}

// classify says what kind of input ev is; the Kind is 0 when it adds nothing (a release or an
// auto-repeat).
func (ev tapEvent) classify() (tapClass, Kind) {
	switch ev.typ {
	case cgKeyDown:
		switch {
		case ev.repeat:
			return tapKeys, 0
		case ev.key == macEscape:
			return tapKeys, Escape
		}
		return tapKeys, Key
	case cgFlagsChanged:
		if modifierPressed(ev.key, ev.flags) {
			return tapNoClass, Key
		}
	case cgSystemDefined:
		switch ev.subtype {
		case sysPowerKey, sysAuxKey, sysEjectKey:
			return tapNoClass, Key
		}
	case cgLeftMouseDown, cgRightMouseDown, cgOtherMouseDown:
		return tapClicks, Click
	case cgMouseMoved, cgLeftMouseDragged, cgRightMouseDragged, cgOtherMouseDragged:
		return tapMoves, Pointer
	case cgTabletPointer, cgTabletProximity, cgGesture:
		return tapNoClass, Pointer
	case cgScrollWheel:
		return tapWheel, Wheel
	}
	return tapNoClass, 0
}

// tapAPI is what the watcher needs from macOS.
type tapAPI interface {
	// state never prompts.
	state() macinput.State
	// listenAllowed is the Input Monitoring permission. It never prompts.
	listenAllowed() bool
	counters() tapCounters
	// spawn starts the tap thread. On it, in this order: opened once; then, if that returned true,
	// event, disabled and turn any number of times until turn returns false; then closed once.
	// The thread turns every tapPoll even with no input at all.
	spawn(w *tapWatch) error
}

// activeTap is the watch Ready answers for; nil while none is open.
var activeTap atomic.Pointer[tapWatch]

// tapReady returns nil only while a healthy watcher is running in this process.
func tapReady() error {
	w := activeTap.Load()
	if w == nil {
		return errTapNotWatching
	}
	return w.healthy()
}

// tapBackend is the hookBackend over an event tap.
type tapBackend struct {
	api  tapAPI
	pid  int64
	poll time.Duration
}

func newTapBackend(api tapAPI) tapBackend {
	return tapBackend{api: api, pid: int64(os.Getpid()), poll: tapPoll}
}

func (b tapBackend) start(sink *hookSink) hookSession {
	w := b.watch(sink)
	go w.run()
	return w
}

func (b tapBackend) watch(sink *hookSink) *tapWatch {
	return &tapWatch{
		tapBackend: b, sink: sink,
		readyc: make(chan error, 1), donec: make(chan struct{}),
		openc: make(chan struct{}), threadc: make(chan struct{}),
	}
}

// tapWatch is one tap and the checks around it. It is the hookSession of the run that owns it.
type tapWatch struct {
	tapBackend
	sink *hookSink

	readyc  chan error
	donec   chan struct{} // the thread and the checks are both over
	openc   chan struct{} // the tap is in
	threadc chan struct{} // the tap thread is over
	quit    atomic.Bool
	loopErr error // written before donec closes

	mu      sync.Mutex
	endErr  error // why the thread is ending
	seen    [tapClasses]uint32
	turned  time.Time // the tap thread's last turn
	turns   uint64
	gaps    uint64 // how often the tap was turned off
	judged  uint64 // the gaps the last check's verdict covers
	checked time.Time
	fault   string // the last check's verdict; "" when healthy

	// Only the checking goroutine uses these.
	hist      []tapSample
	allowedAt time.Time // when Input Monitoring was last confirmed
	sawGaps   uint64
	sawTurns  uint64
}

// tapSample is what one check saw: events that reached the tap, then hardware counters. The tap's
// count is read first, so an event between the two is looked for in the tap later, not earlier.
type tapSample struct {
	seen [tapClasses]uint32
	hw   tapCounters
}

func (w *tapWatch) ready() <-chan error   { return w.readyc }
func (w *tapWatch) done() <-chan struct{} { return w.donec }
func (w *tapWatch) err() error            { return w.loopErr }

// stop asks the tap thread to end; it notices on its next turn.
func (w *tapWatch) stop() error {
	w.quit.Store(true)
	return nil
}

// run opens the tap and checks it until its thread ends.
func (w *tapWatch) run() {
	defer close(w.donec)
	if !w.api.listenAllowed() {
		w.readyc <- ErrInputMonitoring
		return
	}
	w.allowedAt = w.sink.now()
	if err := w.api.spawn(w); err != nil {
		w.readyc <- err
		return
	}
	select {
	case <-w.openc:
	case <-w.threadc:
		err := w.ended()
		if err == nil {
			err = errTapDead
		}
		w.readyc <- err
		return
	}
	// The first report must already know about a locked screen or Secure Input.
	w.check()
	activeTap.Store(w)
	defer activeTap.CompareAndSwap(w, nil)
	w.readyc <- nil

	tick := time.NewTicker(w.poll)
	defer tick.Stop()
	for {
		select {
		case <-w.threadc:
			w.loopErr = w.ended()
			return
		case <-tick.C:
			w.check()
		}
	}
}

// opened says whether the tap is in, and which events macOS really granted it. The thread goes on
// only if it returns true.
func (w *tapWatch) opened(granted uint64, err error) bool {
	switch {
	case err != nil:
	case granted&tapRequired != tapRequired:
		err = ErrInputMonitoring
	case w.quit.Load():
		err = errors.New("stopped before the watch started")
	}
	if err != nil {
		w.end(err)
		return false
	}
	w.mu.Lock()
	w.turned = w.sink.now()
	w.mu.Unlock()
	close(w.openc)
	return true
}

// event handles one event on the tap thread. It never blocks: macOS turns off a tap that is slow.
func (w *tapWatch) event(ev tapEvent) {
	class, kind := ev.classify()
	if class != tapNoClass {
		w.mu.Lock()
		w.seen[class]++ // fazai's own too, since the hardware counters may include them
		w.mu.Unlock()
	}
	if ev.pid == w.pid && ev.tag == macinput.EventTag {
		return
	}
	switch kind {
	case 0:
	case Pointer:
		w.sink.coalesced(&w.sink.lastPointer, kind)
	case Wheel:
		w.sink.coalesced(&w.sink.lastWheel, kind)
	default:
		w.sink.send(kind)
	}
}

// disabled is called when macOS turned the tap off, after trying to turn it back on. Whatever the
// user did meanwhile is lost, so it is reported even when the tap is back.
func (w *tapWatch) disabled(back bool) {
	w.mu.Lock()
	w.gaps++
	w.mu.Unlock()
	w.sink.alert(Health{Alive: true, Fault: tapDisabledText})
	if !back {
		w.end(errTapDead)
	}
}

// turn is called each time the tap thread's run loop turns; false ends the thread.
func (w *tapWatch) turn() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.turned = w.sink.now()
	w.turns++
	return w.endErr == nil && !w.quit.Load()
}

// closed is the tap thread's last call: the tap is gone.
func (w *tapWatch) closed() {
	if !w.quit.Load() {
		w.end(errTapDead)
	}
	close(w.threadc)
}

// end makes the tap thread stop on its next turn, with the first reason given.
func (w *tapWatch) end(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.endErr == nil {
		w.endErr = err
	}
}

func (w *tapWatch) ended() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.endErr
}

// healthy is nil while the tap is in, fresh and hides nothing.
func (w *tapWatch) healthy() error {
	now := w.sink.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.threadc:
		return errTapNotWatching
	default:
	}
	switch {
	case w.endErr != nil:
		return fmt.Errorf("takeover: %w", w.endErr)
	case w.quit.Load():
		return errTapNotWatching
	case w.gaps != w.judged:
		return errors.New(tapDisabledText)
	case w.fault != "":
		return errors.New(w.fault)
	case now.Sub(w.checked) > tapFresh || now.Sub(w.turned) > tapFresh:
		return errTapStale
	}
	return nil
}

// check judges the watch. A fault is reported at once, not at the next heartbeat, so one that is
// already over by then still stops fazai.
func (w *tapWatch) check() {
	h := w.judge()
	w.mu.Lock()
	changed := w.fault != h.Fault
	// Only now, together with the verdict: until then the gap itself keeps healthy from passing.
	w.fault, w.judged = h.Fault, w.sawGaps
	w.checked = w.sink.now()
	w.mu.Unlock()
	if h.Fault == "" {
		w.sink.degraded.Store(nil)
		return
	}
	w.sink.degraded.Store(&h)
	if changed {
		w.sink.alert(h)
	}
}

func (w *tapWatch) judge() Health {
	now := w.sink.now()
	if now.Sub(w.allowedAt) >= tapPermission {
		if !w.api.listenAllowed() {
			w.end(ErrInputMonitoring)
			return Health{Fault: "takeover: " + ErrInputMonitoring.Error()}
		}
		w.allowedAt = now
	}
	st := w.api.state()

	w.mu.Lock()
	s := tapSample{seen: w.seen}
	gaps, turned, turns := w.gaps, w.turned, w.turns
	w.mu.Unlock()
	gap := gaps != w.sawGaps
	w.sawGaps = gaps
	s.hw = w.api.counters()

	if turns != w.sawTurns {
		w.sawTurns = turns
		w.sink.loopAlive()
	}
	if err := st.SessionErr(); err != nil {
		w.hist = nil // the tap sees nothing of the lock screen or of another session
		return Health{Alive: true, Fault: "takeover: " + err.Error()}
	}
	if gap {
		w.hist = nil
		return Health{Alive: true, Fault: tapDisabledText}
	}
	missed := w.missed(s)
	if st.SecureInput {
		return Health{Alive: true, Pointer: true, Fault: tapSecureText}
	}
	if now.Sub(turned) > tapFresh {
		return Health{Fault: errTapStale.Error()}
	}
	if len(missed) > 0 {
		for _, k := range missed {
			w.sink.sendAt(k, now)
		}
		return Health{Alive: true, Keyboard: true, Pointer: true, Fault: tapMissedText}
	}
	return Health{Alive: true, Keyboard: true, Pointer: true}
}

// missed returns the kinds of input the hardware counted and the tap never saw: another program's
// tap swallowed it, or macOS didn't deliver it. A rise between two samples has the two after them
// to reach the tap.
func (w *tapWatch) missed(s tapSample) []Kind {
	w.hist = append(w.hist, s)
	if len(w.hist) < 4 {
		return nil
	}
	w.hist = w.hist[len(w.hist)-4:]
	var out []Kind
	for c, kind := range tapClassKind {
		if w.hist[1].hw[c] != w.hist[0].hw[c] && w.hist[3].seen[c] == w.hist[0].seen[c] {
			out = append(out, kind)
		}
	}
	return out
}
