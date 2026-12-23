package takeover

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/macinput"
)

// fakeTap is macOS in memory. Its tap thread runs what the test sends it and turns by itself.
type fakeTap struct {
	mu       sync.Mutex
	st       macinput.State
	denied   bool
	hw       tapCounters
	granted  uint64
	openErr  error
	spawnErr error
	frozen   bool // the thread stops turning

	onCounters func() // in the middle of a check

	calls chan func(*tapWatch)
	ended chan struct{}
}

func newFakeTap() *fakeTap {
	return &fakeTap{st: macinput.State{OnConsole: true}, granted: tapMask, calls: make(chan func(*tapWatch)), ended: make(chan struct{})}
}

func (f *fakeTap) set(edit func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	edit()
}

func (f *fakeTap) state() macinput.State {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.st
}

func (f *fakeTap) listenAllowed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.denied
}

func (f *fakeTap) counters() tapCounters {
	if f.onCounters != nil {
		f.onCounters()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hw
}

func (f *fakeTap) spawn(w *tapWatch) error {
	if f.spawnErr != nil {
		return f.spawnErr
	}
	go func() {
		defer close(f.ended)
		defer w.closed()
		if !w.opened(f.granted, f.openErr) {
			return
		}
		tick := time.NewTicker(w.poll)
		defer tick.Stop()
		for {
			select {
			case fn := <-f.calls:
				fn(w)
			case <-tick.C:
				f.mu.Lock()
				frozen := f.frozen
				f.mu.Unlock()
				if !frozen && !w.turn() {
					return
				}
				if frozen && w.quit.Load() {
					return
				}
			}
		}
	}()
	return nil
}

const testPID = 4242

func own(ev tapEvent) tapEvent {
	ev.pid, ev.tag = testPID, macinput.EventTag
	return ev
}

// tapRun is one watcher run over a fakeTap.
type tapRun struct {
	t      *testing.T
	fake   *fakeTap
	events chan Event
	health chan Health
	cancel context.CancelFunc
	result chan error
}

func startTap(t *testing.T, f *fakeTap) *tapRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &tapRun{t: t, fake: f, events: make(chan Event, 64), health: make(chan Health, 4096), cancel: cancel, result: make(chan error, 1)}
	h := newHookRunner(tapBackend{api: f, pid: testPID, poll: 2 * time.Millisecond})
	h.heartbeat = 5 * time.Millisecond
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.result <- h.run(ctx, func(e Event) { r.events <- e }, func(h Health) { r.health <- h })
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if tapReady() == nil {
			t.Error("ready after the run ended")
		}
	})
	return r
}

func (r *tapRun) waitHealth(what string, ok func(Health) bool) Health {
	r.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case h := <-r.health:
			if ok(h) {
				return h
			}
		case <-deadline:
			r.t.Fatalf("no health report: %s", what)
		}
	}
}

func (r *tapRun) waitReady() {
	r.t.Helper()
	r.waitHealth("healthy", Health.OK)
	deadline := time.Now().Add(5 * time.Second)
	for tapReady() != nil {
		if time.Now().After(deadline) {
			r.t.Fatalf("tapReady() = %v", tapReady())
		}
		time.Sleep(time.Millisecond)
	}
}

func (r *tapRun) waitEvent(want Kind) {
	r.t.Helper()
	select {
	case ev := <-r.events:
		if ev.Kind != want || ev.At.IsZero() {
			r.t.Fatalf("event %+v, want %v", ev, want)
		}
	case <-time.After(5 * time.Second):
		r.t.Fatalf("no %v event", want)
	}
}

func (r *tapRun) waitEnd() error {
	r.t.Helper()
	select {
	case err := <-r.result:
		return err
	case <-time.After(5 * time.Second):
		r.t.Fatal("the run didn't end")
	}
	return nil
}

func TestTapClassify(t *testing.T) {
	const side = 0x100 // a bit that says nothing about modifiers
	for _, tt := range []struct {
		name  string
		ev    tapEvent
		class tapClass
		kind  Kind
	}{
		{"key", tapEvent{typ: cgKeyDown, key: 8}, tapKeys, Key},
		{"escape", tapEvent{typ: cgKeyDown, key: macEscape}, tapKeys, Escape},
		{"escape repeating", tapEvent{typ: cgKeyDown, key: macEscape, repeat: true}, tapKeys, 0},
		{"key repeating", tapEvent{typ: cgKeyDown, key: 8, repeat: true}, tapKeys, 0},
		{"command down", tapEvent{typ: cgFlagsChanged, key: 0x37, flags: 0x100008}, tapNoClass, Key},
		{"command up", tapEvent{typ: cgFlagsChanged, key: 0x37, flags: side}, tapNoClass, 0},
		{"left shift up, right held", tapEvent{typ: cgFlagsChanged, key: 0x38, flags: 0x020004}, tapNoClass, 0},
		{"left shift down, right held", tapEvent{typ: cgFlagsChanged, key: 0x38, flags: 0x020006}, tapNoClass, Key},
		{"shift down without sides", tapEvent{typ: cgFlagsChanged, key: 0x38, flags: 0x020000}, tapNoClass, Key},
		{"shift down without sides, control held", tapEvent{typ: cgFlagsChanged, key: 0x38, flags: 0x060001}, tapNoClass, Key},
		{"shift up, control held", tapEvent{typ: cgFlagsChanged, key: 0x38, flags: 0x040001}, tapNoClass, 0},
		{"right control down", tapEvent{typ: cgFlagsChanged, key: 0x3E, flags: 0x042000}, tapNoClass, Key},
		{"fn down", tapEvent{typ: cgFlagsChanged, key: 0x3F, flags: 0x800000}, tapNoClass, Key},
		{"fn up", tapEvent{typ: cgFlagsChanged, key: 0x3F}, tapNoClass, 0},
		{"caps lock off", tapEvent{typ: cgFlagsChanged, key: 0x39}, tapNoClass, Key},
		{"unknown modifier", tapEvent{typ: cgFlagsChanged, key: 0x7F}, tapNoClass, Key},
		{"volume key", tapEvent{typ: cgSystemDefined, subtype: sysAuxKey}, tapNoClass, Key},
		{"aux mouse button", tapEvent{typ: cgSystemDefined, subtype: 7}, tapNoClass, 0},
		{"left click", tapEvent{typ: cgLeftMouseDown}, tapClicks, Click},
		{"right click", tapEvent{typ: cgRightMouseDown}, tapClicks, Click},
		{"other click", tapEvent{typ: cgOtherMouseDown}, tapClicks, Click},
		{"move", tapEvent{typ: cgMouseMoved}, tapMoves, Pointer},
		{"drag", tapEvent{typ: cgLeftMouseDragged}, tapMoves, Pointer},
		{"gesture", tapEvent{typ: cgGesture}, tapNoClass, Pointer},
		{"pen", tapEvent{typ: cgTabletPointer}, tapNoClass, Pointer},
		{"scroll", tapEvent{typ: cgScrollWheel}, tapWheel, Wheel},
		{"button up", tapEvent{typ: 2}, tapNoClass, 0},
	} {
		if class, kind := tt.ev.classify(); class != tt.class || kind != tt.kind {
			t.Errorf("%s: classify() = %v, %v; want %v, %v", tt.name, class, kind, tt.class, tt.kind)
		}
	}
}

func TestTapIgnoresOnlyItsOwnTaggedEvents(t *testing.T) {
	key := tapEvent{typ: cgKeyDown, key: 8}
	for _, tt := range []struct {
		name string
		pid  int64
		tag  int64
		want int
	}{
		{"own process and tag", testPID, macinput.EventTag, 0},
		{"hardware", 0, 0, 1},
		{"own process, no tag", testPID, 0, 1},
		{"tag from another process", testPID + 1, macinput.EventTag, 1},
		{"another program's input", testPID + 1, 0, 1},
	} {
		sink := newHookSink(time.Now)
		w := newTapBackend(newFakeTap()).watch(sink)
		w.pid = testPID
		key.pid, key.tag = tt.pid, tt.tag
		w.event(key)
		if got := len(sink.events); got != tt.want {
			t.Errorf("%s: %d events, want %d", tt.name, got, tt.want)
		}
		if w.seen[tapKeys] != 1 {
			t.Errorf("%s: seen %d", tt.name, w.seen[tapKeys])
		}
	}
}

func TestTapRunForwardsInput(t *testing.T) {
	f := newFakeTap()
	r := startTap(t, f)
	r.waitReady()
	f.calls <- func(w *tapWatch) {
		w.event(own(tapEvent{typ: cgMouseMoved}))
		w.event(own(tapEvent{typ: cgKeyDown, key: macEscape}))
		w.event(tapEvent{typ: cgLeftMouseDown})
		w.event(tapEvent{typ: cgMouseMoved})
		w.event(tapEvent{typ: cgMouseMoved}) // coalesced
		w.event(tapEvent{typ: cgScrollWheel})
		w.event(tapEvent{typ: cgKeyDown, key: macEscape})
	}
	for _, k := range []Kind{Click, Pointer, Wheel, Escape} {
		r.waitEvent(k)
	}
	r.cancel()
	if err := r.waitEnd(); !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %v", err)
	}
	<-f.ended
	if len(r.events) != 0 {
		t.Errorf("extra event %+v", <-r.events)
	}
	if !errors.Is(tapReady(), errTapNotWatching) {
		t.Errorf("tapReady() = %v", tapReady())
	}
}

func TestTapEscapeSurvivesAFullQueue(t *testing.T) {
	sink := newHookSink(time.Now)
	w := newTapBackend(newFakeTap()).watch(sink)
	for range hookQueue + 5 {
		w.event(tapEvent{typ: cgKeyDown, key: 8})
	}
	w.event(tapEvent{typ: cgKeyDown, key: macEscape})
	if ev := <-sink.escape; ev.Kind != Escape {
		t.Fatalf("got %+v", ev)
	}
}

func TestTapRefusesToStart(t *testing.T) {
	boom := errors.New("boom")
	for _, tt := range []struct {
		name string
		edit func(*fakeTap)
		want error
	}{
		{"no permission", func(f *fakeTap) { f.denied = true }, ErrInputMonitoring},
		{"no thread", func(f *fakeTap) { f.spawnErr = boom }, boom},
		{"no tap", func(f *fakeTap) { f.openErr = boom }, boom},
		{"keys withheld", func(f *fakeTap) { f.granted = tapMask &^ (1 << cgKeyDown) }, ErrInputMonitoring},
		{"tap not listed", func(f *fakeTap) { f.granted = 0 }, ErrInputMonitoring},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeTap()
			tt.edit(f)
			r := startTap(t, f)
			if err := r.waitEnd(); !errors.Is(err, tt.want) {
				t.Fatalf("run = %v, want %v", err, tt.want)
			}
			if h := <-r.health; h.OK() || h.Alive || h.Fault == "" || len(r.health) != 0 {
				t.Errorf("health %+v", h)
			}
			if tapReady() == nil {
				t.Error("ready without a watch")
			}
		})
	}
}

func TestTapStateFaults(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(*macinput.State)
		text string
		ptr  bool
	}{
		{"locked", func(s *macinput.State) { s.Locked = true }, macinput.ErrLocked.Error(), false},
		{"another session", func(s *macinput.State) { s.OnConsole = false }, macinput.ErrNotOnConsole.Error(), false},
		{"secure input", func(s *macinput.State) { s.SecureInput = true }, tapSecureText, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeTap()
			tt.edit(&f.st)
			r := startTap(t, f)
			// Already the first report.
			if h := <-r.health; h.OK() || h.Keyboard || h.Pointer != tt.ptr || !strings.Contains(h.Fault, tt.text) {
				t.Fatalf("health %+v", h)
			}
			if err := tapReady(); err == nil || !strings.Contains(err.Error(), tt.text) {
				t.Errorf("tapReady() = %v", err)
			}
			f.set(func() { f.st = macinput.State{OnConsole: true} })
			r.waitReady()
			f.set(func() { tt.edit(&f.st) })
			r.waitHealth("the fault again", func(h Health) bool { return strings.Contains(h.Fault, tt.text) })
			if tapReady() == nil {
				t.Error("ready with the fault back")
			}
		})
	}
}

func TestTapDisabledIsReportedEvenWhenItComesBack(t *testing.T) {
	f := newFakeTap()
	r := startTap(t, f)
	r.waitReady()
	during := make(chan error, 1)
	f.calls <- func(w *tapWatch) {
		w.disabled(true)
		during <- w.healthy()
	}
	if err := <-during; err == nil {
		t.Error("healthy right after the tap was turned off")
	}
	r.waitHealth("tap turned off", func(h Health) bool { return h.Fault == tapDisabledText })
	r.waitReady()

	f.calls <- func(w *tapWatch) { w.disabled(false) }
	if err := r.waitEnd(); !errors.Is(err, errTapDead) {
		t.Fatalf("run = %v", err)
	}
	r.waitHealth("dead", func(h Health) bool { return !h.Alive && h.Fault != "" })
}

// Input asks at any moment, so a check that has seen the gap but not yet given its verdict must
// not read as healthy.
func TestTapGapIsNeverHealthyDuringTheCheck(t *testing.T) {
	c := newTapClock(t)
	c.disabled(true)
	asked := false
	c.f.onCounters = func() {
		asked = true
		if c.healthy() == nil {
			t.Error("healthy while the check was still judging the gap")
		}
	}
	c.step()
	if !asked {
		t.Fatal("the check read no counters")
	}
	if err := c.healthy(); err == nil || err.Error() != tapDisabledText {
		t.Errorf("after the check: healthy() = %v", err)
	}
	// A second gap during a check is left for the next one.
	c.f.onCounters = func() { c.disabled(true) }
	c.step()
	c.f.onCounters = nil
	if c.healthy() == nil {
		t.Error("healthy with a gap no check has judged")
	}
	c.step()
	if c.healthy() == nil {
		t.Error("the second gap was never reported")
	}
	c.step()
	if err := c.healthy(); err != nil {
		t.Errorf("recovered: healthy() = %v", err)
	}
}

func TestTapThreadDyingEndsTheRun(t *testing.T) {
	f := newFakeTap()
	r := startTap(t, f)
	r.waitReady()
	f.calls <- func(w *tapWatch) { w.end(errTapDead) } // closed follows, as after an exception
	if err := r.waitEnd(); !errors.Is(err, errTapDead) {
		t.Fatalf("run = %v", err)
	}
}

// tapClock is a watch driven by hand: no goroutines, the test decides when it is checked.
type tapClock struct {
	*tapWatch
	f   *fakeTap
	now time.Time
}

func newTapClock(t *testing.T) *tapClock {
	c := &tapClock{f: newFakeTap(), now: time.Unix(1000, 0)}
	c.tapWatch = newTapBackend(c.f).watch(newHookSink(func() time.Time { return c.now }))
	c.allowedAt = c.now
	if !c.opened(tapMask, nil) {
		t.Fatal("not opened")
	}
	c.check()
	return c
}

// step lets one poll pass: the thread turns, then the watch is checked.
func (c *tapClock) step() {
	c.now = c.now.Add(tapPoll)
	c.turn()
	c.check()
}

func TestTapReportsSwallowedInput(t *testing.T) {
	c := newTapClock(t)
	for class, kind := range tapClassKind {
		for range 4 {
			c.step()
		}
		if err := c.healthy(); err != nil {
			t.Fatalf("%v: healthy() = %v", kind, err)
		}
		c.f.hw[class]++
		steps := 0
		for c.healthy() == nil {
			if steps++; steps > 4 {
				t.Fatalf("%v: swallowed input was never noticed", kind)
			}
			c.step()
		}
		if err := c.healthy(); err.Error() != tapMissedText {
			t.Errorf("%v: healthy() = %v", kind, err)
		}
		if ev := <-c.sink.events; ev.Kind != kind {
			t.Errorf("event %v, want %v", ev.Kind, kind)
		}
		if h := <-c.sink.alerts; h.Fault != tapMissedText {
			t.Errorf("alert %+v", h)
		}
	}
}

func TestTapAcceptsInputThatArrives(t *testing.T) {
	c := newTapClock(t)
	for i := range 40 {
		c.f.hw[tapMoves] += 7
		if i%2 == 0 {
			c.step() // the event reaches the tap one check after it was counted
			c.event(tapEvent{typ: cgMouseMoved})
		} else {
			c.event(own(tapEvent{typ: cgMouseMoved}))
			c.step()
		}
		if err := c.healthy(); err != nil {
			t.Fatalf("step %d: healthy() = %v", i, err)
		}
	}
	// What happened while the screen was locked isn't held against the tap.
	c.f.st.Locked = true
	c.step()
	c.f.hw[tapKeys] += 20
	c.step()
	c.f.st.Locked = false
	for i := range 6 {
		c.step()
		if err := c.healthy(); err != nil {
			t.Fatalf("after unlocking, step %d: %v", i, err)
		}
	}
}

func TestTapGoesStale(t *testing.T) {
	c := newTapClock(t)
	c.now = c.now.Add(tapFresh + time.Millisecond)
	if err := c.healthy(); !errors.Is(err, errTapStale) {
		t.Fatalf("unchecked: healthy() = %v", err)
	}
	for len(c.sink.pulse) > 0 {
		<-c.sink.pulse
	}
	c.check() // checked again, but the tap thread hasn't turned
	if err := c.healthy(); err == nil {
		t.Fatal("healthy with a stuck tap thread")
	}
	if len(c.sink.pulse) != 0 {
		t.Error("a stuck tap thread still counts as alive")
	}
	if h := <-c.sink.alerts; h.Alive {
		t.Errorf("alert %+v", h)
	}
	c.step()
	if err := c.healthy(); err != nil {
		t.Errorf("recovered: healthy() = %v", err)
	}
}

func TestTapStuckThreadEndsTheRun(t *testing.T) {
	f := newFakeTap()
	r := startTap(t, f)
	r.waitReady()
	f.set(func() { f.frozen = true })
	if err := r.waitEnd(); err == nil || !strings.Contains(err.Error(), "stopped responding") {
		t.Fatalf("run = %v", err)
	}
}

func TestTapNoticesARevokedPermission(t *testing.T) {
	c := newTapClock(t)
	c.f.denied = true
	for range int(tapPermission/tapPoll) + 1 {
		c.step()
	}
	if err := c.healthy(); !errors.Is(err, ErrInputMonitoring) {
		t.Fatalf("healthy() = %v", err)
	}
	if c.turn() {
		t.Error("the tap thread goes on without the permission")
	}
}
