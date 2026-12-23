package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

func replyScript(text string) claudeScript {
	return func(ctx context.Context, _ *fakeSession, _ string, fn func(agent.Event)) error {
		fn(agent.AssistantText{ID: "m1", Text: text})
		return nil
	}
}

func hasLine(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

// ---- construction and decoding ----

func TestBuildCoreRequiresDependencies(t *testing.T) {
	base := coreDeps{
		Settings: core.DefaultSettings(), Screen: &fakedesk.Screen{}, Input: &fakedesk.Input{},
		Windows: fakedesk.NewWindows(), Voice: (&fakeVoice{}).start,
		NewAgent: (&fakeClaude{}).New, Watcher: newFakeWatcher(),
	}
	noWatcher := base
	noWatcher.Watcher = nil
	if _, err := buildCore(context.Background(), noWatcher); err == nil || !strings.Contains(err.Error(), "watcher") {
		t.Errorf("missing watcher: err = %v", err)
	}
	noAgent := base
	noAgent.NewAgent = nil
	if _, err := buildCore(context.Background(), noAgent); err == nil {
		t.Error("missing agent factory was accepted")
	}
	bad := base
	bad.Settings.Approvals = "sometimes"
	if _, err := buildCore(context.Background(), bad); err == nil {
		t.Error("invalid settings were accepted")
	}
	c, err := buildCore(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close without Run: %v", err)
	}
}

func TestDecodeStrict(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		ok        bool
	}{
		{"valid", `{"name":"click","arguments":{"x":1},"session":"s","requestId":"r"}`, true},
		{"surrounding space", ` {"name":"click"} `, true},
		{"empty", ``, false},
		{"null", `null`, false},
		{"unknown field", `{"name":"click","extra":true}`, false},
		{"trailing object", `{"name":"click"}{"name":"x"}`, false},
		{"trailing garbage", `{"name":"click"} x`, false},
		{"array", `[]`, false},
		{"wrong type", `{"name":3}`, false},
	} {
		var p mcp.CallParams
		err := decodeStrict(json.RawMessage(tc.raw), &p)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func TestNewCoreMalformedSettingsIsAClearError(t *testing.T) {
	isolateProfile(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // never the user's real history
	// The store creates its dir and file private to this user (on Windows a protected DACL), so
	// the malformed body overwritten into that file is what the core trips on, not its ACL.
	st, err := config.New(config.Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(core.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.SettingsPath(), []byte(`{"approvals": `), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = newCore(context.Background(), core.NopOverlay{}, daemonOptions{})
	if err == nil {
		t.Fatal("malformed settings were accepted")
	}
	if !strings.Contains(err.Error(), "settings") || !strings.Contains(err.Error(), st.SettingsPath()) {
		t.Errorf("error doesn't name the settings file: %v", err)
	}
	if !strings.Contains(err.Error(), "cannot parse settings") {
		t.Errorf("the settings file was refused for something other than its content: %v", err)
	}
}

func TestNewCoreBuildsWithoutTouchingTheDesktop(t *testing.T) {
	isolateProfile(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	c, err := newCore(context.Background(), core.NopOverlay{}, daemonOptions{})
	if err != nil {
		t.Fatal(err)
	}
	st := c.Controller().Status()
	if st.State != core.StateIdle {
		t.Errorf("state = %s", st.State)
	}
	if st.Health.Takeover == "" {
		t.Error("takeover must be unhealthy until the watcher reports")
	}
	if want := core.DefaultSettings(); st.Settings != want {
		t.Errorf("settings = %+v, want defaults", st.Settings)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// ---- tools.* methods ----

func TestToolsListOverIPC(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("ok")})
	var res struct{ Tools []mcp.Tool }
	h.mustCall("tools.list", nil, &res)
	names := map[string]bool{}
	for _, tl := range res.Tools {
		names[tl.Name] = true
		if len(tl.InputSchema) == 0 {
			t.Errorf("tool %s has no schema", tl.Name)
		}
	}
	for _, want := range []string{"screenshot", "click", "type_text", "windows"} {
		if !names[want] {
			t.Errorf("tools.list is missing %s (got %v)", want, names)
		}
	}
}

func TestToolsMethodsRefuseBeforeTheRegistry(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("ok")})
	// No Claude session exists yet, so no capability can be valid.
	// Trailing data can't be sent at all: the IPC client marshals json.RawMessage, which rejects
	// it before the wire. TestDecodeStrict covers that case against decodeStrict directly.
	for _, tc := range []struct {
		name, method string
		params       any
		want         string
	}{
		{"missing params", "tools.call", nil, "missing params"},
		{"null params", "tools.call", json.RawMessage(`null`), "missing params"},
		{"unknown field", "tools.call", json.RawMessage(`{"name":"screenshot","extra":1}`), "bad params"},
		{"no capability", "tools.call", mcp.CallParams{Name: "screenshot", RequestID: "r1"}, "not authorized"},
		{"guessed capability", "tools.call", mcp.CallParams{Name: "screenshot", Session: "guess", RequestID: "r2"}, "not authorized"},
		{"cancel unknown field", "tools.cancel", json.RawMessage(`{"requestId":"r","extra":1}`), "bad params"},
		{"cancel no params", "tools.cancel", nil, "missing params"},
		{"cancel guessed capability", "tools.cancel", mcp.CancelParams{Session: "guess", RequestID: "r3"}, "not authorized"},
	} {
		err := h.call(tc.method, tc.params, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if h.screen.Shots != 0 {
		t.Errorf("a refused call reached the screen (%d captures)", h.screen.Shots)
	}
	if got := h.input.Lines(); len(got) != 0 {
		t.Errorf("a refused call reached input: %v", got)
	}
}

// A live session's capability is the only key: a near miss and a replayed request id are refused
// and never reach the registry.
func TestCapabilityAndReplayNeverReachTheRegistry(t *testing.T) {
	var h *harness
	var wrongErr, replayErr, firstErr, cancelErr error
	h = newHarness(t, harnessOpts{script: func(ctx context.Context, s *fakeSession, _ string, fn func(agent.Event)) error {
		good := s.opts.SessionCapability
		wrong := mcp.NewIPCProxy(h.client, good+"x")
		_, wrongErr = wrong.CallTool(ctx, mcp.CallParams{Name: "screenshot"})
		cancelErr = h.client.Call(ctx, "tools.cancel", mcp.CancelParams{Session: good + "x", RequestID: "rid-1"}, nil)

		p := mcp.CallParams{Name: "screenshot", Session: good, RequestID: "rid-1"}
		var res mcp.CallResult
		firstErr = h.client.Call(ctx, "tools.call", p, &res)
		replayErr = h.client.Call(ctx, "tools.call", p, &res)
		fn(agent.AssistantText{ID: "m1", Text: "done"})
		return nil
	}})
	c := h.subscribe()
	h.ask("look")
	c.untilState(core.StateDone)

	if wrongErr == nil || !strings.Contains(wrongErr.Error(), "not authorized") {
		t.Errorf("wrong capability: err = %v", wrongErr)
	}
	if cancelErr == nil || !strings.Contains(cancelErr.Error(), "not authorized") {
		t.Errorf("cancel with wrong capability: err = %v", cancelErr)
	}
	if firstErr != nil {
		t.Errorf("valid call failed: %v", firstErr)
	}
	if replayErr == nil || !strings.Contains(replayErr.Error(), "stale") {
		t.Errorf("replayed request id: err = %v", replayErr)
	}
	if h.screen.Shots != 1 {
		t.Errorf("screen captured %d times, want exactly the one valid call", h.screen.Shots)
	}
	steps := 0
	for _, e := range c.seen {
		if e.Kind == core.EvStepStarted {
			steps++
		}
	}
	if steps != 1 {
		t.Errorf("%d steps started, want 1", steps)
	}
}

// ---- typed ask ----

func TestTypedAskStreamsAndReturnsAnImage(t *testing.T) {
	var h *harness
	var got shotInfo
	var callErr error
	h = newHarness(t, harnessOpts{script: func(ctx context.Context, s *fakeSession, _ string, fn func(agent.Event)) error {
		proxy := mcp.NewIPCProxy(h.client, s.opts.SessionCapability)
		res, err := proxy.CallTool(ctx, mcp.CallParams{Name: "screenshot"})
		if err != nil {
			callErr = err
			return err
		}
		got, callErr = decodeShot(res)
		fn(agent.Delta{Text: "I can "})
		fn(agent.Delta{Text: "see the screen"})
		fn(agent.AssistantText{ID: "m1", Text: "I can see the screen"})
		return nil
	}})
	c := h.subscribe()
	h.ask("what is on the screen?")
	c.untilState(core.StateDone)

	if callErr != nil {
		t.Fatalf("screenshot call: %v", callErr)
	}
	// The laptop panel is 1536x960 logical at scale 1.25: 1920x1200 pixels, scaled to 1280 wide.
	if got.mime != "image/png" || got.width != 1280 || got.height != 800 {
		t.Errorf("image = %s %dx%d, want image/png 1280x800", got.mime, got.width, got.height)
	}
	if !strings.Contains(got.text, "1280x800") || !strings.Contains(got.text, "eDP-1") || !strings.Contains(got.text, "DP-7") {
		t.Errorf("screenshot text lacks the output inventory: %q", got.text)
	}
	c.wantOrder(
		ofKind(core.EvUserMessage),
		func(e core.Event) bool {
			return e.Kind == core.EvStepStarted && e.Step != nil && e.Step.Tool == "screenshot"
		},
		func(e core.Event) bool {
			return e.Kind == core.EvStepFinished && e.Step != nil && e.Step.Status == core.StepOK
		},
		func(e core.Event) bool { return e.Kind == core.EvAssistantDelta && e.Text == "I can " },
		func(e core.Event) bool { return e.Kind == core.EvAssistantDelta && e.Text == "see the screen" },
		func(e core.Event) bool { return e.Kind == core.EvAssistantMessage && e.Text == "I can see the screen" },
		ofKind(core.EvTurnDone),
		inState(core.StateDone),
	)
	st := h.status()
	if st["state"] != string(core.StateDone) {
		t.Errorf("ctl.status state = %v", st["state"])
	}
	if turns, _ := st["turns"].(float64); turns < 2 {
		t.Errorf("ctl.status turns = %v, want the request and the reply", st["turns"])
	}
}

// ---- voice ----

func TestVoiceTalkPartialsAndStop(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("Opening it")})
	h.voice.text = "open the browser"
	c := h.subscribe()

	h.mustCall("ctl.talk", map[string]string{"Action": "start"}, nil)
	c.untilState(core.StateListening)
	h.waitFor("dictation start", func() bool { return h.voice.last() != nil })
	d := h.voice.last()

	select {
	case d.partials <- hexapi.Partial{Stable: "open the", Tentative: "brow"}:
	case <-time.After(waitFor):
		t.Fatal("the controller stopped consuming partials")
	}
	p := c.untilKind(core.EvPartial)
	if p.Text != "open the" || p.Tentative != "brow" {
		t.Errorf("partial = %q + %q", p.Text, p.Tentative)
	}
	select {
	case d.levels <- hexapi.Level{RMSDB: -30, PeakDB: -20}:
	case <-time.After(waitFor):
		t.Fatal("the controller stopped consuming levels")
	}
	l := c.untilKind(core.EvLevel)
	if l.Level < 0 || l.Level > 1 || l.Level < 0.4 || l.Level > 0.6 {
		t.Errorf("level = %v, want about 0.5 for -30 dB", l.Level)
	}

	h.mustCall("ctl.talk", map[string]string{"Action": "stop"}, nil)
	c.untilState(core.StateTranscribing)
	um := c.untilKind(core.EvUserMessage)
	if um.Text != "open the browser" {
		t.Errorf("user message = %q", um.Text)
	}
	c.untilState(core.StateDone)
	c.wantOrder(inState(core.StateListening), ofKind(core.EvPartial), ofKind(core.EvLevel),
		inState(core.StateTranscribing), ofKind(core.EvUserMessage), ofKind(core.EvAssistantMessage),
		ofKind(core.EvTurnDone), inState(core.StateDone))
	if d.finished.Load() != 1 || d.cancelled.Load() != 0 {
		t.Errorf("dictation finished %d, cancelled %d; want 1, 0", d.finished.Load(), d.cancelled.Load())
	}
}

func TestVoiceTalkCancelDiscardsTheRecording(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("never")})
	c := h.subscribe()
	h.mustCall("ctl.talk", map[string]string{"Action": "start"}, nil)
	c.untilState(core.StateListening)
	h.waitFor("dictation start", func() bool { return h.voice.last() != nil })
	d := h.voice.last()
	h.mustCall("ctl.talk", map[string]string{"Action": "cancel"}, nil)
	c.untilState(core.StateIdle)
	h.waitFor("recording discarded", func() bool { return d.cancelled.Load() == 1 })
	if d.finished.Load() != 0 {
		t.Error("a cancelled recording was finished")
	}
	if s := h.claude.last(); s != nil {
		t.Error("Claude was started for a cancelled recording")
	}
}

// ---- targeted cancel ----

// clickScript takes a screenshot, then issues one click through the real proxy under a context the
// test can cancel, and reports the click's outcome.
func clickScript(h **harness, cancels chan<- context.CancelFunc, outcome chan<- error) claudeScript {
	return func(ctx context.Context, s *fakeSession, _ string, _ func(agent.Event)) error {
		proxy := mcp.NewIPCProxy((*h).client, s.opts.SessionCapability)
		if _, err := proxy.CallTool(ctx, mcp.CallParams{Name: "screenshot"}); err != nil {
			outcome <- err
			return err
		}
		callCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		cancels <- cancel
		_, err := proxy.CallTool(callCtx, mcp.CallParams{Name: "click", Arguments: json.RawMessage(`{"x":300,"y":200}`)})
		outcome <- err
		<-ctx.Done() // the turn stays open until the test cancels it
		return nil
	}
}

func TestTargetedCancelDeniesThePendingApproval(t *testing.T) {
	var h *harness
	cancels := make(chan context.CancelFunc, 1)
	outcome := make(chan error, 2)
	settings := core.DefaultSettings()
	settings.Approvals = core.ApproveEverything
	h = newHarness(t, harnessOpts{settings: &settings, script: clickScript(&h, cancels, outcome)})
	c := h.subscribe()
	h.ask("click the button")

	req := c.untilKind(core.EvApprovalRequested)
	if req.Approval == nil || h.ctl.Status().Pending == nil {
		t.Fatal("approval was requested but is not pending")
	}
	(<-cancels)() // the proxy sends tools.cancel; the handler's own context is untouched

	res := c.until("approval resolved", func(e core.Event) bool { return e.Kind == core.EvApprovalResolved })
	if res.Approval == nil || res.Approval.Outcome != core.ApprovalDenied {
		t.Errorf("approval resolution = %+v, want denied (not expired)", res.Approval)
	}
	select {
	case err := <-outcome:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("click call returned %v, want context.Canceled", err)
		}
	case <-time.After(waitFor):
		t.Fatal("click call never returned")
	}
	if h.ctl.Status().Pending != nil {
		t.Error("approval still pending after the targeted cancel")
	}
	if hasLine(h.input.Lines(), "click") {
		t.Errorf("a cancelled, unapproved click was injected: %v", h.input.Lines())
	}
	// The turn survives a targeted cancel; only the user's cancel ends it.
	if st := h.ctl.Status().State; !st.Busy() {
		t.Errorf("turn ended on a targeted cancel (state %s)", st)
	}
	h.mustCall("ctl.cancel", nil, nil)
	c.untilState(core.StateIdle)
}

func TestTargetedCancelStopsAPendingEffect(t *testing.T) {
	var h *harness
	cancels := make(chan context.CancelFunc, 1)
	outcome := make(chan error, 2)
	h = newHarness(t, harnessOpts{script: clickScript(&h, cancels, outcome)})
	c := h.subscribe()
	h.ask("click the button")

	// The click is prepared and its marker pulses ~300 ms before any input: cancel inside that gap.
	c.until("click step", func(e core.Event) bool {
		return e.Kind == core.EvStepStarted && e.Step != nil && e.Step.Tool == "click"
	})
	(<-cancels)()
	c.until("click step finished", func(e core.Event) bool {
		return e.Kind == core.EvStepFinished && e.Step != nil && e.Step.Tool == "click"
	})
	select {
	case err := <-outcome:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("click call returned %v, want context.Canceled", err)
		}
	case <-time.After(waitFor):
		t.Fatal("click call never returned")
	}
	time.Sleep(500 * time.Millisecond) // longer than the pulse delay: nothing may land late
	if hasLine(h.input.Lines(), "click") {
		t.Errorf("a cancelled click was injected: %v", h.input.Lines())
	}
	h.mustCall("ctl.cancel", nil, nil)
	c.untilState(core.StateIdle)
}

// ---- takeover watcher lifecycle ----

func TestWatcherFailureReportsClearlyRetriesAndDoesNotSpamHealth(t *testing.T) {
	const fault = "takeover: permission denied reading /dev/input (add your user to the 'input' group and log in again)"
	failing := takeover.Health{Alive: true, Fault: fault}
	startGate, recoverGate := make(chan struct{}), make(chan struct{})
	waitGate := func(ctx context.Context, g chan struct{}, report func(takeover.Health)) error {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-g:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				if report != nil {
					report(failing)
				}
			}
		}
	}
	w := newFakeWatcher()
	w.behave = func(n int, ctx context.Context, report func(takeover.Health)) error {
		switch n {
		case 1: // fails only once the test subscribed, so the fault can't be missed
			if err := waitGate(ctx, startGate, nil); err != nil {
				return err
			}
			report(failing)
			return takeover.ErrPermission
		case 2: // the retry still fails, as the real runner would, until the test has seen the fault
			if err := waitGate(ctx, recoverGate, report); err != nil {
				return err
			}
		}
		return w.healthy(ctx, func(takeover.Event) {}, report)
	}
	h := newHarness(t, harnessOpts{startUnhealthy: true, script: replyScript("ok"), mod: func(d *coreDeps, _ string) {
		d.Watcher = w
	}})
	c := h.subscribe()
	close(startGate)

	c.until("fault published", func(e core.Event) bool {
		return e.Kind == core.EvHealth && strings.Contains(e.Health.Takeover, "permission denied")
	})
	// The daemon stays available while takeover is down.
	if st := h.status(); st["state"] != string(core.StateIdle) {
		t.Errorf("state = %v", st["state"])
	}
	h.waitFor("the retry", func() bool { return w.runCount() >= 2 })
	time.Sleep(150 * time.Millisecond) // several re-reports of the unchanged fault
	close(recoverGate)
	c.until("recovery published", func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Takeover == "" })

	// Nothing else may have been published about takeover: exactly the fault, then the recovery.
	time.Sleep(150 * time.Millisecond)
	for drained := false; !drained; {
		select {
		case e := <-c.ch:
			c.seen = append(c.seen, e)
		default:
			drained = true
		}
	}
	var texts []string
	for _, e := range c.seen {
		if e.Kind == core.EvHealth {
			texts = append(texts, e.Health.Takeover)
		}
	}
	if len(texts) != 2 || texts[0] != fault || texts[1] != "" {
		t.Errorf("takeover health changes = %q, want [fault, recovery]", texts)
	}
}

func TestWatcherRetryBacksOff(t *testing.T) {
	w := newFakeWatcher()
	w.behave = func(int, context.Context, func(takeover.Health)) error { return errors.New("no devices") }
	h := newHarness(t, harnessOpts{startUnhealthy: true, script: replyScript("ok"), mod: func(d *coreDeps, _ string) {
		d.Watcher = w
		d.WatcherRetry = 50 * time.Millisecond // pauses 50, 100, 200, 400, ...
	}})
	time.Sleep(600 * time.Millisecond)
	n := w.runCount()
	if n < 2 || n > 5 {
		t.Errorf("watcher ran %d times in 600 ms, want a bounded backoff (2 to 5)", n)
	}
	if got := h.ctl.Status().Health.Takeover; !strings.Contains(got, "no devices") {
		t.Errorf("takeover health = %q, want the watcher's error", got)
	}
}

// The user allows Input Monitoring while fazai runs, so the pause must not grow meanwhile.
func TestWatcherKeepsAskingForAMissingPermission(t *testing.T) {
	w := newFakeWatcher()
	w.behave = func(int, context.Context, func(takeover.Health)) error {
		return fmt.Errorf("takeover: %w", takeover.ErrInputMonitoring)
	}
	newHarness(t, harnessOpts{startUnhealthy: true, script: replyScript("ok"), mod: func(d *coreDeps, _ string) {
		d.Watcher = w
		d.WatcherRetry = 20 * time.Millisecond // growing, the 8th run would come after 2.5 s
	}})
	for end := time.Now().Add(2 * time.Second); w.runCount() < 8; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("watcher ran %d times in 2 s", w.runCount())
		}
	}
}

func TestPhysicalInputPausesAndEscapeCancels(t *testing.T) {
	started := make(chan struct{})
	h := newHarness(t, harnessOpts{script: func(ctx context.Context, _ *fakeSession, _ string, _ func(agent.Event)) error {
		close(started)
		<-ctx.Done()
		return nil
	}})
	c := h.subscribe()
	h.ask("wait for me")
	<-started
	c.untilState(core.StateThinking)
	h.watcher.events <- takeover.Event{Kind: takeover.Key, At: time.Now()}
	c.untilState(core.StatePaused)
	h.watcher.events <- takeover.Event{Kind: takeover.Escape, At: time.Now()}
	c.untilState(core.StateIdle)
}

// ---- shutdown ----

func TestCloseStopsEverythingWhileTheDaemonContextIsLive(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("ok")})
	if h.watcher.active.Load() != 1 {
		t.Fatalf("watcher active = %d before Close", h.watcher.active.Load())
	}
	// The daemon context is still live: Close alone must end Run and the watcher.
	if err := h.core.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-h.runErr:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
		h.runErr <- nil // for the teardown
	case <-time.After(waitFor):
		t.Fatal("Run did not return after Close")
	}
	if n := h.watcher.active.Load(); n != 0 {
		t.Errorf("%d watcher run(s) alive after Close", n)
	}
	if err := h.core.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if err := h.core.Run(context.Background()); err != nil {
		t.Errorf("Run after Close = %v, want nil", err)
	}
	if err := h.call("tools.list", nil, nil); err != nil {
		t.Errorf("tools.list after Close: %v", err) // listing needs no capability
	}
	err := h.call("tools.call", mcp.CallParams{Name: "screenshot", Session: "x", RequestID: "r"}, nil)
	if err == nil {
		t.Error("tools.call succeeded after Close")
	}
}

func TestRunTwiceIsAnError(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("ok")})
	if err := h.core.Run(context.Background()); err == nil {
		t.Error("a second concurrent Run was accepted")
	}
}

func TestDaemonContextEndStopsRun(t *testing.T) {
	h := newHarness(t, harnessOpts{script: replyScript("ok")})
	h.cancel()
	select {
	case err := <-h.runErr:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
		h.runErr <- nil
	case <-time.After(waitFor):
		t.Fatal("Run did not return when the daemon context ended")
	}
	h.waitFor("watcher stopped", func() bool { return h.watcher.active.Load() == 0 })
}

func TestCloseMidTurnReapsTheClaudeSession(t *testing.T) {
	entered := make(chan struct{})
	h := newHarness(t, harnessOpts{script: func(ctx context.Context, _ *fakeSession, _ string, _ func(agent.Event)) error {
		close(entered)
		<-ctx.Done()
		return nil
	}})
	h.ask("take your time")
	<-entered
	s := h.claude.last()
	h.closeNow()
	if s.closes.Load() == 0 {
		t.Error("the Claude session was not closed on shutdown")
	}
	select {
	case <-s.Done():
	default:
		t.Error("the Claude session is still running after shutdown")
	}
	if !hasLine(h.input.Lines(), "release-all") {
		t.Logf("input log after shutdown: %v", h.input.Lines()) // informational: controller-owned
	}
}
