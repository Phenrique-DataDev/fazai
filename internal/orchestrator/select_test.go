package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

func dispatchFailureOptions(kind core.AgentKind, executable string) agent.Options {
	return agent.Options{
		Kind:              kind,
		Executable:        executable,
		Socket:            "/run/fazai-dispatch.sock",
		SessionCapability: "dispatch-capability",
		Model:             "provider/vision-model",
		Effort:            "high",
		KnownTools:        []string{"screenshot", "click"},
	}
}

func TestStartAgentDispatchPassesSelectionOptionsToConstructor(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex, core.AgentOpenCode} {
		if refused := agent.OpenCodeUnsupported(); refused != nil && kind == core.AgentOpenCode {
			// Refused before any option is looked at: macOS.
			sess, err := StartAgent(context.Background(), dispatchFailureOptions(kind, "/missing"))
			if sess != nil || !errors.Is(err, refused) {
				t.Errorf("StartAgent = %v, %v; want %v", sess, err, refused)
			}
			continue
		}
		t.Run(string(kind)+"/model", func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "missing-model-"+string(kind))
			opts := dispatchFailureOptions(kind, executable)
			opts.Model = "bad model"
			sess, err := StartAgent(context.Background(), opts)
			if sess != nil {
				t.Fatalf("session = %T; constructor failure returned a typed nil or process", sess)
			}
			want := `agent: invalid model "bad model"`
			if kind == core.AgentOpenCode {
				want = "agent: invalid OpenCode model reference"
			}
			if err == nil || err.Error() != want || strings.Contains(err.Error(), executable) {
				t.Fatalf("err = %v, want constructor validation of the passed model before executable lookup %q", err, want)
			}
		})
		t.Run(string(kind)+"/effort", func(t *testing.T) {
			executable := filepath.Join(t.TempDir(), "missing-effort-"+string(kind))
			opts := dispatchFailureOptions(kind, executable)
			opts.Effort = "turbo"
			sess, err := StartAgent(context.Background(), opts)
			if sess != nil {
				t.Fatalf("session = %T; constructor failure returned a typed nil or process", sess)
			}
			if err == nil || !strings.Contains(err.Error(), `invalid effort "turbo"`) || strings.Contains(err.Error(), executable) {
				t.Fatalf("err = %v, want constructor validation of the passed effort before executable lookup", err)
			}
		})
	}
}

func TestStartAgentDispatchPassesKnownToolsToOpenCode(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "missing-opencode-inventory")
	opts := dispatchFailureOptions(core.AgentOpenCode, executable)
	opts.KnownTools = []string{"bad name"}
	sess, err := StartAgent(context.Background(), opts)
	if sess != nil {
		t.Fatalf("session = %T; constructor failure returned a typed nil or process", sess)
	}
	want := "agent: OpenCode local fazai tool inventory has an unsafe name"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want OpenCode KnownTools validation %q", err, want)
	}
}

func TestStartAgentRejectsUnknownKind(t *testing.T) {
	sess, err := StartAgent(context.Background(), agent.Options{Kind: "bogus"})
	if sess != nil {
		t.Fatalf("session = %T; unknown kind returned a typed nil or process", sess)
	}
	if err == nil || !strings.Contains(err.Error(), `agent "bogus" is not supported`) {
		t.Fatalf("unknown agent err = %v", err)
	}
}

func TestSessionOptionsCarrySelectionAndBrowserSuffix(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) {
		s.Agent = core.AgentClaude
		s.Model = "sonnet"
		s.Effort = "high"
	}))
	a := h.runTurn(nil, "one", "first")
	if a.opts.Kind != core.AgentClaude || a.opts.Model != "sonnet" || a.opts.Effort != "high" {
		t.Fatalf("selection opts kind %q model %q effort %q", a.opts.Kind, a.opts.Model, a.opts.Effort)
	}
	if a.opts.PromptSuffix != tools.BrowserGuidance(false) {
		t.Fatalf("prompt suffix = %q, want BrowserGuidance(false) verbatim %q", a.opts.PromptSuffix, tools.BrowserGuidance(false))
	}
}

func TestEmptyAndClaudeAliasesShareWarmSession(t *testing.T) {
	h := newHarness(t)
	a := h.runTurn(nil, "one", "first")
	if a.opts.Kind != core.AgentClaude {
		t.Fatalf("empty agent normalized to %q", a.opts.Kind)
	}
	set := h.c.Settings()
	set.Agent = core.AgentClaude
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.runTurn(a, "two", "second")
	h.noAgent()
}

func TestAgentSwitchStartsNewSessionWithContinuity(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != nil || r.res.IsError {
		t.Fatalf("screenshot %+v", r)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	set := h.c.Settings()
	set.Agent = core.AgentCodex
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.c.Submit("two")
	b := h.nextAgent()
	if b == a || b.opts.Kind != core.AgentCodex || b.opts.SessionCapability == a.opts.SessionCapability {
		t.Fatalf("replacement kind %q same process %v capability reused %v", b.opts.Kind, b == a, b.opts.SessionCapability == a.opts.SessionCapability)
	}
	var cont []string
	for _, e := range b.opts.Continuity {
		cont = append(cont, string(e.Role)+":"+e.Text)
	}
	want := "user:one|step:Doing screenshot (ok): exact screenshot detail|assistant:first"
	if strings.Join(cont, "|") != want {
		t.Fatalf("continuity\n got %s\nwant %s", strings.Join(cont, "|"), want)
	}
	if r := h.result(h.call(a, "replay", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("old capability after agent switch: %+v", r)
	}
	eventually(t, "old process closed", func() bool { return a.closes.Load() > 0 })
	ft2 := h.nextTurn(b)
	if ft2.text != "two" {
		t.Fatalf("turn %q", ft2.text)
	}
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestProcessLossReplacementContinuityAndNoReplay(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if r := h.result(h.call(a, "r1", "click")); r.err != nil || r.res.IsError {
		t.Fatalf("click %+v", r)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	_ = a.Close() // the process is gone before the next turn

	h.c.Submit("two")
	b := h.nextAgent()
	if b == a || b.opts.SessionCapability == a.opts.SessionCapability {
		t.Fatal("the dead process or its capability was reused")
	}
	var cont []string
	for _, e := range b.opts.Continuity {
		cont = append(cont, string(e.Role)+":"+e.Text)
	}
	want := "user:one|step:Doing click (ok): exact click detail|assistant:first"
	if strings.Join(cont, "|") != want {
		t.Fatalf("continuity\n got %s\nwant %s", strings.Join(cont, "|"), want)
	}
	if r := h.result(h.call(a, "r1", "click")); r.err != ErrUnauthorized {
		t.Fatalf("replayed effected tool call: %+v", r)
	}
	h.wantEffects("click")
	ft2 := h.nextTurn(b)
	if ft2.text != "two" {
		t.Fatalf("turn %q", ft2.text)
	}
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestProcessLossAfterEffectDoesNotReplayTool(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if r := h.result(h.call(a, "r1", "click")); r.err != nil || r.res.IsError {
		t.Fatalf("click %+v", r)
	}
	_ = a.Close() // the process is lost after a successful mutating click
	evs := h.untilState(core.StateError)
	if evs[len(evs)-2].Text != "Claude stopped unexpectedly" {
		t.Fatalf("events %s", seq(evs))
	}
	h.turnReturned(ft)
	h.wantEffects("click")
	h.noAgent() // no automatic retry of a request that already acted

	h.c.Submit("two")
	b := h.nextAgent()
	if b == a || b.opts.SessionCapability == a.opts.SessionCapability {
		t.Fatal("the dead process or its capability was reused")
	}
	var cont []string
	for _, e := range b.opts.Continuity {
		cont = append(cont, string(e.Role)+":"+e.Text)
	}
	want := "user:one|step:Doing click (ok): exact click detail"
	if strings.Join(cont, "|") != want {
		t.Fatalf("continuity\n got %s\nwant %s", strings.Join(cont, "|"), want)
	}
	if r := h.result(h.call(a, "r1", "click")); r.err != ErrUnauthorized {
		t.Fatalf("replayed effected tool call: %+v", r)
	}
	h.wantEffects("click")
	ft2 := h.nextTurn(b)
	if ft2.text != "two" {
		t.Fatalf("turn %q", ft2.text)
	}
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestUnauthorizedErrorIsBackendNeutral(t *testing.T) {
	want := "tool call is not authorized for the current agent session"
	if ErrUnauthorized.Error() != want {
		t.Fatalf("ErrUnauthorized = %q, want %q", ErrUnauthorized, want)
	}
}

func TestAgentErrTextNamesSelectedAgent(t *testing.T) {
	turnErr := &agent.TurnError{Subtype: "error", Message: "rate limited"}
	for kind, want := range map[core.AgentKind]string{
		core.AgentClaude:   "Claude failed: rate limited",
		core.AgentCodex:    "codex failed: rate limited",
		core.AgentOpenCode: "opencode failed: rate limited",
	} {
		if got := agentErrText(kind, turnErr); got != want {
			t.Errorf("%s turn error = %q, want %q", kind, got, want)
		}
		closeWant := string(kind) + " stopped unexpectedly"
		if kind == core.AgentClaude {
			closeWant = "Claude stopped unexpectedly"
		}
		if got := agentErrText(kind, agent.ErrClosed); got != closeWant {
			t.Errorf("%s close error = %q, want %q", kind, got, closeWant)
		}
	}
}

func TestStartErrorNamesSelectedAgent(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentCodex, core.AgentOpenCode} {
		t.Run(string(kind), func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Agent = kind }))
			h.agentErr = errBoom
			h.c.Submit("one")
			ev := h.untilKind(core.EvError)
			want := "Couldn't start " + string(kind) + ": boom"
			if ev.Text != want {
				t.Fatalf("error %q, want %q", ev.Text, want)
			}
		})
	}
}

func TestStartErrorNamesAttemptedKindWhenSettingsChangeDuringStart(t *testing.T) {
	started := make(chan core.AgentKind, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseFactory := func() { releaseOnce.Do(func() { close(release) }) }
	h := newHarness(t,
		withSettings(func(s *core.Settings) { s.Agent = core.AgentCodex }),
		withDeps(func(d *Dependencies) {
			d.NewAgent = func(_ context.Context, o agent.Options) (AgentSession, error) {
				select {
				case started <- o.Kind:
				default:
				}
				<-release
				return nil, errBoom
			}
		}),
	)
	t.Cleanup(releaseFactory)
	h.c.Submit("one")
	select {
	case kind := <-started:
		if kind != core.AgentCodex {
			t.Fatalf("attempted kind %q", kind)
		}
	case <-time.After(waitFor):
		t.Fatal("agent factory did not start")
	}
	set := h.c.Settings()
	set.Agent = core.AgentClaude
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	releaseFactory()
	ev := h.untilKind(core.EvError)
	want := "Couldn't start codex: boom"
	if ev.Text != want {
		t.Fatalf("error %q, want attempted kind in %q", ev.Text, want)
	}
}
