//go:build linux

package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// --- Tray runner and controller fakes ---------------------------------------

type trayRunnerSpy struct {
	runErr          error
	exitImmediately bool
	// direct leaves the changes channel to the test instead of consuming it. Because
	// publishing is synchronous on the GTK thread, a test that observes event processing
	// can then prove exactly what was published with blocking and non-blocking reads; a
	// consuming runner could hide duplicates behind the capacity-one replacement.
	direct bool

	started chan struct{}
	exited  chan struct{}
	updates chan tray.Snapshot

	mu        sync.Mutex
	initial   tray.Snapshot
	act       func(tray.Action)
	ctx       context.Context
	changes   <-chan tray.Snapshot
	cancelled bool
}

func newTrayRunnerSpy() *trayRunnerSpy {
	return &trayRunnerSpy{
		started: make(chan struct{}),
		exited:  make(chan struct{}),
		updates: make(chan tray.Snapshot, 32),
	}
}

func (s *trayRunnerSpy) run(ctx context.Context, initial tray.Snapshot, changes <-chan tray.Snapshot, act func(tray.Action)) error {
	s.mu.Lock()
	s.initial = initial
	s.act = act
	s.ctx = ctx
	s.changes = changes
	s.mu.Unlock()
	close(s.started)

	defer func() {
		s.mu.Lock()
		s.cancelled = ctx.Err() != nil
		s.mu.Unlock()
		close(s.exited)
	}()

	if s.exitImmediately {
		return s.runErr
	}
	if s.direct {
		<-ctx.Done()
		return s.runErr
	}
	for {
		select {
		case <-ctx.Done():
			return s.runErr
		case next, ok := <-changes:
			if !ok {
				return s.runErr
			}
			select {
			case s.updates <- next:
			case <-ctx.Done():
				return s.runErr
			}
		}
	}
}

func (s *trayRunnerSpy) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-s.started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the tray runner to start")
	}
}

func (s *trayRunnerSpy) initialSnapshot() tray.Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initial
}

func (s *trayRunnerSpy) invoke(t *testing.T, action tray.Action) {
	t.Helper()
	s.mu.Lock()
	act := s.act
	s.mu.Unlock()
	if act == nil {
		t.Fatal("the tray runner has no action callback")
	}
	act(action)
}

func (s *trayRunnerSpy) actionCallback(t *testing.T) func(tray.Action) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.act == nil {
		t.Fatal("the tray runner has no action callback")
	}
	return s.act
}

func (s *trayRunnerSpy) sawCancel() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelled
}

func (s *trayRunnerSpy) contextCanceled() bool {
	s.mu.Lock()
	ctx := s.ctx
	s.mu.Unlock()
	return ctx != nil && ctx.Err() != nil
}

func (s *trayRunnerSpy) isExited() bool {
	select {
	case <-s.exited:
		return true
	default:
		return false
	}
}

func nextTrayUpdate(t *testing.T, s *trayRunnerSpy) tray.Snapshot {
	t.Helper()
	select {
	case next := <-s.updates:
		return next
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a tray snapshot update")
		return tray.Snapshot{}
	}
}

func (s *trayRunnerSpy) directChanges(t *testing.T) <-chan tray.Snapshot {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changes == nil {
		t.Fatal("the tray runner never received its changes channel")
	}
	return s.changes
}

// nextDirectTrayUpdate receives one publication from a direct runner's changes channel.
func nextDirectTrayUpdate(t *testing.T, s *trayRunnerSpy) tray.Snapshot {
	t.Helper()
	select {
	case next := <-s.directChanges(t):
		return next
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a tray snapshot publication")
		return tray.Snapshot{}
	}
}

// noTrayUpdateQueued proves nothing was published up to a barrier the test has already
// observed. Publishing is synchronous on the GTK thread, so anything published before
// that barrier sits in the capacity-one channel: nothing consumes it in a direct runner.
func noTrayUpdateQueued(t *testing.T, s *trayRunnerSpy) {
	t.Helper()
	select {
	case next := <-s.directChanges(t):
		t.Fatalf("unexpected tray publication %+v", next)
	default:
	}
}

// trayTestCtl keeps the current state and settings mutable after activation. The action
// dispatcher must read those at execution time, not trust the menu snapshot that generated
// the callback.
type trayTestCtl struct {
	*testController

	mu          sync.Mutex
	state       core.State
	settings    core.Settings
	calls       []string
	updates     []core.Settings
	updateErr   error
	yoloGuard   bool   // refuse turning Yolo on outside idle, as the real controller does
	onUpdate    func() // runs inside UpdateSettings, on the GTK thread
	statusReads int
}

// yoloRefusal has the method the backend marks its Yolo refusal with.
type yoloRefusal struct{ requiresIdle bool }

func (e yoloRefusal) Error() string          { return "orchestrator: turn is running" }
func (e yoloRefusal) YoloRequiresIdle() bool { return e.requiresIdle }

func newTrayTestCtl(st core.Status) *trayTestCtl {
	if st.Settings == (core.Settings{}) {
		st.Settings = core.DefaultSettings()
	}
	return &trayTestCtl{
		testController: newTestController(st),
		state:          st.State,
		settings:       st.Settings,
	}
}

func (c *trayTestCtl) record(call string) {
	c.mu.Lock()
	c.calls = append(c.calls, call)
	c.mu.Unlock()
}

func (c *trayTestCtl) Listen()          { c.record("listen") }
func (c *trayTestCtl) StopListening()   { c.record("stop-listening") }
func (c *trayTestCtl) Cancel()          { c.record("cancel") }
func (c *trayTestCtl) Pause()           { c.record("pause") }
func (c *trayTestCtl) Resume()          { c.record("resume") }
func (c *trayTestCtl) NewConversation() { c.record("new-conversation") }

func (c *trayTestCtl) Status() core.Status {
	c.mu.Lock()
	c.statusReads++
	c.mu.Unlock()
	st := c.testController.Status()
	c.mu.Lock()
	st.State = c.state
	st.Settings = c.settings
	c.mu.Unlock()
	return st
}

func (c *trayTestCtl) statusReadCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statusReads
}

// storeSettings changes the controller's memory image without publishing, so a test can
// control the exact local-save and EvSettings echo ordering.
func (c *trayTestCtl) storeSettings(s core.Settings) {
	c.mu.Lock()
	c.settings = s
	c.mu.Unlock()
}

func (c *trayTestCtl) Settings() core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

func (c *trayTestCtl) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	c.calls = append(c.calls, "update-settings")
	c.updates = append(c.updates, s)
	err := c.updateErr
	turningOn := s.Approvals == core.ApproveYolo && c.settings.Approvals != core.ApproveYolo
	if err == nil && c.yoloGuard && turningOn && c.state != core.StateIdle {
		err = fmt.Errorf("update settings: %w", yoloRefusal{true})
	}
	if err == nil {
		c.settings = s
	}
	hook := c.onUpdate
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return err
	}
	c.Publish(core.Event{Kind: core.EvSettings})
	return nil
}

func (c *trayTestCtl) setState(state core.State) {
	c.mu.Lock()
	c.state = state
	c.mu.Unlock()
}

func (c *trayTestCtl) setUpdateErr(err error) {
	c.mu.Lock()
	c.updateErr = err
	c.mu.Unlock()
}

func (c *trayTestCtl) callLog() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *trayTestCtl) countCall(call string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, got := range c.calls {
		if got == call {
			n++
		}
	}
	return n
}

func (c *trayTestCtl) updateLog() []core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]core.Settings(nil), c.updates...)
}

// --- App harness --------------------------------------------------------------

type trayAppRun struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	err error
}

func startTrayAppRun(t *testing.T, app *App, ctl core.Controller) *trayAppRun {
	ctx, cancel := context.WithCancel(t.Context())
	run := &trayAppRun{cancel: cancel, done: make(chan struct{})}
	go func() {
		run.finish(app.Run(ctx, ctl))
	}()
	return run
}

func (r *trayAppRun) finish(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
	close(r.done)
}

func (r *trayAppRun) wait(timeout time.Duration) (error, bool) {
	select {
	case <-r.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.err, true
	case <-time.After(timeout):
		return nil, false
	}
}

func (r *trayAppRun) stop() error {
	r.cancel()
	err, ok := r.wait(5 * time.Second)
	if !ok {
		return errors.New("timed out waiting for App.Run to exit")
	}
	return err
}

type trayRig struct {
	*windowRig
	ctl    *trayTestCtl
	runner *trayRunnerSpy
	run    *trayAppRun
}

// wrapTrayActivation gives the manual loop the same activation boundary as runGTKLoop:
// the tray starts only after activation has fully succeeded. Tray actions already execute
// on the loop, so the Quit callback is the loop's own quit, mirroring gtkApp.Quit.
func wrapTrayActivation(r *windowRig, run trayRunFunc) {
	base := r.app.runLoop
	r.app.runLoop = func(ctx context.Context, onActivate func(makeHUD hudFactory) error, onShutdown func()) error {
		return base(ctx, func(makeHUD hudFactory) error {
			if err := onActivate(makeHUD); err != nil {
				return err
			}
			r.app.startTray(r.loop.quit, run)
			return nil
		}, onShutdown)
	}
}

func startTrayRig(t *testing.T, st core.Status, runner *trayRunnerSpy, configure ...func(*trayTestCtl)) (*trayRig, func() error) {
	t.Helper()
	if runner == nil {
		runner = newTrayRunnerSpy()
	}
	wr := newWindowRig(t, st)
	ctl := newTrayTestCtl(st)
	for _, fn := range configure {
		fn(ctl)
	}
	wrapTrayActivation(wr, runner.run)

	run := startTrayAppRun(t, wr.app, ctl)
	r := &trayRig{windowRig: wr, ctl: ctl, runner: runner, run: run}
	stop := func() error { return run.stop() }
	t.Cleanup(func() { _ = stop() })

	wr.loop.waitActivated(t)
	wr.loop.flush(t)
	runner.waitStarted(t)
	return r, stop
}

func waitHUDState(t *testing.T, r *trayRig, state core.State) {
	t.Helper()
	waitCondition(t, 3*time.Second, func() bool {
		h := r.loop.currentHUD()
		if h == nil {
			return false
		}
		v, _, _, _, _ := h.snapshot()
		return v.State == state
	})
}

// syncTrayEvents publishes an EvHealth sentinel after the events under test and waits until
// the HUD shows it. Events travel one ordered pipeline (bus, pump, dispatcher drain), so
// once the sentinel is visible every earlier event has been fully processed on the GTK
// thread, including any tray publication decision. EvHealth itself never publishes.
func syncTrayEvents(t *testing.T, r *trayRig, tag string) {
	t.Helper()
	r.ctl.Publish(core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: tag}})
	waitCondition(t, 3*time.Second, func() bool {
		h := r.loop.currentHUD()
		if h == nil {
			return false
		}
		v, _, _, _, _ := h.snapshot()
		return v.Health.Hex == tag
	})
	r.loop.flush(t)
}

// --- Tests --------------------------------------------------------------------

func TestTraySeedsSnapshotAndStopCancelsAndJoins(t *testing.T) {
	st := idleStatus()
	st.State = core.StateListening
	st.Settings.Approvals = core.ApproveYolo
	runner := newTrayRunnerSpy()
	r, stop := startTrayRig(t, st, runner)

	want := tray.Snapshot{State: core.StateListening, Yolo: true}
	if got := runner.initialSnapshot(); got != want {
		t.Fatalf("initial tray snapshot = %+v, want %+v", got, want)
	}
	if runner.isExited() {
		t.Fatal("the tray runner exited before shutdown")
	}

	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if !runner.isExited() {
		t.Fatal("App.Run returned before joining the tray runner")
	}
	if !runner.sawCancel() {
		t.Fatal("the tray runner exited without its cancellation")
	}
	if got := r.ctl.unsubscribed.Load(); got != 1 {
		t.Fatalf("controller unsubscriptions = %d, want the app's one event subscription only", got)
	}
	if n := len(r.ctl.callLog()); n != 0 {
		t.Fatalf("startup and shutdown controller calls = %v, want none", r.ctl.callLog())
	}
}

func TestTraySeedIsRawStatusAndEarlyActivationEventFollows(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil, func(ctl *trayTestCtl) {
		ctl.onAfterSub = func(c *testController) {
			c.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateThinking})
		}
	})

	if got := r.runner.initialSnapshot(); got != (tray.Snapshot{State: core.StateIdle}) {
		t.Fatalf("raw activation snapshot = %+v, want idle", got)
	}
	if got := nextTrayUpdate(t, r.runner); got != (tray.Snapshot{State: core.StateThinking}) {
		t.Fatalf("early activation event snapshot = %+v, want thinking", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayQuitActionExitsRunCleanly(t *testing.T) {
	r, _ := startTrayRig(t, idleStatus(), nil)

	r.runner.invoke(t, tray.Quit)
	err, ok := r.run.wait(3 * time.Second)
	if !ok {
		t.Fatal("Quit did not make App.Run return")
	}
	if err != nil {
		t.Fatalf("Run error after Quit: %v", err)
	}
	if got := r.ctl.countCall("cancel"); got != 0 {
		t.Fatalf("Quit used Cancel %d times, want 0", got)
	}
}

func TestTrayCoalescesPendingStateChangesToLatest(t *testing.T) {
	runner := newTrayRunnerSpy()
	runner.direct = true
	r, stop := startTrayRig(t, idleStatus(), runner)

	// Nothing consumes the changes channel, so the second publication replaces the first
	// in place: exactly one pending snapshot survives and it is the latest state.
	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateThinking})
	waitHUDState(t, r, core.StateThinking)
	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateActing})
	waitHUDState(t, r, core.StateActing)

	got := nextDirectTrayUpdate(t, runner)
	if got.State != core.StateActing || got.Yolo {
		t.Fatalf("pending snapshot after two state changes = %+v, want only the latest acting state", got)
	}
	noTrayUpdateQueued(t, runner)

	// Per-frame events are observed one at a time so the capacity-one replacement cannot
	// hide a publication: each must leave the channel empty, and neither may read Status.
	reads := r.ctl.statusReadCount()
	r.ctl.Publish(core.Event{Kind: core.EvLevel, Conversation: "c1", Turn: 1, Level: 0.8})
	syncTrayEvents(t, r, "level")
	noTrayUpdateQueued(t, runner)
	r.ctl.Publish(core.Event{Kind: core.EvPartial, Conversation: "c1", Turn: 1, Text: "open"})
	syncTrayEvents(t, r, "partial")
	noTrayUpdateQueued(t, runner)
	if got := r.ctl.statusReadCount(); got != reads {
		t.Fatalf("Status reads across unrelated events = %d, want unchanged %d", got, reads)
	}

	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StatePaused})
	waitHUDState(t, r, core.StatePaused)
	if got = nextDirectTrayUpdate(t, runner); got.State != core.StatePaused || got.Yolo {
		t.Fatalf("snapshot after per-frame events = %+v, want paused", got)
	}
	noTrayUpdateQueued(t, runner)
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayFollowsOnlyEffectiveYoloChanges(t *testing.T) {
	runner := newTrayRunnerSpy()
	runner.direct = true
	r, stop := startTrayRig(t, idleStatus(), runner)

	on := r.ctl.Settings()
	on.Approvals = core.ApproveYolo
	if err := r.ctl.UpdateSettings(on); err != nil {
		t.Fatalf("enable Yolo: %v", err)
	}
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateIdle, Yolo: true}) {
		t.Fatalf("Yolo-on snapshot = %+v, want idle+yolo", got)
	}

	// A duplicate signal and an unrelated successful save must not republish. The off save
	// is delayed until both are observed processed, so the capacity-one replacement cannot
	// hide a redundant publication: anything emitted would still sit in the channel here.
	r.ctl.Publish(core.Event{Kind: core.EvSettings})
	unrelated := on
	unrelated.Model = "claude-sonnet-4-7"
	unrelated.Effort = "high"
	unrelated.Language = "en-US"
	if err := r.ctl.UpdateSettings(unrelated); err != nil {
		t.Fatalf("unrelated save: %v", err)
	}
	syncTrayEvents(t, r, "unrelated-observed")
	noTrayUpdateQueued(t, runner)

	off := unrelated
	off.Approvals = core.ApproveConsequential
	if err := r.ctl.UpdateSettings(off); err != nil {
		t.Fatalf("disable Yolo: %v", err)
	}
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateIdle}) {
		t.Fatalf("Yolo-off snapshot = %+v, want idle with Yolo off", got)
	}
	noTrayUpdateQueued(t, runner)
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayLocalSettingsApplyAndEchoPublishOnce(t *testing.T) {
	runner := newTrayRunnerSpy()
	runner.direct = true
	r, stop := startTrayRig(t, idleStatus(), runner)
	r.showWindow(t)
	w := r.wins.only(t)

	on := r.ctl.Settings()
	on.Approvals = core.ApproveYolo
	r.ctl.storeSettings(on)
	// applied is the window's successful-save hook and runs synchronously here, so the
	// local apply's publication is already in the changes channel before any echo exists.
	r.onMain(t, func() { w.hooks.applied(on) })
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateIdle, Yolo: true}) {
		t.Fatalf("snapshot from the local apply = %+v, want idle+yolo before the echo", got)
	}

	// The echo re-applies the same settings, an effective no-change. Once the recorder
	// window has the event, applySettings has run for it; nothing may be queued.
	r.ctl.Publish(core.Event{Kind: core.EvSettings})
	prefix := string(core.EvSettings) + ":"
	waitCondition(t, 3*time.Second, func() bool {
		for _, text := range w.eventTexts() {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
		return false
	})
	noTrayUpdateQueued(t, runner)

	// The echo pipeline is still live afterwards: a real later change publishes exactly once.
	off := on
	off.Approvals = core.ApproveConsequential
	if err := r.ctl.UpdateSettings(off); err != nil {
		t.Fatalf("disable Yolo: %v", err)
	}
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateIdle}) {
		t.Fatalf("snapshot after the echo and a real change = %+v, want idle with Yolo off", got)
	}
	noTrayUpdateQueued(t, runner)
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayTalkActionStartsAndStopsListening(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state core.State
		want  string
	}{
		{name: "idle", state: core.StateIdle, want: "listen"},
		{name: "done", state: core.StateDone, want: "listen"},
		{name: "error", state: core.StateError, want: "listen"},
		{name: "listening", state: core.StateListening, want: "stop-listening"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, stop := startTrayRig(t, idleStatus(), nil)
			r.ctl.setState(tc.state)

			r.runner.invoke(t, tray.Talk)
			r.loop.flush(t)
			if got := r.ctl.callLog(); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("controller calls = %v, want [%s]", got, tc.want)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestTrayTypeOpenAndNewConversationActions(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil)
	h := r.loop.currentHUD()

	r.runner.invoke(t, tray.TypeRequest)
	waitCondition(t, 3*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.EntryOpen
	})

	r.runner.invoke(t, tray.Open)
	waitCondition(t, 3*time.Second, func() bool { return r.wins.builds() == 1 })
	w := r.wins.only(t)
	waitCondition(t, 3*time.Second, func() bool { return w.callsOf("present") == 1 })

	r.runner.invoke(t, tray.NewConversation)
	r.loop.flush(t)
	if got := r.ctl.countCall("new-conversation"); got != 1 {
		t.Fatalf("NewConversation calls = %d, want 1", got)
	}
	if got := r.ctl.countCall("cancel"); got != 0 {
		t.Fatalf("NewConversation used host Cancel %d times, want 0", got)
	}
	if n := r.wins.offLoopCalls(); n != 0 {
		t.Fatalf("%d window calls ran off the main loop", n)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayPauseResumeUsesPauseOrResumeNeverCancel(t *testing.T) {
	for _, tc := range []struct {
		state core.State
		want  string
	}{
		{state: core.StateThinking, want: "pause"},
		{state: core.StateActing, want: "pause"},
		{state: core.StatePaused, want: "resume"},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			r, stop := startTrayRig(t, idleStatus(), nil)
			r.ctl.setState(tc.state)

			r.runner.invoke(t, tray.PauseResume)
			r.loop.flush(t)
			if got := r.ctl.callLog(); !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("controller calls = %v, want [%s]", got, tc.want)
			}
			if got := r.ctl.countCall("cancel"); got != 0 {
				t.Fatalf("PauseResume used Cancel %d times, want 0", got)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestTrayDisabledAndInvalidActionsAreInert(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  core.State
		action tray.Action
	}{
		{name: "talk while thinking", state: core.StateThinking, action: tray.Talk},
		{name: "talk while acting", state: core.StateActing, action: tray.Talk},
		{name: "talk while paused", state: core.StatePaused, action: tray.Talk},
		{name: "type while listening", state: core.StateListening, action: tray.TypeRequest},
		{name: "type while busy", state: core.StateThinking, action: tray.TypeRequest},
		{name: "pause at idle", state: core.StateIdle, action: tray.PauseResume},
		{name: "pause while waiting", state: core.StateWaiting, action: tray.PauseResume},
		{name: "invalid", state: core.StateIdle, action: tray.Action(99)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, stop := startTrayRig(t, idleStatus(), nil)
			r.ctl.setState(tc.state)
			h := r.loop.currentHUD()
			_, refreshes, _, _, _ := h.snapshot()

			r.runner.invoke(t, tc.action)
			r.loop.flush(t)
			r.loop.flush(t)
			if got := r.ctl.callLog(); len(got) != 0 {
				t.Fatalf("controller calls = %v, want none", got)
			}
			_, after, _, _, _ := h.snapshot()
			if after != refreshes {
				t.Fatalf("HUD refreshes = %d, want unchanged %d", after, refreshes)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestTrayStaleActionRechecksLatestControllerState(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil)

	// Hold the fake GTK loop while Talk is enabled and enqueue its callback. Only after
	// that enqueue does the controller become busy; when the loop resumes, execution must
	// recheck this latest state instead of the state that generated the menu callback.
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	r.loop.schedule(func() {
		close(entered)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	})
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the main-loop blocker")
	}

	r.runner.invoke(t, tray.Talk)
	if n := pendingLen(r.app.dispatch); n != 1 {
		t.Fatalf("dispatcher entries after enqueue = %d, want the one Talk callback", n)
	}
	r.ctl.setState(core.StateThinking)
	unblock()
	r.loop.flush(t)
	if got := r.ctl.callLog(); len(got) != 0 {
		t.Fatalf("stale Talk changed the controller: %v, want no calls", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayToggleYoloPreservesFieldsAndTurnsOffConsequential(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil)

	// These fields change after the tray seed. The toggle must reread the controller's
	// current settings and preserve them rather than writing back the activation image.
	base := core.DefaultSettings()
	base.Approvals = core.ApproveEverything
	base.Model = "provider/model"
	base.Effort = "high"
	base.NeedTakeover = false
	base.ContinueWithin = 9 * time.Minute
	base.Language = "pt-BR"
	base.ShowOverlay = false
	base.HUDEdge = "bottom"
	base.SpeakReplies = true
	r.ctl.storeSettings(base)
	r.ctl.Publish(core.Event{Kind: core.EvSettings})

	r.runner.invoke(t, tray.ToggleYolo)
	r.loop.flush(t)
	updates := r.ctl.updateLog()
	if len(updates) != 1 {
		t.Fatalf("UpdateSettings calls = %d, want 1", len(updates))
	}
	wantOn := base
	wantOn.Approvals = core.ApproveYolo
	if updates[0] != wantOn {
		t.Fatalf("Yolo-on settings = %+v, want %+v", updates[0], wantOn)
	}
	if got := nextTrayUpdate(t, r.runner); !got.Yolo {
		t.Fatalf("snapshot after successful enable = %+v, want Yolo checked", got)
	}

	r.runner.invoke(t, tray.ToggleYolo)
	r.loop.flush(t)
	updates = r.ctl.updateLog()
	if len(updates) != 2 {
		t.Fatalf("UpdateSettings calls after second toggle = %d, want 2", len(updates))
	}
	wantOff := wantOn
	wantOff.Approvals = core.ApproveConsequential
	if updates[1] != wantOff {
		t.Fatalf("Yolo-off settings = %+v, want consequential with all fields preserved: %+v", updates[1], wantOff)
	}
	if got := nextTrayUpdate(t, r.runner); got.Yolo {
		t.Fatalf("snapshot after successful disable = %+v, want Yolo unchecked", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayToggleYoloRefusalDoesNotCheckOrPublish(t *testing.T) {
	keepLogState(t)
	var out lockedBuffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))

	runner := newTrayRunnerSpy()
	runner.direct = true
	r, stop := startTrayRig(t, idleStatus(), runner)
	refusal := errors.New("settings are locked")
	r.ctl.setUpdateErr(refusal)

	r.runner.invoke(t, tray.ToggleYolo)
	r.loop.flush(t)
	updates := r.ctl.updateLog()
	if len(updates) != 1 || updates[0].Approvals != core.ApproveYolo {
		t.Fatalf("refused update attempts = %+v, want one Yolo-on attempt", updates)
	}
	if got := r.ctl.Settings(); got.Approvals != core.ApproveConsequential {
		t.Fatalf("settings after refusal = %+v, want consequential preserved", got)
	}
	if logText := out.String(); !strings.Contains(logText, "yolo") || !strings.Contains(logText, "settings are locked") {
		t.Fatalf("refusal log = %q, want yolo and the refusal", logText)
	}
	// The flush drained the refused click synchronously; a false checked publication
	// would sit in the direct channel here.
	noTrayUpdateQueued(t, runner)

	// Because the refused click never became checked, the next click still asks to enable it.
	r.ctl.setUpdateErr(nil)
	r.runner.invoke(t, tray.ToggleYolo)
	r.loop.flush(t)
	updates = r.ctl.updateLog()
	if len(updates) != 2 || updates[1].Approvals != core.ApproveYolo {
		t.Fatalf("update attempts after refusal = %+v, want a second Yolo-on attempt", updates)
	}
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateIdle, Yolo: true}) {
		t.Fatalf("snapshot after later success = %+v, want idle with Yolo checked", got)
	}
	noTrayUpdateQueued(t, runner)

	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateThinking})
	waitHUDState(t, r, core.StateThinking)
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateThinking, Yolo: true}) {
		t.Fatalf("state snapshot after refusal and success = %+v, want thinking with Yolo checked", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func hudView(r *trayRig) hudmodel.View {
	v, _, _, _, _ := r.loop.currentHUD().snapshot()
	return v
}

// TestTrayYoloRefusedWhileActing: enabling Yolo during a turn puts the reason on the HUD and
// changes nothing else; the same click works once idle, and turning Yolo off always does.
func TestTrayYoloRefusedWhileActing(t *testing.T) {
	runner := newTrayRunnerSpy()
	runner.direct = true
	r, stop := startTrayRig(t, idleStatus(), runner, func(c *trayTestCtl) { c.yoloGuard = true })
	before := r.ctl.Settings()

	r.ctl.setState(core.StateActing)
	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateActing})
	waitHUDState(t, r, core.StateActing)
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateActing}) {
		t.Fatalf("snapshot while acting = %+v, want Yolo unchecked", got)
	}

	r.runner.invoke(t, tray.ToggleYolo)
	want := copybook.Text(copybook.YoloRequiresIdle)
	waitCondition(t, 3*time.Second, func() bool { return hudView(r).Notice == want })
	if v := hudView(r); !v.Visible || v.State != core.StateActing || v.Turn != 1 || v.Yolo {
		t.Fatalf("HUD after the refusal = %+v, want the acting turn visible without the Yolo marker", v)
	}
	if got := r.ctl.Settings(); got != before {
		t.Fatalf("settings after the refusal = %+v, want %+v", got, before)
	}
	if got := r.ctl.callLog(); !slices.Equal(got, []string{"update-settings"}) {
		t.Fatalf("controller calls = %v, want the one refused update", got)
	}
	noTrayUpdateQueued(t, runner)

	r.ctl.setState(core.StateIdle)
	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateIdle})
	waitHUDState(t, r, core.StateIdle)
	if got := nextDirectTrayUpdate(t, runner); got != (tray.Snapshot{State: core.StateIdle}) {
		t.Fatalf("snapshot back at idle = %+v, want Yolo unchecked", got)
	}
	r.runner.invoke(t, tray.ToggleYolo)
	if got := nextDirectTrayUpdate(t, runner); !got.Yolo {
		t.Fatalf("snapshot after the retry at idle = %+v, want Yolo checked", got)
	}
	waitCondition(t, 3*time.Second, func() bool { return hudView(r).Yolo })

	r.ctl.setState(core.StateActing)
	r.runner.invoke(t, tray.ToggleYolo)
	if got := nextDirectTrayUpdate(t, runner); got.Yolo {
		t.Fatalf("snapshot after turning off while acting = %+v, want Yolo unchecked", got)
	}
	if got := r.ctl.Settings().Approvals; got != core.ApproveConsequential {
		t.Fatalf("approvals after turning off while acting = %q, want consequential", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

// TestTrayOtherRefusalsShowNoNotice: errors that are not the Yolo refusal stay in the log.
func TestTrayOtherRefusalsShowNoNotice(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil)
	for i, err := range []error{errors.New("settings are locked"), yoloRefusal{false}} {
		r.ctl.setUpdateErr(err)
		r.runner.invoke(t, tray.ToggleYolo)
		r.loop.flush(t) // the click has run, so a notice would be queued ahead of the sentinel
		syncTrayEvents(t, r, fmt.Sprintf("after refusal %d", i))
		if got := hudView(r).Notice; got != "" {
			t.Errorf("notice after %v = %q, want none", err, got)
		}
	}
	if got := len(r.ctl.updateLog()); got != 2 {
		t.Errorf("update attempts = %d, want 2", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

// TestTrayRefusalDuringShutdownIsDropped: the dispatcher closing between the refused click
// and its notice drops the notice, and one after Run returned is harmless.
func TestTrayRefusalDuringShutdownIsDropped(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil)
	r.ctl.mu.Lock()
	r.ctl.updateErr = yoloRefusal{true}
	r.ctl.onUpdate = r.app.dispatch.Close
	r.ctl.mu.Unlock()
	h := r.loop.currentHUD()

	r.runner.invoke(t, tray.ToggleYolo)
	r.loop.flush(t)
	r.loop.flush(t)
	if got := len(r.ctl.updateLog()); got != 1 {
		t.Fatalf("update attempts = %d, want the one refused during shutdown", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
	r.app.trayNotice(copybook.Text(copybook.YoloRequiresIdle))
	if v, _, _, _, _ := h.snapshot(); v.Notice != "" {
		t.Fatalf("notice after shutdown = %q, want none", v.Notice)
	}
}

func TestTrayCallbacksFromEndedRunnerAreInert(t *testing.T) {
	runner := newTrayRunnerSpy()
	runner.exitImmediately = true
	r, stop := startTrayRig(t, idleStatus(), runner)
	waitCondition(t, 3*time.Second, runner.isExited)
	waitCondition(t, 3*time.Second, runner.contextCanceled)

	r.runner.invoke(t, tray.Talk)
	r.runner.invoke(t, tray.ToggleYolo)
	r.loop.flush(t)
	if got := r.ctl.callLog(); len(got) != 0 {
		t.Fatalf("callbacks from an ended runner changed the controller: %v, want none", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestTrayCallbacksAfterShutdownNeverChangeController(t *testing.T) {
	r, stop := startTrayRig(t, idleStatus(), nil)
	act := r.runner.actionCallback(t)
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}

	before := r.ctl.callLog()
	act(tray.Talk)
	act(tray.ToggleYolo)
	act(tray.PauseResume)
	if got := r.ctl.callLog(); !slices.Equal(got, before) {
		t.Fatalf("late tray callbacks changed the controller: before %v, after %v", before, got)
	}
}

func TestTrayRunnerFailureLogsMeaningfullyAndAbsentHostIsSilent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		runErr error
		want   bool
	}{
		{name: "absent host", runErr: nil, want: false},
		{name: "export failure", runErr: errors.New("menu export failed"), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keepLogState(t)
			var out lockedBuffer
			slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))

			runner := newTrayRunnerSpy()
			runner.exitImmediately = true
			runner.runErr = tc.runErr
			_, stop := startTrayRig(t, idleStatus(), runner)

			// Let the host observe the ended runner before shutdown. Stopping first would
			// cancel the context ahead of that observation and the failure log would be
			// correctly treated as shutdown noise, making this test race itself.
			if tc.want {
				waitCondition(t, 3*time.Second, func() bool {
					return strings.Contains(out.String(), "menu export failed")
				})
			} else {
				waitCondition(t, 3*time.Second, runner.contextCanceled)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}

			logText := out.String()
			if !tc.want && logText != "" {
				t.Fatalf("absent host or bus logged %q, want silence", logText)
			}
			if tc.want && (!strings.Contains(logText, "tray") || !strings.Contains(logText, "menu export failed")) {
				t.Fatalf("runner failure log = %q, want tray context and the failure", logText)
			}
		})
	}
}
