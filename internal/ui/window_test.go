//go:build !windows

package ui

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
)

// --- Recording main window ------------------------------------------------------

// windowRecorder is a windowFactory that builds recording windows. Each registers with the
// app's capture coordinator like the real window, so captures hide it. Every call the host
// makes must come on the main loop; one that doesn't is counted.
type windowRecorder struct {
	app  *App
	loop *testMainLoop

	mu       sync.Mutex
	fail     []error // returned by the next builds, in order
	attempts int
	ctls     []core.Controller
	wins     []*recWindow
	offLoop  int
}

func newWindowRecorder(app *App, loop *testMainLoop) *windowRecorder {
	return &windowRecorder{app: app, loop: loop}
}

func (r *windowRecorder) checkLoop() {
	if !r.loop.inLoop.Load() {
		r.mu.Lock()
		r.offLoop++
		r.mu.Unlock()
	}
}

func (r *windowRecorder) factory(ctl core.Controller, hooks windowHooks) (mainWindow, error) {
	r.checkLoop()
	r.mu.Lock()
	r.attempts++
	r.ctls = append(r.ctls, ctl)
	if len(r.fail) > 0 {
		err := r.fail[0]
		r.fail = r.fail[1:]
		r.mu.Unlock()
		return nil, err
	}
	r.mu.Unlock()

	w := &recWindow{rec: r, hooks: hooks}
	surf, err := r.app.surfaces.Coordinator().RegisterSurface(w.setMapped)
	if err != nil {
		return nil, err
	}
	w.surf = surf
	r.mu.Lock()
	r.wins = append(r.wins, w)
	r.mu.Unlock()
	return w, nil
}

func (r *windowRecorder) builds() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts
}

func (r *windowRecorder) offLoopCalls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.offLoop
}

// only returns the one window built so far.
func (r *windowRecorder) only(t *testing.T) *recWindow {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.wins) != 1 {
		t.Fatalf("windows built = %d, want 1", len(r.wins))
	}
	return r.wins[0]
}

type recWindow struct {
	rec   *windowRecorder
	hooks windowHooks
	surf  *capture.Surface

	mu     sync.Mutex
	calls  []string
	events []core.Event
	mapped bool

	// At Close: whether the coordinator still took registrations, and whether the HUD was
	// already closed.
	coordLiveAtClose bool
	hudClosedAtClose bool
}

func (w *recWindow) record(call string) {
	w.rec.checkLoop()
	w.mu.Lock()
	w.calls = append(w.calls, call)
	w.mu.Unlock()
}

func (w *recWindow) Present() {
	w.record("present")
	w.surf.SetVisible(true)
}

func (w *recWindow) OpenSetup() {
	w.record("open-setup")
	w.surf.SetVisible(true)
}

func (w *recWindow) Apply(ev core.Event) {
	w.rec.checkLoop()
	w.mu.Lock()
	w.events = append(w.events, ev)
	w.mu.Unlock()
}

func (w *recWindow) Close() {
	w.record("close")
	probe, err := w.rec.app.surfaces.Coordinator().RegisterSurface(func(bool) {})
	if err == nil {
		probe.Unregister()
	}
	hudClosed := false
	if h := w.rec.loop.currentHUD(); h != nil {
		_, _, _, _, hudClosed = h.snapshot()
	}
	w.mu.Lock()
	w.coordLiveAtClose = err == nil
	w.hudClosedAtClose = hudClosed
	w.mu.Unlock()
	w.surf.Unregister()
}

func (w *recWindow) setMapped(v bool) {
	w.rec.checkLoop()
	w.mu.Lock()
	w.mapped = v
	w.mu.Unlock()
}

func (w *recWindow) visible() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.mapped
}

func (w *recWindow) callsOf(call string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, c := range w.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (w *recWindow) eventTexts() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.events))
	for _, ev := range w.events {
		text := ev.Text
		if ev.Kind == core.EvHealth && ev.Health != nil {
			text = ev.Health.Hex
		}
		out = append(out, string(ev.Kind)+":"+text)
	}
	return out
}

// windowRig is an app on the manual main loop with a recording window and the overlay rig's
// fake canvases, so settings changes and captures can be observed.
type windowRig struct {
	*overlayRig
	wins *windowRecorder
}

func newWindowRig(t *testing.T, st core.Status) *windowRig {
	t.Helper()
	r := newOverlayRig(t, st, outL)
	wins := newWindowRecorder(r.app, r.loop)
	r.app.windows = wins.factory
	return &windowRig{overlayRig: r, wins: wins}
}

// showWindow shows the window and waits until the show ran on the main loop. The map it
// asks for is applied by the coordinator later; waitMapped waits for that.
func (r *windowRig) showWindow(t *testing.T) {
	t.Helper()
	r.app.Show("window")
	r.loop.flush(t)
}

// waitMapped waits until w is mapped.
func waitMapped(t *testing.T, w *recWindow) {
	t.Helper()
	waitCondition(t, 2*time.Second, w.visible)
}

// --- Tests ---------------------------------------------------------------------

func TestAppWindowIsBuiltOnceOnFirstShowAndReused(t *testing.T) {
	r := newWindowRig(t, idleStatus())
	stop := r.start(t)

	r.sync(t, "activated")
	if n := r.wins.builds(); n != 0 {
		t.Fatalf("window built %d times without a show, want 0", n)
	}

	r.showWindow(t)
	w := r.wins.only(t)
	if got := w.callsOf("present"); got != 1 {
		t.Fatalf("first show: presents=%d, want 1", got)
	}
	waitMapped(t, w)
	r.wins.mu.Lock()
	ctls := slices.Clone(r.wins.ctls)
	r.wins.mu.Unlock()
	if len(ctls) != 1 || ctls[0] != core.Controller(r.ctl) {
		t.Fatalf("window built with controllers %v, want only the running one", ctls)
	}

	// Shows from several goroutines reach the same window.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.app.Show("window")
		}()
	}
	wg.Wait()
	r.loop.flush(t)
	if n, got := r.wins.builds(), w.callsOf("present"); n != 1 || got != 5 {
		t.Fatalf("after five shows: builds=%d presents=%d, want 1 and 5", n, got)
	}
	if n := r.wins.offLoopCalls(); n != 0 {
		t.Fatalf("%d window calls ran off the main loop", n)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppWindowBuildFailureIsRetriedOnNextShow(t *testing.T) {
	r := newWindowRig(t, idleStatus())
	r.wins.fail = []error{errors.New("no window today")}
	stop := r.start(t)

	r.showWindow(t)
	if n := r.wins.builds(); n != 1 {
		t.Fatalf("build attempts after a failed show = %d, want 1", n)
	}
	r.onMain(t, func() {
		if r.app.win != nil {
			t.Error("a failed build left a window behind")
		}
	})

	r.showWindow(t)
	w := r.wins.only(t)
	if n, got := r.wins.builds(), w.callsOf("present"); n != 2 || got != 1 {
		t.Fatalf("retry: attempts=%d presents=%d, want 2 and 1", n, got)
	}
	waitMapped(t, w)
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppWindowClosesBeforeSurfacesAndIsInertAfterShutdown(t *testing.T) {
	r := newWindowRig(t, idleStatus())
	stop := r.start(t)
	r.showWindow(t)
	w := r.wins.only(t)
	waitMapped(t, w)

	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
	w.mu.Lock()
	closes, coordLive, hudClosed := 0, w.coordLiveAtClose, w.hudClosedAtClose
	for _, c := range w.calls {
		if c == "close" {
			closes++
		}
	}
	w.mu.Unlock()
	if closes != 1 {
		t.Fatalf("window closed %d times at shutdown, want 1", closes)
	}
	if !coordLive {
		t.Fatal("the capture coordinator was closed before the window")
	}
	if hudClosed {
		t.Fatal("the HUD was closed before the window")
	}

	// After shutdown nothing builds, presents or reaches the HUD or the window.
	r.app.Show("window")
	w.hooks.applied(core.Settings{HUDEdge: "bottom"})
	w.hooks.openSetup()
	if n := r.wins.builds(); n != 1 {
		t.Fatalf("builds after shutdown = %d, want 1", n)
	}
	if got := w.callsOf("present") + w.callsOf("open-setup"); got != 1 {
		t.Fatalf("present/open-setup calls after shutdown = %d, want the 1 from before", got)
	}
	if got := r.loop.currentHUD().setEdgeCalls(); len(got) != 0 {
		t.Fatalf("SetEdge after shutdown: %v, want none", got)
	}
}

func TestAppWindowGetsEventsInOrderWithoutFrequentOnes(t *testing.T) {
	r := newWindowRig(t, idleStatus())
	stop := r.start(t)

	// Before the window exists its pages read the controller themselves; nothing queues.
	r.ctl.Publish(core.Event{Kind: core.EvNotice, Conversation: "c1", Text: "before"})
	r.sync(t, "pre-window")
	r.showWindow(t)
	w := r.wins.only(t)
	waitMapped(t, w)

	step := &core.Step{ID: "s1", Tool: "screenshot", Title: "Looking", Status: core.StepRunning}
	done := *step
	done.Status = core.StepOK
	for _, ev := range []core.Event{
		{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateListening},
		{Kind: core.EvLevel, Conversation: "c1", Turn: 1, Level: 0.5},
		{Kind: core.EvPartial, Conversation: "c1", Turn: 1, Text: "open the"},
		{Kind: core.EvUserMessage, Conversation: "c1", Turn: 1, Text: "open the docs"},
		{Kind: core.EvStepStarted, Conversation: "c1", Turn: 1, Step: step},
		{Kind: core.EvStepFinished, Conversation: "c1", Turn: 1, Step: &done},
		{Kind: core.EvAssistantDelta, Conversation: "c1", Turn: 1, Text: "Open"},
		{Kind: core.EvAssistantMessage, Conversation: "c1", Turn: 1, Text: "Opened"},
		{Kind: core.EvNotice, Conversation: "c1", Turn: 1, Text: "note"},
		{Kind: core.EvTurnDone, Conversation: "c1", Turn: 1},
	} {
		r.ctl.Publish(ev)
	}
	r.sync(t, "end")

	want := []string{
		"state:",
		"user_message:open the docs",
		"step_started:",
		"step_finished:",
		"assistant_message:Opened",
		"notice:note",
		"turn_done:",
		"health:end",
	}
	if got := w.eventTexts(); !slices.Equal(got, want) {
		t.Fatalf("window events = %v, want %v", got, want)
	}
	v, _, _, _, _ := r.loop.currentHUD().snapshot()
	if v.AssistantMessage != "Opened" || v.StepCount != 1 {
		t.Fatalf("HUD view after the turn: reply=%q steps=%d, want Opened and 1", v.AssistantMessage, v.StepCount)
	}
	if n := r.wins.offLoopCalls(); n != 0 {
		t.Fatalf("%d window calls ran off the main loop", n)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppSavedSettingsMoveHUDAndOverlayOnly(t *testing.T) {
	r := newWindowRig(t, idleStatus())
	stop := r.start(t)
	r.showWindow(t)
	w := r.wins.only(t)
	waitMapped(t, w)
	h := r.loop.currentHUD()

	id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0))
	r.loop.flush(t)
	if got := r.itemIDs(t, "L"); !slices.Equal(got, []string{id}) {
		t.Fatalf("items before saving = %v, want [%s]", got, id)
	}

	// A save that changes neither keeps the HUD where it is and what is drawn.
	same := core.DefaultSettings()
	same.Model = "opus"
	r.onMain(t, func() { w.hooks.applied(same) })
	if _, _, edge, _, _ := h.snapshot(); edge != "top" {
		t.Fatalf("edge after an unrelated save = %q, want top", edge)
	}
	if got := r.itemIDs(t, "L"); !slices.Equal(got, []string{id}) {
		t.Fatalf("items after an unrelated save = %v, want [%s]", got, id)
	}

	moved := same
	moved.HUDEdge = "bottom"
	moved.ShowOverlay = false
	r.onMain(t, func() { w.hooks.applied(moved) })
	if _, _, edge, _, _ := h.snapshot(); edge != "bottom" {
		t.Fatalf("edge after saving bottom = %q, want bottom", edge)
	}
	if got := r.itemIDs(t, "L"); len(got) != 0 {
		t.Fatalf("items after turning the overlay off = %v, want none", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("Annotate after turning the overlay off = %q, want empty", got)
	}

	// An unset edge is the default one, as at activation.
	unset := same
	unset.HUDEdge = ""
	r.onMain(t, func() { w.hooks.applied(unset) })
	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"top", "bottom", "top"}) {
		t.Fatalf("SetEdge calls = %v, want [top bottom top]", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got == "" {
		t.Fatal("Annotate after turning the overlay back on returned empty")
	}

	// Capture hiding is untouched: the window and the HUD hide and come back.
	r.app.Show("hud")
	waitCondition(t, 2*time.Second, func() bool {
		_, _, _, vis, _ := h.snapshot()
		return vis && w.visible()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := r.ov.HideForCapture(ctx, func() error {
		_, _, _, hudVis, _ := h.snapshot()
		if w.visible() || hudVis {
			return errors.New("a surface was shown during the capture")
		}
		return nil
	}); err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}
	waitCondition(t, 2*time.Second, func() bool {
		_, _, _, vis, _ := h.snapshot()
		return vis && w.visible()
	})
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppActivationSettingsHoldUntilASave(t *testing.T) {
	st := idleStatus()
	st.Settings.HUDEdge = "bottom"
	st.Settings.ShowOverlay = false
	r := newWindowRig(t, st)
	stop := r.start(t)
	h := r.loop.currentHUD()

	// The stored settings change behind the UI's back; only a save may move the HUD.
	changed := core.DefaultSettings()
	if err := r.ctl.UpdateSettings(changed); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	r.ctl.mu.Lock()
	r.ctl.status.Settings = changed
	r.ctl.mu.Unlock()

	r.showWindow(t)
	r.showWindow(t)
	r.sync(t, "after-show")

	if _, _, edge, _, _ := h.snapshot(); edge != "bottom" {
		t.Fatalf("edge = %q, want the activation edge bottom", edge)
	}
	if got := h.setEdgeCalls(); len(got) != 0 {
		t.Fatalf("SetEdge calls without a save = %v, want none", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("Annotate = %q, want empty: the overlay stays off until a save", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppOpenSetupStaysInTheSameWindow(t *testing.T) {
	r := newWindowRig(t, idleStatus())
	stop := r.start(t)
	r.showWindow(t)
	w := r.wins.only(t)
	waitMapped(t, w)

	r.onMain(t, func() { w.hooks.openSetup() })
	if n, got := r.wins.builds(), w.callsOf("open-setup"); n != 1 || got != 1 {
		t.Fatalf("open setup: builds=%d open-setup calls=%d, want 1 and 1", n, got)
	}
	if n := r.wins.offLoopCalls(); n != 0 {
		t.Fatalf("%d window calls ran off the main loop", n)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}
