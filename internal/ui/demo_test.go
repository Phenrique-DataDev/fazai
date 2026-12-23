//go:build linux

package ui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/hud"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// --- Fake main loop, HUD and test controller for focused unit tests ----------

type testMainLoop struct {
	tasks       chan func()
	quitCh      chan struct{}
	quitOnce    sync.Once
	activatedCh chan struct{}

	startErr error
	onSync   func()

	// inLoop is true while the loop runs activation, a task or shutdown: test doubles that
	// must only be called on the main thread check it.
	inLoop atomic.Bool

	hudMu sync.Mutex
	hud   *spyHUD
}

func newTestMainLoop() *testMainLoop {
	return &testMainLoop{
		tasks:       make(chan func(), 256),
		quitCh:      make(chan struct{}),
		activatedCh: make(chan struct{}),
	}
}

func (l *testMainLoop) schedule(fn func()) {
	select {
	case l.tasks <- fn:
	case <-l.quitCh:
	}
}

func (l *testMainLoop) syncDisplay() {
	if l.onSync != nil {
		l.onSync()
	}
}

func (l *testMainLoop) quit() {
	l.quitOnce.Do(func() { close(l.quitCh) })
}

func (l *testMainLoop) run(
	ctx context.Context,
	capCoord *capture.Coordinator,
	onActivate func(makeHUD hudFactory) error,
	onShutdown func(),
) error {
	if l.startErr != nil {
		l.onLoop(onShutdown)
		return l.startErr
	}

	makeHUD := func(model *hudmodel.Model, edge core.HUDEdge) (hudSurface, error) {
		h, err := newSpyHUD(capCoord, model, edge)
		if err != nil {
			return nil, err
		}
		l.hudMu.Lock()
		l.hud = h
		l.hudMu.Unlock()
		return h, nil
	}

	var actErr error
	l.onLoop(func() { actErr = onActivate(makeHUD) })
	if actErr != nil {
		l.onLoop(onShutdown)
		return actErr
	}
	close(l.activatedCh)

	watchDone := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		select {
		case <-ctx.Done():
			l.quit()
		case <-watchDone:
		}
	}()

	for {
		select {
		case <-l.quitCh:
			l.onLoop(onShutdown)
			close(watchDone)
			watchWG.Wait()
			return nil
		case fn := <-l.tasks:
			if fn != nil {
				l.onLoop(fn)
			}
		}
	}
}

func (l *testMainLoop) onLoop(fn func()) {
	l.inLoop.Store(true)
	defer l.inLoop.Store(false)
	fn()
}

func (l *testMainLoop) flush(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	l.schedule(func() { close(done) })
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for fake main loop flush")
	}
}

func (l *testMainLoop) waitActivated(t *testing.T) {
	t.Helper()
	select {
	case <-l.activatedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for activation")
	}
}

func (l *testMainLoop) currentHUD() *spyHUD {
	l.hudMu.Lock()
	defer l.hudMu.Unlock()
	return l.hud
}

type spyHUD struct {
	mu           sync.Mutex
	model        *hudmodel.Model
	surface      *capture.Surface
	edge         core.HUDEdge
	edges        []string // every SetEdge call, in order
	reduced      []reducedCall
	refreshes    int
	lastView     hudmodel.View
	actualVis    bool
	closed       bool
	onSetVisible func(bool)
}

func newSpyHUD(capCoord *capture.Coordinator, model *hudmodel.Model, edge core.HUDEdge) (*spyHUD, error) {
	h := &spyHUD{model: model, edge: edge}
	surf, err := capCoord.RegisterSurface(func(v bool) {
		h.mu.Lock()
		h.actualVis = v
		cb := h.onSetVisible
		h.mu.Unlock()
		if cb != nil {
			cb(v)
		}
	})
	if err != nil {
		return nil, err
	}
	h.surface = surf
	return h, nil
}

func (h *spyHUD) Refresh() {
	v := h.model.View()
	h.mu.Lock()
	h.refreshes++
	h.lastView = v
	surf := h.surface
	h.mu.Unlock()
	if surf != nil {
		surf.SetVisible(v.Visible)
	}
}

func (h *spyHUD) Close() {
	h.mu.Lock()
	h.closed = true
	surf := h.surface
	h.surface = nil
	h.mu.Unlock()
	if surf != nil {
		surf.Unregister()
	}
}

// SetEdge records the edge exactly as given: the host normalizes an unset edge, and a spy
// that normalized too would hide a host that stopped doing it.
func (h *spyHUD) SetEdge(edge core.HUDEdge) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.edges = append(h.edges, string(edge))
	h.edge = edge
}

func (h *spyHUD) setEdgeCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.edges...)
}

// reducedCall is one SetReduced call and how many refreshes came before it.
type reducedCall struct {
	on     bool
	before int
}

// SetReduced records every call exactly as given, with the refreshes before it, so a host
// that pushed late or repeated a value shows up.
func (h *spyHUD) SetReduced(on bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reduced = append(h.reduced, reducedCall{on: on, before: h.refreshes})
}

func (h *spyHUD) setReducedCalls() []reducedCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]reducedCall(nil), h.reduced...)
}

// Track and Raise complete hudSurface. The spy maps no window, so it has nothing to place
// and nothing to raise.
func (h *spyHUD) Track(func(hud.Placement), func()) {}

func (h *spyHUD) Raise() bool { return false }

func (h *spyHUD) snapshot() (hudmodel.View, int, string, bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastView, h.refreshes, string(h.edge), h.actualVis, h.closed
}

// testController embeds *fake.Controller and overrides Subscribe/Status to inject
// deterministic startup states, overlap events and unsubscribe tracking.
type testController struct {
	*fake.Controller
	bus core.Bus

	mu           sync.Mutex
	status       core.Status
	calls        []string
	unsubscribed atomic.Int64
	onAfterSub   func(c *testController)
}

func newTestController(st core.Status) *testController {
	if st.Settings == (core.Settings{}) {
		st.Settings = core.DefaultSettings()
	}
	return &testController{Controller: fake.New(), status: st}
}

func (c *testController) Subscribe() (<-chan core.Event, func()) {
	c.mu.Lock()
	c.calls = append(c.calls, "subscribe")
	cb := c.onAfterSub
	c.mu.Unlock()

	ch, stop := c.bus.Subscribe()
	if cb != nil {
		cb(c)
	}
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			c.unsubscribed.Add(1)
			stop()
		})
	}
}

func (c *testController) Status() core.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "status")
	st := c.status
	st.Conversation.Messages = append([]core.Message(nil), c.status.Conversation.Messages...)
	if c.status.Pending != nil {
		p := *c.status.Pending
		st.Pending = &p
	}
	return st
}

func (c *testController) Publish(ev core.Event) { c.bus.Publish(ev) }

func (c *testController) callOrder() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func newUnitTestApp(loop *testMainLoop) *App {
	var app *App
	app = newApp(loop.schedule, loop.syncDisplay, func(ctx context.Context, onActivate func(hudFactory) error, onShutdown func()) error {
		return loop.run(ctx, app.surfaces.Coordinator(), onActivate, onShutdown)
	})
	return app
}

// startTestApp launches app.Run in a goroutine and returns a single-read stop function
// registered on t.Cleanup so the goroutine always exits even on early test failure.
func startTestApp(t *testing.T, app *App, ctl core.Controller, lockThread bool) func() error {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	runDone := make(chan error, 1)
	go func() {
		if lockThread {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
		}
		runDone <- app.Run(ctx, ctl)
	}()

	var (
		once   sync.Once
		runErr error
	)
	stop := func() error {
		once.Do(func() {
			cancel()
			select {
			case runErr = <-runDone:
			case <-time.After(10 * time.Second):
				runErr = errors.New("timed out waiting for App.Run to exit")
			}
		})
		return runErr
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

func pendingLen(d *dispatcher) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.queue)
}

func waitCondition(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not satisfied within %v", timeout)
}

// --- Focused unit tests ------------------------------------------------------

func TestDispatcherBuffersEarlyAndPreservesOrder(t *testing.T) {
	var scheduled []func()
	d := newDispatcher(func(fn func()) { scheduled = append(scheduled, fn) })

	var log []string
	if !d.Post(func() { log = append(log, "task-1") }) {
		t.Fatal("early Post returned false")
	}
	if !d.EnqueueEvent(core.Event{Kind: core.EvState, State: core.StateListening}) {
		t.Fatal("early EnqueueEvent returned false")
	}
	if !d.Post(func() { log = append(log, "task-2") }) {
		t.Fatal("second early Post returned false")
	}
	if len(scheduled) != 0 || len(log) != 0 {
		t.Fatalf("work ran before Start: scheduled=%d log=%v", len(scheduled), log)
	}

	d.Start(
		func(ev core.Event) { log = append(log, "ev:"+string(ev.Kind)) },
		func() { log = append(log, "flush") },
	)
	want := []string{"task-1", "ev:state", "flush", "task-2"}
	if strings.Join(log, ",") != strings.Join(want, ",") {
		t.Fatalf("early drain order = %v, want %v", log, want)
	}

	// Multiple posts before drain coalesce into one main-loop wakeup.
	d.Post(func() { log = append(log, "task-3") })
	d.Post(func() { log = append(log, "task-4") })
	if len(scheduled) != 1 {
		t.Fatalf("scheduled wakeups = %d, want 1", len(scheduled))
	}
	scheduled[0]()
	if len(log) != 6 || log[4] != "task-3" || log[5] != "task-4" {
		t.Fatalf("post-start log = %v", log)
	}

	d.Post(func() { log = append(log, "dropped") })
	d.Close()
	if d.Post(func() { log = append(log, "after-close") }) {
		t.Fatal("Post after Close returned true")
	}
	if d.EnqueueEvent(core.Event{Kind: core.EvNotice, Text: "ignored"}) {
		t.Fatal("EnqueueEvent after Close returned true")
	}
	scheduled[1]()
	if len(log) != 6 {
		t.Fatalf("callbacks ran after Close: %v", log)
	}
}

func TestDispatcherCoalescesLevelsAndPartialsPreservingOrder(t *testing.T) {
	var pending []func()
	d := newDispatcher(func(fn func()) { pending = append(pending, fn) })

	var got []core.Event
	flushes := 0
	d.Start(
		func(ev core.Event) { got = append(got, ev) },
		func() { flushes++ },
	)

	d.EnqueueEvent(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateListening})
	d.EnqueueEvent(core.Event{Kind: core.EvLevel, Conversation: "c1", Turn: 1, Level: 0.1})
	d.EnqueueEvent(core.Event{Kind: core.EvPartial, Conversation: "c1", Turn: 1, Text: "open", Tentative: "the"})
	d.EnqueueEvent(core.Event{Kind: core.EvLevel, Conversation: "c1", Turn: 1, Level: 0.4})
	d.EnqueueEvent(core.Event{Kind: core.EvPartial, Conversation: "c1", Turn: 1, Text: "open the", Tentative: "repo"})
	d.EnqueueEvent(core.Event{Kind: core.EvLevel, Conversation: "c1", Turn: 1, Level: 0.9})
	d.EnqueueEvent(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateIdle})
	d.EnqueueEvent(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 2, State: core.StateListening})
	d.EnqueueEvent(core.Event{Kind: core.EvPartial, Conversation: "c1", Turn: 2, Text: "fresh"})
	d.EnqueueEvent(core.Event{Kind: core.EvLevel, Conversation: "c1", Turn: 2, Level: 0.2})
	d.EnqueueEvent(core.Event{Kind: core.EvLevel, Conversation: "c1", Turn: 3, Level: 0.7})
	d.EnqueueEvent(core.Event{Kind: core.EvAssistantDelta, Conversation: "c1", Turn: 3, Text: "Done "})
	d.EnqueueEvent(core.Event{Kind: core.EvAssistantDelta, Conversation: "c1", Turn: 3, Text: "— "})
	d.EnqueueEvent(core.Event{Kind: core.EvAssistantDelta, Conversation: "c1", Turn: 3, Text: "starred."})

	if len(pending) != 1 {
		t.Fatalf("pending idle callbacks = %d, want 1", len(pending))
	}
	pending[0]()

	if flushes != 1 || len(got) != 11 {
		t.Fatalf("flushes=%d len(got)=%d, want 1 and 11", flushes, len(got))
	}
	if got[1].Kind != core.EvLevel || got[1].Level != 0.9 {
		t.Fatalf("coalesced level = %+v, want 0.9", got[1])
	}
	if got[2].Kind != core.EvPartial || got[2].Text != "open the" || got[2].Tentative != "repo" {
		t.Fatalf("coalesced partial = %+v", got[2])
	}
	if got[3].Kind != core.EvState || got[3].State != core.StateIdle {
		t.Fatalf("index 3 = %+v, want StateIdle", got[3])
	}
	if got[5].Kind != core.EvPartial || got[5].Text != "fresh" || got[5].Turn != 2 {
		t.Fatalf("post-state partial = %+v", got[5])
	}
	if got[6].Kind != core.EvLevel || got[6].Turn != 2 || got[7].Kind != core.EvLevel || got[7].Turn != 3 {
		t.Fatalf("turn boundary levels = %+v, %+v", got[6], got[7])
	}
	if deltas := got[8].Text + got[9].Text + got[10].Text; deltas != "Done — starred." {
		t.Fatalf("deltas = %q, want %q", deltas, "Done — starred.")
	}
}

func TestOverlayStableBeforeRunAndDisplaySync(t *testing.T) {
	// Overlay init errors are retained and returned without panicking.
	broken := newApp(nil, nil, nil)
	if err := broken.Overlay().HideForCapture(context.Background(), func() error { return nil }); !errors.Is(err, capture.ErrNilDispatch) {
		t.Fatalf("broken overlay HideForCapture = %v, want ErrNilDispatch", err)
	}
	if err := broken.Run(context.Background(), newTestController(core.Status{State: core.StateIdle})); !errors.Is(err, capture.ErrNilDispatch) {
		t.Fatalf("broken Run = %v, want ErrNilDispatch", err)
	}

	loop := newTestMainLoop()
	app := newUnitTestApp(loop)

	ov1, ov2 := app.Overlay(), app.Overlay()
	if ov1 == nil || ov1 != ov2 {
		t.Fatalf("Overlay() not stable before Run: %p vs %p", ov1, ov2)
	}
	// Before Run, drawing calls are buffered for the overlay host and Annotate returns its id.
	if id := ov1.Annotate(core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 1, Y: 2, W: 30, H: 40}}); id == "" {
		t.Fatal("early Annotate returned an empty id, want the buffered annotation's id")
	}
	ov1.ClearAnnotations("any")
	ov1.Pulse(desktop.Point{X: 10, Y: 20}, core.PulseClick)

	// Deterministic pre-Run cancelled HideForCapture: wait until queued, then cancel. The
	// drawing calls above are queued too, so the wait is relative to them.
	preQueued := pendingLen(app.dispatch)
	preCtx, preCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer preCancel()
	preErr := make(chan error, 1)
	go func() {
		preErr <- ov1.HideForCapture(preCtx, func() error {
			t.Error("fn ran despite cancelled context before Run")
			return nil
		})
	}()
	waitCondition(t, 2*time.Second, func() bool { return pendingLen(app.dispatch) > preQueued })
	preCancel()
	select {
	case err := <-preErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-Run cancelled HideForCapture = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pre-Run cancelled HideForCapture blocked")
	}

	// Deterministic pre-Run active HideForCapture: wait until queued before starting Run.
	var seqMu sync.Mutex
	var seq []string
	record := func(step string) {
		seqMu.Lock()
		seq = append(seq, step)
		seqMu.Unlock()
	}
	loop.onSync = func() { record("sync") }

	beforeQueued := pendingLen(app.dispatch)
	earlyCtx, earlyCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer earlyCancel()
	var earlyFnRan atomic.Bool
	earlyCapErr := make(chan error, 1)
	go func() {
		earlyCapErr <- ov1.HideForCapture(earlyCtx, func() error {
			earlyFnRan.Store(true)
			record("early-fn")
			return nil
		})
	}()
	waitCondition(t, 2*time.Second, func() bool { return pendingLen(app.dispatch) > beforeQueued })

	ctl := newTestController(core.Status{
		State:        core.StatePaused,
		Conversation: core.Conversation{ID: "c-cap"},
	})
	stop := startTestApp(t, app, ctl, false)
	loop.waitActivated(t)

	select {
	case err := <-earlyCapErr:
		if err != nil {
			t.Fatalf("early HideForCapture failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for early HideForCapture")
	}
	if !earlyFnRan.Load() {
		t.Fatal("early HideForCapture returned nil without running fn")
	}

	// Active HideForCapture: hide -> display.Sync -> fn (mid-capture suppressed) -> restore.
	loop.flush(t)
	h := loop.currentHUD()
	if _, _, _, actualVis, _ := h.snapshot(); !actualVis {
		t.Fatal("expected HUD visible for StatePaused before active HideForCapture")
	}

	seqMu.Lock()
	seq = nil
	seqMu.Unlock()
	h.mu.Lock()
	h.onSetVisible = func(v bool) {
		if v {
			record("show")
		} else {
			record("hide")
		}
	}
	h.mu.Unlock()

	activeCtx, activeCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer activeCancel()
	if err := ov1.HideForCapture(activeCtx, func() error {
		record("fn")
		if _, _, _, vis, _ := h.snapshot(); vis {
			return errors.New("HUD was still visible during fn")
		}
		ctl.Publish(core.Event{Kind: core.EvNotice, Conversation: "c-cap", Text: "mid-capture"})
		waitCondition(t, 2*time.Second, func() bool {
			v, _, _, _, _ := h.snapshot()
			return v.Notice == "mid-capture"
		})
		loop.flush(t)
		if _, _, _, vis, _ := h.snapshot(); vis {
			return errors.New("HUD became visible during active capture")
		}
		return nil
	}); err != nil {
		t.Fatalf("active HideForCapture failed: %v", err)
	}

	seqMu.Lock()
	gotSeq := append([]string(nil), seq...)
	seqMu.Unlock()
	if len(gotSeq) < 4 || gotSeq[0] != "hide" || gotSeq[1] != "sync" || gotSeq[2] != "fn" || gotSeq[len(gotSeq)-1] != "show" {
		t.Fatalf("capture sequence = %v, want hide -> sync -> fn -> ... -> show", gotSeq)
	}
	for i := 0; i < len(gotSeq)-1; i++ {
		if gotSeq[i] == "show" {
			t.Fatalf("surface restored prematurely in sequence %v", gotSeq)
		}
	}
	if _, _, _, vis, _ := h.snapshot(); !vis {
		t.Fatal("HUD was not restored after HideForCapture")
	}

	if err := stop(); err != nil {
		t.Fatalf("Run error on cancel: %v", err)
	}
	if err := ov1.HideForCapture(context.Background(), func() error { return nil }); !errors.Is(err, capture.ErrShutdown) {
		t.Fatalf("post-shutdown HideForCapture = %v, want capture.ErrShutdown", err)
	}
}

func TestAppEarlyShowBeforeRun(t *testing.T) {
	loop := newTestMainLoop()
	app := newUnitTestApp(loop)
	wins := newWindowRecorder(app, loop)
	app.windows = wins.factory

	app.Show("window")
	app.Show("hud")
	if n := wins.builds(); n != 0 {
		t.Fatalf("window built %d times before Run, want 0", n)
	}

	ctl := newTestController(core.Status{
		State:        core.StateIdle,
		Conversation: core.Conversation{ID: "c-show"},
	})
	stop := startTestApp(t, app, ctl, false)
	loop.waitActivated(t)
	loop.flush(t)

	h := loop.currentHUD()
	view, refreshes, edge, actualVis, _ := h.snapshot()
	if !view.EntryOpen || !view.Visible || !actualVis {
		t.Fatalf("early Show(hud) did not open entry: view=%+v actualVis=%v", view, actualVis)
	}
	if refreshes < 2 || edge != "top" {
		t.Fatalf("refreshes=%d edge=%q, want >=2 and top", refreshes, edge)
	}
	w := wins.only(t)
	if got := w.callsOf("present"); got != 1 {
		t.Fatalf("early Show(window) presented %d times, want 1", got)
	}
	waitMapped(t, w)

	app.Show("window")
	ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c-show", Turn: 1, State: core.StateThinking})
	waitCondition(t, 2*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateThinking
	})
	app.Show("hud")
	loop.flush(t)
	if v, _, _, _, _ := h.snapshot(); v.EntryOpen {
		t.Fatal("Show(hud) opened entry while controller was busy")
	}
	if n, got := wins.builds(), w.callsOf("present"); n != 1 || got != 2 {
		t.Fatalf("after a second Show(window): builds=%d presents=%d, want 1 and 2", n, got)
	}

	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppSubscribeBeforeStatusAndPendingApprovalRecovery(t *testing.T) {
	loop := newTestMainLoop()
	app := newUnitTestApp(loop)

	pending := &core.Approval{
		ID:      "ap-1",
		StepID:  "step-1",
		Title:   "Run a command?",
		Detail:  "git status",
		Risk:    "Runs a shell command",
		Expires: time.Now().Add(time.Minute),
	}
	ctl := newTestController(core.Status{
		State: core.StateWaiting,
		Conversation: core.Conversation{
			ID: "c-recover",
			Messages: []core.Message{
				{Role: core.RoleUser, Text: "Check git status"},
				{Role: core.RoleStep, Step: &core.Step{ID: "step-0", Tool: "screenshot", Title: "Looking", Status: core.StepOK}},
			},
		},
		Pending:  pending,
		Settings: core.Settings{HUDEdge: "bottom"},
	})
	ctl.onAfterSub = func(c *testController) {
		c.Publish(core.Event{Kind: core.EvUserMessage, Conversation: "c-recover", Turn: 1, Text: "Check git status"})
		c.Publish(core.Event{Kind: core.EvStepStarted, Conversation: "c-recover", Turn: 1, Step: &core.Step{ID: "step-0", Tool: "screenshot", Title: "Looking", Status: core.StepRunning}})
		c.Publish(core.Event{Kind: core.EvApprovalRequested, Conversation: "c-recover", Turn: 1, Approval: pending})
		c.Publish(core.Event{Kind: core.EvNotice, Conversation: "c-recover", Turn: 1, Text: "overlap-marker"})
	}

	stop := startTestApp(t, app, ctl, false)
	loop.waitActivated(t)

	order := ctl.callOrder()
	if len(order) < 2 || order[0] != "subscribe" || order[1] != "status" {
		t.Fatalf("startup call order = %v, want [subscribe status ...]", order)
	}

	h := loop.currentHUD()
	waitCondition(t, 2*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.Notice == "overlap-marker"
	})
	loop.flush(t)

	v, _, edge, _, _ := h.snapshot()
	if edge != "bottom" || !v.HasApproval || v.Approval.ID != "ap-1" || v.State != core.StateWaiting {
		t.Fatalf("pending approval recovery mismatch: edge=%q view=%+v", edge, v)
	}
	if v.StepCount != 1 || v.Turn != 1 {
		t.Fatalf("overlap duplicated state: StepCount=%d Turn=%d, want 1 and 1", v.StepCount, v.Turn)
	}

	resolved := *pending
	resolved.Outcome = core.ApprovalAllowed
	ctl.Publish(core.Event{Kind: core.EvApprovalResolved, Conversation: "c-recover", Turn: 1, Approval: &resolved})
	waitCondition(t, 2*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return !v.HasApproval
	})

	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppStartupCancellationAndCleanShutdown(t *testing.T) {
	// Pre-cancelled context returns nil and closes overlay.
	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()
	app1 := newUnitTestApp(newTestMainLoop())
	if err := app1.Run(preCtx, newTestController(core.Status{State: core.StateIdle})); err != nil {
		t.Fatalf("pre-cancelled Run = %v, want nil", err)
	}
	if err := app1.Overlay().HideForCapture(context.Background(), func() error { return nil }); !errors.Is(err, capture.ErrShutdown) {
		t.Fatalf("overlay after pre-cancel = %v, want capture.ErrShutdown", err)
	}

	// Unsupported layer-shell and no-display errors propagate cleanly and close coordinator.
	for _, wantErr := range []error{ErrLayerShellUnsupported, ErrNoDisplay} {
		loop := newTestMainLoop()
		loop.startErr = wantErr
		app := newUnitTestApp(loop)
		if err := app.Run(context.Background(), newTestController(core.Status{State: core.StateIdle})); !errors.Is(err, wantErr) {
			t.Fatalf("Run = %v, want %v", err, wantErr)
		}
		if err := app.Overlay().HideForCapture(context.Background(), func() error { return nil }); !errors.Is(err, capture.ErrShutdown) {
			t.Fatalf("overlay after %v = %v, want capture.ErrShutdown", wantErr, err)
		}
	}

	if err := newUnitTestApp(newTestMainLoop()).Run(context.Background(), nil); err == nil {
		t.Fatal("Run(nil) succeeded, want error")
	}

	// Mid-run cancellation unsubscribes controller, closes HUD and rejects duplicate Run.
	loop := newTestMainLoop()
	app := newUnitTestApp(loop)
	ctl := newTestController(core.Status{State: core.StateIdle})
	stop := startTestApp(t, app, ctl, false)
	loop.waitActivated(t)
	h := loop.currentHUD()

	if err := stop(); err != nil {
		t.Fatalf("mid-run cancel returned %v, want nil", err)
	}
	if _, _, _, _, closed := h.snapshot(); !closed {
		t.Fatal("HUD.Close was not called on shutdown")
	}
	if ctl.unsubscribed.Load() != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", ctl.unsubscribed.Load())
	}
	if err := app.Run(context.Background(), ctl); err == nil {
		t.Fatal("second Run on same App succeeded, want error")
	}
}

func TestAppOrderedBurstAndDemoReplay(t *testing.T) {
	loop := newTestMainLoop()
	app := newUnitTestApp(loop)

	demo := fake.New()
	demo.Speed = 0

	stop := startTestApp(t, app, demo, false)
	loop.waitActivated(t)
	h := loop.currentHUD()

	// Voice turn: listen -> stop -> wait -> approve -> done.
	demo.Listen()
	waitCondition(t, 2*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateListening
	})
	demo.StopListening()
	waitCondition(t, 3*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateWaiting && v.HasApproval
	})
	v, _, _, _, _ := h.snapshot()
	demo.Answer(v.Approval.ID, true)
	waitCondition(t, 3*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateDone && v.AssistantComplete
	})
	v, _, _, _, _ = h.snapshot()
	if !strings.Contains(v.AssistantMessage, "fazai is starred") || v.StepCount != 5 {
		t.Fatalf("unexpected voice reply=%q steps=%d", v.AssistantMessage, v.StepCount)
	}

	// Denied typed turn.
	demo.Submit("Star again")
	waitCondition(t, 3*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateWaiting && v.HasApproval
	})
	v, _, _, _, _ = h.snapshot()
	demo.Answer(v.Approval.ID, false)
	waitCondition(t, 3*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateDone && strings.Contains(v.AssistantMessage, "didn't star")
	})

	// Mid-turn cancel returns to idle.
	demo.Submit("Cancel while waiting")
	waitCondition(t, 3*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateWaiting
	})
	demo.Cancel()
	waitCondition(t, 2*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.State == core.StateIdle
	})

	// NewConversation resets conversation ID.
	prevConv := demo.Status().Conversation.ID
	demo.NewConversation()
	waitCondition(t, 2*time.Second, func() bool {
		v, _, _, _, _ := h.snapshot()
		return v.Conversation != "" && v.Conversation != prevConv && v.State == core.StateIdle
	})

	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

// --- Live GTK lifecycle test (FAZAI_LIVE_UI=1 via live-capture.sh tests) -----

func TestLiveGTKHostLifecycle(t *testing.T) {
	uitest.Live(t)
	uitest.RequirePrivateWayland(t)

	output := os.Getenv("FAZAI_LIVE_OUTPUT")
	if output == "" {
		output = "HEADLESS-1"
	}
	capDir := os.Getenv("FAZAI_TEST_CAPTURE_DIR")
	if capDir == "" {
		capDir = t.TempDir()
	}

	ctl := newTestController(core.Status{
		State:        core.StateIdle,
		Conversation: core.Conversation{ID: "live-1"},
		Settings:     core.DefaultSettings(),
	})

	app := NewApp()
	ov := app.Overlay()
	stop := startTestApp(t, app, ctl, true)

	// Wait deterministically for GTK activation, HUD registration and display.Sync.
	actCtx, actCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer actCancel()
	if err := ov.HideForCapture(actCtx, func() error { return nil }); err != nil {
		t.Fatalf("activation sync barrier failed: %v", err)
	}

	idlePath := filepath.Join(capDir, uitest.PNGName("live-idle", output))
	idle := grimSampler(t, output, idlePath)

	// Show("hud") opens the entry and settles distinct from idle. This scene holds the HUD
	// alone; the main window has its own live tests.
	app.Show("hud")
	entryPath := filepath.Join(capDir, uitest.PNGName("live-entry", output))
	entrySampler := waitSettledDiff(t, 5*time.Second, output, entryPath, idle)

	// Error scene settles visibly distinct from both idle and entry.
	ctl.Publish(core.Event{Kind: core.EvError, Conversation: "live-1", Turn: 1, Text: "Hex isn't running"})
	errPath := filepath.Join(capDir, uitest.PNGName("live-error", output))
	errSampler := waitSettledDiff(t, 5*time.Second, output, errPath, idle, entrySampler)

	// Paused scene settles visibly distinct from idle, entry and error.
	ctl.Publish(core.Event{Kind: core.EvState, Conversation: "live-1", Turn: 2, State: core.StatePaused, Text: "You moved the mouse"})
	pausedPath := filepath.Join(capDir, uitest.PNGName("live-paused", output))
	pausedSampler := waitSettledDiff(t, 5*time.Second, output, pausedPath, idle, entrySampler, errSampler)
	pausedCap, err := uitest.LoadCapture(capDir, "live-paused", output)
	if err != nil {
		t.Fatalf("load paused capture: %v", err)
	}

	// HideForCapture must hide the HUD before fn runs (no sleep inside fn!)
	// so the hidden frame matches idle exactly, then restore the same paused frame.
	hiddenPath := filepath.Join(capDir, uitest.PNGName("live-hidden", output))
	capCtx, capCancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer capCancel()
	if err := ov.HideForCapture(capCtx, func() error {
		return runGrim(output, hiddenPath)
	}); err != nil {
		t.Fatalf("HideForCapture failed: %v", err)
	}

	hiddenCap, err := uitest.LoadCapture(capDir, "live-hidden", output)
	if err != nil {
		t.Fatalf("load hidden capture: %v", err)
	}
	if err := uitest.RequireFresh(pausedCap, hiddenCap); err != nil {
		t.Fatalf("hidden capture was not fresh: %v", err)
	}
	if leaked := diffPixels(t, idle, hiddenCap.Sampler); leaked != 0 {
		t.Fatalf("HUD leaked %d non-background pixels during HideForCapture", leaked)
	}

	restoredPath := filepath.Join(capDir, uitest.PNGName("live-restored", output))
	restoredSampler := waitSettledDiff(t, 5*time.Second, output, restoredPath, idle)
	restoredCap, err := uitest.LoadCapture(capDir, "live-restored", output)
	if err != nil {
		t.Fatalf("load restored capture: %v", err)
	}
	if err := uitest.RequireFresh(hiddenCap, restoredCap); err != nil {
		t.Fatalf("restored capture was not fresh: %v", err)
	}
	if delta := diffPixels(t, pausedSampler, restoredSampler); delta != 0 {
		t.Fatalf("restored paused frame differed from pre-capture paused frame by %d pixels", delta)
	}

	// The real animation setting, flipped while the HUD is up, after the captures.
	checkLiveReducedWatch(t, app)

	if err := stop(); err != nil {
		t.Fatalf("App.Run returned error on shutdown: %v", err)
	}
	if app.unwatchAnimations != nil {
		t.Error("reduced watch: still connected after shutdown")
	}
	if ctl.unsubscribed.Load() != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", ctl.unsubscribed.Load())
	}
}

func runGrim(output, path string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "grim", "-o", output, path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("grim -o %s %s: %w (%s)", output, path, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func grimSampler(t *testing.T, output, path string) *uitest.Sampler {
	t.Helper()
	if err := runGrim(output, path); err != nil {
		t.Fatal(err)
	}
	s, err := uitest.LoadPNG(path)
	if err != nil {
		t.Fatalf("load capture %s: %v", path, err)
	}
	return s
}

// waitSettledDiff waits until a capture differs from every reference and two
// consecutive frames 200ms apart are identical, ensuring open/morph animations settled.
func waitSettledDiff(t *testing.T, timeout time.Duration, output, path string, refs ...*uitest.Sampler) *uitest.Sampler {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var prev *uitest.Sampler
	for time.Now().Before(deadline) {
		cur := grimSampler(t, output, path)
		if differsFromAll(t, cur, refs) {
			if prev != nil && diffPixels(t, prev, cur) == 0 {
				return cur
			}
			prev = cur
		} else {
			prev = nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("capture %s did not settle distinct from references within %v", path, timeout)
	return nil
}

func differsFromAll(t *testing.T, s *uitest.Sampler, refs []*uitest.Sampler) bool {
	t.Helper()
	for _, r := range refs {
		if diffPixels(t, s, r) == 0 {
			return false
		}
	}
	return true
}

func diffPixels(t *testing.T, a, b *uitest.Sampler) int {
	t.Helper()
	sa, sb := a.Size(), b.Size()
	if sa != sb {
		t.Fatalf("capture dimensions differ: %v vs %v", sa, sb)
	}
	diff := 0
	for y := 0; y < sa.Y; y++ {
		for x := 0; x < sa.X; x++ {
			ca, err := a.At(image.Point{X: x, Y: y})
			if err != nil {
				t.Fatalf("sample a(%d,%d): %v", x, y, err)
			}
			cb, err := b.At(image.Point{X: x, Y: y})
			if err != nil {
				t.Fatalf("sample b(%d,%d): %v", x, y, err)
			}
			if ca != cb {
				diff++
			}
		}
	}
	return diff
}
