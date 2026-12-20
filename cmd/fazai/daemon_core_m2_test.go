package main

// M2.5 integration: the full 22-tool registry through the real daemon wiring (buildCore, the tools.*
// IPC methods, the real controller) over fakes only. Accessibility is desktop/fake.A11y, every
// process the tools would start goes to a recording Runner (nothing is ever spawned), the overlay
// is a recorder and the takeover watcher is the harness fake. The M1 tests in daemon_core_*_test.go
// cover screenshots, pointer input and the IPC capability checks; these cover what M2 added.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// ---- recording fakes ----

// recRunner is the tools.Runner the daemon is given instead of os/exec: it records the exact Cmd of
// every run and never starts anything.
type recRunner struct {
	mu    sync.Mutex
	cmds  []tools.Cmd
	block bool
	reply func(tools.Cmd) tools.CmdResult

	started chan struct{} // one value per Run, dropped when nobody listens
	ended   chan error    // the ctx error of a blocked Run that was stopped
}

func newRecRunner() *recRunner {
	return &recRunner{started: make(chan struct{}, 16), ended: make(chan error, 16)}
}

func (r *recRunner) Run(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
	r.mu.Lock()
	r.cmds = append(r.cmds, c)
	block, reply := r.block, r.reply
	r.mu.Unlock()
	select {
	case r.started <- struct{}{}:
	default:
	}
	if block {
		<-ctx.Done()
		select {
		case r.ended <- ctx.Err():
		default:
		}
		return tools.CmdResult{ExitCode: -1}, ctx.Err()
	}
	if reply != nil {
		return reply(c), nil
	}
	return tools.CmdResult{}, nil
}

func (r *recRunner) setBlock(v bool) {
	r.mu.Lock()
	r.block = v
	r.mu.Unlock()
}

func (r *recRunner) setReply(f func(tools.Cmd) tools.CmdResult) {
	r.mu.Lock()
	r.reply = f
	r.mu.Unlock()
}

func (r *recRunner) runs() []tools.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]tools.Cmd(nil), r.cmds...)
}

// recOverlay records what the tools and the controller draw.
type recOverlay struct {
	mu     sync.Mutex
	anns   []core.Annotation
	clears []string
	pulses []string
	hides  int
}

func (o *recOverlay) Annotate(a core.Annotation) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.anns = append(o.anns, a)
	return fmt.Sprintf("ann-%d", len(o.anns))
}

func (o *recOverlay) ClearAnnotations(id string) {
	o.mu.Lock()
	o.clears = append(o.clears, id)
	o.mu.Unlock()
}

func (o *recOverlay) Pulse(p desktop.Point, k core.PulseKind) {
	o.mu.Lock()
	o.pulses = append(o.pulses, fmt.Sprintf("%g,%g %s", p.X, p.Y, k))
	o.mu.Unlock()
}

func (o *recOverlay) HideForCapture(_ context.Context, fn func() error) error {
	o.mu.Lock()
	o.hides++
	o.mu.Unlock()
	return fn()
}

func (o *recOverlay) annotations() []core.Annotation {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]core.Annotation(nil), o.anns...)
}

func (o *recOverlay) cleared() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.clears...)
}

func (o *recOverlay) pulseList() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.pulses...)
}

func (o *recOverlay) hideCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hides
}

// ---- the M2 harness ----

// toolOut is one tools.call outcome as the fake model sees it.
type toolOut struct {
	res mcp.CallResult
	err error
}

func (o toolOut) text() string {
	var b strings.Builder
	for _, c := range o.res.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	if o.err != nil {
		b.WriteString(o.err.Error())
	}
	return b.String()
}

func (o toolOut) failed() bool { return o.err != nil || o.res.IsError }

// callFn calls one tool through the real IPC proxy under ctx. args is the JSON object, or "".
type callFn func(ctx context.Context, name, args string) toolOut

// stepsFn is the fake model's turn: the tool calls it makes, in order.
type stepsFn func(ctx context.Context, call callFn)

type m2 struct {
	*harness
	a11y *fakedesk.A11y
	run  *recRunner
	ov   *recOverlay
}

type m2Opts struct {
	settings       *core.Settings
	tune           func(d *coreDeps)
	startUnhealthy bool
}

// m2Env is the environment the daemon would hand to a command: the runner must see it filtered.
func m2Env() []string {
	return []string{"PATH=/usr/bin", "HOME=/home/fake", "LANG=C", "ANTHROPIC_API_KEY=sk-test", "FAZAI_MCP_SESSION=cap"}
}

func newM2(t *testing.T, o m2Opts, steps stepsFn) *m2 {
	t.Helper()
	m := &m2{a11y: &fakedesk.A11y{}, run: newRecRunner(), ov: &recOverlay{}}
	script := func(ctx context.Context, s *fakeSession, _ string, fn func(agent.Event)) error {
		proxy := mcp.NewIPCProxy(m.client, s.opts.SessionCapability)
		call := func(ctx context.Context, name, args string) toolOut {
			p := mcp.CallParams{Name: name}
			if args != "" {
				p.Arguments = json.RawMessage(args)
			}
			res, err := proxy.CallTool(ctx, p)
			return toolOut{res: res, err: err}
		}
		if steps != nil {
			steps(ctx, call)
		}
		if ctx.Err() == nil {
			fn(agent.AssistantText{ID: "m1", Text: "done"})
		}
		return nil
	}
	m.harness = newHarness(t, harnessOpts{
		settings: o.settings, script: script, startUnhealthy: o.startUnhealthy,
		mod: func(d *coreDeps, _ string) {
			d.A11y = m.a11y
			d.Overlay = m.ov
			d.Exec = tools.Exec{Runner: m.run, Environ: m2Env, Dir: "/home/fake"}
			if o.tune != nil {
				o.tune(d)
			}
		},
	})
	return m
}

func recvOut(t *testing.T, ch <-chan toolOut) toolOut {
	t.Helper()
	select {
	case o := <-ch:
		return o
	case <-time.After(waitFor):
		t.Fatal("a tool call never returned")
		return toolOut{}
	}
}

func stepStarted(tool string) func(core.Event) bool {
	return func(e core.Event) bool {
		return e.Kind == core.EvStepStarted && e.Step != nil && e.Step.Tool == tool
	}
}

func approvalResolved(allowed bool) func(core.Event) bool {
	return func(e core.Event) bool {
		return e.Kind == core.EvApprovalResolved && e.Approval != nil && e.Approval.Allowed != nil && *e.Approval.Allowed == allowed
	}
}

func (c *collector) count(kind core.EventKind) int {
	n := 0
	for _, e := range c.seen {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func (c *collector) stepTools() []string {
	var out []string
	for _, e := range c.seen {
		if e.Kind == core.EvStepStarted && e.Step != nil {
			out = append(out, e.Step.Tool)
		}
	}
	return out
}

// ---- tool list ----

var m2ToolNames = []string{
	"screenshot", "click", "double_click", "right_click", "move", "drag", "scroll", "type_text",
	"press_keys", "windows", "focus_window", "elements", "click_element", "set_text", "launch_app",
	"open_url", "clipboard_get", "clipboard_set", "annotate", "clear_annotations", "wait", "run_command",
}

func TestM2ToolsListIsCompleteAndSchemasAreSound(t *testing.T) {
	m := newM2(t, m2Opts{}, nil)
	var res struct{ Tools []mcp.Tool }
	m.mustCall("tools.list", nil, &res)

	var names []string
	for _, tl := range res.Tools {
		names = append(names, tl.Name)
	}
	if !slices.Equal(names, m2ToolNames) {
		t.Fatalf("tools.list = %v\nwant       %v", names, m2ToolNames)
	}
	// What Claude is told it may call is exactly this list.
	var ctlNames []string
	for _, tl := range m.core.ctl.ListTools() {
		ctlNames = append(ctlNames, tl.Name)
	}
	if !slices.Equal(ctlNames, names) {
		t.Errorf("controller lists %v, tools.list lists %v", ctlNames, names)
	}

	required := map[string][]string{
		"screenshot": nil, "windows": nil, "elements": nil, "clipboard_get": nil, "clear_annotations": nil,
		"click": {"x", "y"}, "double_click": {"x", "y"}, "right_click": {"x", "y"},
		"type_text": {"text"}, "press_keys": {"keys"}, "focus_window": {"id"},
		"click_element": {"ref", "snapshot"}, "set_text": {"ref", "snapshot", "text"},
		"launch_app": {"app"}, "open_url": {"url"}, "clipboard_set": {"text"},
		"annotate": {"kind", "x", "y"}, "wait": {"seconds"}, "run_command": {"command"},
	}
	withMeta := []string{"click", "click_element", "set_text", "launch_app", "open_url", "clipboard_set", "run_command"}
	withoutMeta := []string{"screenshot", "windows", "elements", "clipboard_get", "wait"}
	for _, tl := range res.Tools {
		if strings.TrimSpace(tl.Description) == "" {
			t.Errorf("%s has no description", tl.Name)
		}
		var sc struct {
			Type       string                     `json:"type"`
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(tl.InputSchema, &sc); err != nil {
			t.Errorf("%s: schema is not JSON: %v", tl.Name, err)
			continue
		}
		if sc.Type != "object" {
			t.Errorf("%s: schema type = %q, want object", tl.Name, sc.Type)
		}
		if want, ok := required[tl.Name]; ok {
			got := slices.Clone(sc.Required)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("%s: required = %v, want %v", tl.Name, got, want)
			}
		}
		for _, p := range sc.Required {
			if _, ok := sc.Properties[p]; !ok {
				t.Errorf("%s: required %q is not a property", tl.Name, p)
			}
		}
		_, hasConsequential := sc.Properties["consequential"]
		_, hasDetail := sc.Properties["detail"]
		if slices.Contains(withMeta, tl.Name) && !(hasConsequential && hasDetail) {
			t.Errorf("%s: the consequential/detail flags are missing from its schema", tl.Name)
		}
		if slices.Contains(withoutMeta, tl.Name) && (hasConsequential || hasDetail) {
			t.Errorf("%s: a read-only tool must not take the consequential flag", tl.Name)
		}
	}
}

// Every acting tool goes through the controller's gate (Mutates or RequiresTakeover), only
// run_command carries the mandatory approval, and the consequential flag needs a detail.
func TestM2PreparedFlagsAcrossTheRegistry(t *testing.T) {
	posixOnly(t)
	reg, err := tools.New(tools.Dependencies{
		Screen: &fakedesk.Screen{}, Input: &fakedesk.Input{}, Windows: fakedesk.NewWindows(),
		A11y: &fakedesk.A11y{}, Overlay: core.NopOverlay{},
		Exec: tools.Exec{Runner: newRecRunner(), Environ: m2Env, Dir: "/home/fake"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	prepare := func(name, args string) (tools.Prepared, error) {
		var raw json.RawMessage
		if args != "" {
			raw = json.RawMessage(args)
		}
		return reg.Prepare(ctx, name, raw)
	}
	mustRun := func(name, args string) {
		t.Helper()
		p, err := prepare(name, args)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := p.Run(ctx); err != nil {
			t.Fatalf("%s run: %v", name, err)
		}
	}
	mustRun("screenshot", "")
	mustRun("elements", `{}`) // snap-1, for the element tools below

	for _, tc := range []struct{ name, args string }{
		{"screenshot", ""}, {"windows", ""}, {"elements", `{}`}, {"clipboard_get", ""}, {"wait", `{"seconds":0.1}`},
	} {
		p, err := prepare(tc.name, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if p.Mutates || p.MandatoryApproval || p.Consequential {
			t.Errorf("%s: a read-only tool is flagged %+v", tc.name, p)
		}
	}
	for _, tc := range []struct{ name, args string }{
		{"annotate", `{"kind":"label","x":10,"y":10,"text":"hi"}`}, {"clear_annotations", ""},
	} {
		p, err := prepare(tc.name, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !p.RequiresTakeover || p.Mutates || p.MandatoryApproval {
			t.Errorf("%s: want takeover-gated, non-mutating, no mandatory approval; got %+v", tc.name, p)
		}
	}
	for _, tc := range []struct{ name, args string }{
		{"click", `{"x":300,"y":200}`},
		{"type_text", `{"text":"x"}`},
		{"press_keys", `{"keys":["ctrl","l"]}`},
		{"focus_window", `{"id":"niri:2"}`},
		{"click_element", `{"snapshot":"snap-1","ref":2}`},
		{"set_text", `{"snapshot":"snap-1","ref":1,"text":"t"}`},
		{"launch_app", `{"app":"firefox"}`},
		{"open_url", `{"url":"https://example.com/"}`},
		{"clipboard_set", `{"text":"t"}`},
		{"run_command", `{"command":"true"}`},
	} {
		p, err := prepare(tc.name, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !p.Mutates || !p.RequiresTakeover {
			t.Errorf("%s: an acting tool must be gated: %+v", tc.name, p)
		}
		if p.MandatoryApproval != (tc.name == "run_command") {
			t.Errorf("%s: MandatoryApproval = %v", tc.name, p.MandatoryApproval)
		}
		if p.Consequential {
			t.Errorf("%s: consequential without the model declaring it", tc.name)
		}
		flagged := strings.TrimSuffix(tc.args, "}") + `,"consequential":true,"detail":"why"}`
		fp, err := prepare(tc.name, flagged)
		if err != nil {
			t.Fatalf("%s flagged: %v", tc.name, err)
		}
		if !fp.Consequential {
			t.Errorf("%s: the consequential flag was dropped", tc.name)
		}
		bare := strings.TrimSuffix(tc.args, "}") + `,"consequential":true}`
		if _, err := prepare(tc.name, bare); err == nil || !strings.Contains(err.Error(), "detail") {
			t.Errorf("%s: consequential without detail: err = %v, want a detail error", tc.name, err)
		}
	}
}

// ---- accessibility through the core ----

func TestM2AccessibilityToolsThroughTheCore(t *testing.T) {
	outs := make(chan toolOut, 16)
	m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "elements", `{}`)
		outs <- call(ctx, "set_text", `{"snapshot":"snap-1","ref":1,"text":"fazai"}`)
		outs <- call(ctx, "click_element", `{"snapshot":"snap-1","ref":2}`)
		outs <- call(ctx, "click_element", `{"snapshot":"snap-1","ref":1,"action":"focus"}`)
		outs <- call(ctx, "click_element", `{"snapshot":"snap-1","ref":3}`)
		outs <- call(ctx, "elements", `{"filter":"star"}`)
		outs <- call(ctx, "click_element", `{"snapshot":"snap-1","ref":2}`) // superseded by snap-2
	})
	c := m.subscribe()
	m.ask("star the repo")
	c.untilState(core.StateDone)

	var got []toolOut
	for i := 0; i < 7; i++ {
		got = append(got, recvOut(t, outs))
	}
	if got[0].failed() || !strings.Contains(got[0].text(), "Snapshot: snap-1") || !strings.Contains(got[0].text(), `name="Search"`) {
		t.Errorf("elements = %q", got[0].text())
	}
	for i := 1; i <= 4; i++ {
		if got[i].failed() {
			t.Errorf("call %d failed: %q", i, got[i].text())
		}
	}
	if got[5].failed() || !strings.Contains(got[5].text(), "Snapshot: snap-2") || strings.Contains(got[5].text(), `"Issues"`) {
		t.Errorf("filtered elements = %q", got[5].text())
	}
	if !got[6].failed() || !strings.Contains(got[6].text(), "stale") {
		t.Errorf("a ref from a superseded snapshot: %q, want a stale error", got[6].text())
	}

	wantLog := []string{`set 1 "fazai"`, "do 2 click", "do 1 focus", "do 3 jump"}
	if !slices.Equal(m.a11y.Log, wantLog) {
		t.Errorf("accessibility log = %q, want %q (nothing for the stale ref)", m.a11y.Log, wantLog)
	}
	// The stale call is refused before it becomes a step.
	if got, want := c.stepTools(), []string{"elements", "set_text", "click_element", "click_element", "click_element", "elements"}; !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	// The markers are at the element centres in desktop logical coordinates.
	pulses := m.ov.pulseList()
	for _, want := range []string{"550,36 type", "1145,246 click"} {
		if !slices.Contains(pulses, want) {
			t.Errorf("pulses = %q, missing %q", pulses, want)
		}
	}
}

func TestM2ConsequentialElementActionAsksAndDenyDoesNothing(t *testing.T) {
	outs := make(chan toolOut, 4)
	const args = `{"snapshot":"snap-1","ref":2,"consequential":true,"detail":"Stars the repo"}`
	m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "elements", `{}`)
		outs <- call(ctx, "click_element", args)
		outs <- call(ctx, "click_element", args)
	})
	c := m.subscribe()
	m.ask("star it")

	req := c.untilKind(core.EvApprovalRequested)
	if req.Approval == nil || !strings.Contains(req.Approval.Detail, "Stars the repo") || !strings.Contains(req.Approval.Detail, `action "click"`) {
		t.Fatalf("approval = %+v, want the action and the model's detail", req.Approval)
	}
	if len(m.a11y.Log) != 0 {
		t.Fatalf("acted before the answer: %q", m.a11y.Log)
	}
	m.mustCall("ctl.deny", nil, nil)
	c.until("denied", approvalResolved(false))

	c.untilKind(core.EvApprovalRequested) // the retry asks again: a denial is not remembered as consent
	if len(m.a11y.Log) != 0 {
		t.Fatalf("a denied action ran: %q", m.a11y.Log)
	}
	m.mustCall("ctl.approve", nil, nil)
	c.untilState(core.StateDone)

	recvOut(t, outs) // elements
	if o := recvOut(t, outs); !o.failed() {
		t.Errorf("the denied click reported success: %q", o.text())
	}
	if o := recvOut(t, outs); o.failed() {
		t.Errorf("the approved click failed: %q", o.text())
	}
	if want := []string{"do 2 click"}; !slices.Equal(m.a11y.Log, want) {
		t.Errorf("accessibility log = %q, want %q", m.a11y.Log, want)
	}
}

func TestM2ElementsWithoutABackendIsAPlainToolError(t *testing.T) {
	outs := make(chan toolOut, 2)
	m := newM2(t, m2Opts{tune: func(d *coreDeps) { d.A11y = nil }}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "elements", `{}`)
	})
	c := m.subscribe()
	m.ask("what is on screen")
	c.untilState(core.StateDone)
	o := recvOut(t, outs)
	if !o.failed() || !strings.Contains(o.text(), "accessibility is unavailable") {
		t.Errorf("elements without a backend = %q", o.text())
	}
}

// ---- run_command ----

func TestM2RunCommandAlwaysAsksAndRunsOnlyAfterAllow(t *testing.T) {
	posixOnly(t)
	for _, mode := range []core.ApprovalMode{core.ApproveNothing, core.ApproveConsequential, core.ApproveEverything} {
		t.Run(string(mode), func(t *testing.T) {
			s := core.DefaultSettings()
			s.Approvals = mode
			outs := make(chan toolOut, 2)
			m := newM2(t, m2Opts{settings: &s}, func(ctx context.Context, call callFn) {
				outs <- call(ctx, "run_command", `{"command":"echo hi"}`)
			})
			m.run.setReply(func(tools.Cmd) tools.CmdResult { return tools.CmdResult{Stdout: []byte("hi\n")} })
			c := m.subscribe()
			m.ask("say hi in a shell")

			req := c.untilKind(core.EvApprovalRequested)
			if req.Approval == nil {
				t.Fatal("approval requested without an approval")
			}
			if want := "echo hi\n(in /home/fake, stops after 30s)"; req.Approval.Detail != want {
				t.Errorf("approval detail = %q, want the exact command and directory %q", req.Approval.Detail, want)
			}
			if req.Approval.Title != "Run this command?" {
				t.Errorf("approval title = %q", req.Approval.Title)
			}
			if n := len(m.run.runs()); n != 0 {
				t.Fatalf("%d command(s) started before the answer", n)
			}
			m.mustCall("ctl.approve", nil, nil)
			c.untilState(core.StateDone)

			o := recvOut(t, outs)
			if o.failed() || !strings.Contains(o.text(), "Exit code 0.") || !strings.Contains(o.text(), "hi") {
				t.Errorf("result = %q", o.text())
			}
			runs := m.run.runs()
			if len(runs) != 1 {
				t.Fatalf("%d runs, want exactly 1: %+v", len(runs), runs)
			}
			cmd := runs[0]
			if want := []string{"/bin/sh", "-c", "echo hi"}; !slices.Equal(cmd.Argv, want) {
				t.Errorf("argv = %q, want %q", cmd.Argv, want)
			}
			if cmd.Dir != "/home/fake" || !cmd.ReapGroup || cmd.Detached || cmd.MaxOutput <= 0 {
				t.Errorf("cmd = %+v", cmd)
			}
			if !slices.Contains(cmd.Env, "HOME=/home/fake") {
				t.Errorf("env %q lacks HOME", cmd.Env)
			}
			for _, kv := range cmd.Env {
				if strings.Contains(kv, "ANTHROPIC") || strings.Contains(kv, "FAZAI") {
					t.Errorf("the command's environment leaks %q", kv)
				}
			}
			c.wantOrder(
				ofKind(core.EvApprovalRequested), approvalResolved(true), stepStarted("run_command"),
				func(e core.Event) bool {
					return e.Kind == core.EvStepFinished && e.Step != nil && e.Step.Tool == "run_command" && e.Step.Status == core.StepOK
				},
			)
		})
	}
}

func TestM2RunCommandDeniedExpiredOrCancelledNeverRuns(t *testing.T) {
	posixOnly(t)
	const cmdArgs = `{"command":"rm -rf ~/important"}`

	t.Run("deny", func(t *testing.T) {
		outs := make(chan toolOut, 2)
		m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) { outs <- call(ctx, "run_command", cmdArgs) })
		c := m.subscribe()
		m.ask("clean up")
		c.untilKind(core.EvApprovalRequested)
		m.mustCall("ctl.deny", nil, nil)
		c.until("denied", approvalResolved(false))
		c.untilState(core.StateDone)
		if o := recvOut(t, outs); !o.failed() {
			t.Errorf("a denied command reported success: %q", o.text())
		}
		if n := len(m.run.runs()); n != 0 {
			t.Errorf("a denied command ran %d time(s)", n)
		}
	})

	t.Run("expiry", func(t *testing.T) {
		outs := make(chan toolOut, 2)
		m := newM2(t, m2Opts{tune: func(d *coreDeps) { d.Timing.ApprovalTimeout = 200 * time.Millisecond }},
			func(ctx context.Context, call callFn) { outs <- call(ctx, "run_command", cmdArgs) })
		c := m.subscribe()
		m.ask("clean up")
		c.untilKind(core.EvApprovalRequested)
		res := c.until("expired", func(e core.Event) bool { return e.Kind == core.EvApprovalResolved })
		if res.Approval == nil || res.Approval.Allowed == nil || *res.Approval.Allowed || !res.Approval.Expired {
			t.Errorf("approval resolution = %+v, want denied and expired", res.Approval)
		}
		if o := recvOut(t, outs); !o.failed() {
			t.Errorf("an expired approval reported success: %q", o.text())
		}
		if n := len(m.run.runs()); n != 0 {
			t.Errorf("an expired command ran %d time(s)", n)
		}
	})

	t.Run("cancelled call", func(t *testing.T) {
		outs := make(chan toolOut, 2)
		cancels := make(chan context.CancelFunc, 1)
		m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
			cctx, cancel := context.WithCancel(ctx)
			defer cancel()
			cancels <- cancel
			outs <- call(cctx, "run_command", cmdArgs)
		})
		c := m.subscribe()
		m.ask("clean up")
		c.untilKind(core.EvApprovalRequested)
		(<-cancels)() // Claude withdraws the call: the proxy sends tools.cancel
		res := c.until("denied", func(e core.Event) bool { return e.Kind == core.EvApprovalResolved })
		if res.Approval == nil || res.Approval.Allowed == nil || *res.Approval.Allowed || res.Approval.Expired {
			t.Errorf("approval resolution = %+v, want denied, not expired", res.Approval)
		}
		if o := recvOut(t, outs); !errors.Is(o.err, context.Canceled) {
			t.Errorf("the withdrawn call returned %v, want context.Canceled", o.err)
		}
		if n := len(m.run.runs()); n != 0 {
			t.Errorf("a withdrawn command ran %d time(s)", n)
		}
	})
}

// ---- helper tools through the fake exec and overlay ----

func TestM2DesktopHelpersUseExactArgvAndNeverTheShell(t *testing.T) {
	posixOnly(t)
	outs := make(chan toolOut, 16)
	m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "launch_app", `{"app":"firefox.desktop"}`)
		outs <- call(ctx, "launch_app", `{"app":"x; rm -rf ~"}`)
		outs <- call(ctx, "open_url", `{"url":"https://example.com/a?b=1"}`)
		outs <- call(ctx, "open_url", `{"url":"file:///etc/passwd"}`)
		outs <- call(ctx, "clipboard_set", `{"text":"--hello"}`)
		outs <- call(ctx, "clipboard_get", ``)
		outs <- call(ctx, "wait", `{"seconds":0.1}`)
		outs <- call(ctx, "screenshot", ``)
		outs <- call(ctx, "annotate", `{"kind":"label","x":640,"y":400,"text":"here"}`)
		outs <- call(ctx, "annotate", `{"kind":"rect","x":100,"y":100,"width":200,"height":100,"ttl_seconds":5}`)
		outs <- call(ctx, "clear_annotations", `{"id":"ann-1"}`)
		outs <- call(ctx, "clear_annotations", ``)
	})
	m.run.setReply(func(c tools.Cmd) tools.CmdResult {
		if c.Argv[0] == "wl-paste" {
			return tools.CmdResult{Stdout: []byte("pasted")}
		}
		return tools.CmdResult{}
	})
	c := m.subscribe()
	m.ask("open things")
	c.untilState(core.StateDone)

	var got []toolOut
	for i := 0; i < 12; i++ {
		got = append(got, recvOut(t, outs))
	}
	for i, wantFail := range []bool{false, true, false, true, false, false, false, false, false, false, false, false} {
		if got[i].failed() != wantFail {
			t.Errorf("call %d: failed = %v, text %q", i, got[i].failed(), got[i].text())
		}
	}
	if !strings.Contains(got[0].text(), "Launched firefox.") {
		t.Errorf("launch_app = %q", got[0].text())
	}
	if !strings.Contains(got[5].text(), "pasted") || !strings.Contains(got[5].text(), "untrusted") {
		t.Errorf("clipboard_get = %q, want the text marked as untrusted data", got[5].text())
	}
	if !strings.Contains(got[6].text(), "Waited 0.1 s.") {
		t.Errorf("wait = %q", got[6].text())
	}

	// Four commands only: the invalid app and the file: URL never reached the runner.
	runs := m.run.runs()
	if len(runs) != 4 {
		t.Fatalf("%d commands started, want 4: %+v", len(runs), runs)
	}
	for i, want := range [][]string{
		{"gtk-launch", "firefox"},
		{"xdg-open", "https://example.com/a?b=1"},
		{"wl-copy", "--type", "text/plain;charset=utf-8"},
		{"wl-paste", "--no-newline", "--type", "text"},
	} {
		if !slices.Equal(runs[i].Argv, want) {
			t.Errorf("command %d argv = %q, want %q", i, runs[i].Argv, want)
		}
		if runs[i].Dir != "/home/fake" {
			t.Errorf("command %d dir = %q", i, runs[i].Dir)
		}
		for _, kv := range runs[i].Env {
			if strings.Contains(kv, "ANTHROPIC") || strings.Contains(kv, "FAZAI") {
				t.Errorf("command %d environment leaks %q", i, kv)
			}
		}
	}
	for i := 0; i < 3; i++ {
		if !runs[i].Detached {
			t.Errorf("command %d should be detached: %+v", i, runs[i])
		}
	}
	if string(runs[2].Stdin) != "--hello" {
		t.Errorf("wl-copy stdin = %q, want the text (never argv)", runs[2].Stdin)
	}

	// Annotations: screenshot pixels become desktop logical points (1280x800 image of a 1536x960 output).
	anns := m.ov.annotations()
	if len(anns) != 2 {
		t.Fatalf("%d annotations drawn, want 2: %+v", len(anns), anns)
	}
	if a := anns[0]; a.Kind != core.AnnLabel || a.Text != "here" || a.From != (desktop.Point{X: 768, Y: 480}) {
		t.Errorf("label = %+v", a)
	}
	wantRect := core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 120, Y: 120, W: 240, H: 120}, Color: "accent", TTL: 5 * time.Second}
	if anns[1] != wantRect {
		t.Errorf("rect = %+v, want %+v", anns[1], wantRect)
	}
	if !strings.Contains(got[8].text(), "id ann-1") {
		t.Errorf("annotate = %q", got[8].text())
	}
	cleared := m.ov.cleared()
	if !slices.Contains(cleared, "ann-1") || !slices.Contains(cleared, "") {
		t.Errorf("clears = %q, want the one id and clear-all", cleared)
	}
	if m.ov.hideCount() < 1 || m.screen.Shots != 1 {
		t.Errorf("hides = %d, shots = %d", m.ov.hideCount(), m.screen.Shots)
	}
}

func TestM2AnnotateHonoursTheOverlayOptOut(t *testing.T) {
	s := core.DefaultSettings()
	s.ShowOverlay = false
	outs := make(chan toolOut, 4)
	m := newM2(t, m2Opts{settings: &s}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "screenshot", ``)
		outs <- call(ctx, "annotate", `{"kind":"label","x":10,"y":10,"text":"here"}`)
	})
	c := m.subscribe()
	m.ask("point at it")
	c.untilState(core.StateDone)
	recvOut(t, outs)
	o := recvOut(t, outs)
	if o.failed() || !strings.Contains(o.text(), "turned off") {
		t.Errorf("annotate with the overlay off = %q", o.text())
	}
	if n := len(m.ov.annotations()); n != 0 {
		t.Errorf("%d annotation(s) drawn with the overlay off", n)
	}
}

// ---- takeover ----

func TestM2TakeoverPausesAWaitAndRefusesEveryLaterCall(t *testing.T) {
	outs := make(chan toolOut, 8)
	m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "wait", `{"seconds":30}`)
		outs <- call(ctx, "wait", `{"seconds":0.1}`)
		outs <- call(ctx, "run_command", `{"command":"echo late"}`)
		outs <- call(ctx, "clipboard_set", `{"text":"late"}`)
		<-ctx.Done() // the turn stays open until the user cancels it
	})
	c := m.subscribe()
	m.ask("wait a while")
	c.until("wait step", stepStarted("wait"))

	m.watcher.events <- takeover.Event{Kind: takeover.Key, At: time.Now()}
	c.untilState(core.StatePaused)

	for i := 0; i < 4; i++ {
		o := recvOut(t, outs)
		if !o.res.IsError || !strings.Contains(o.text(), orchestrator.PausedText) {
			t.Errorf("call %d = %q (err %v), want the paused text", i, o.text(), o.err)
		}
	}
	m.waitFor("input released", func() bool { return hasLine(m.input.Lines(), "release-all") })
	m.waitFor("overlay cleared", func() bool { return slices.Contains(m.ov.cleared(), "") })
	if n := c.count(core.EvApprovalRequested); n != 0 {
		t.Errorf("a paused turn asked for %d approval(s)", n)
	}

	m.watcher.events <- takeover.Event{Kind: takeover.Escape, At: time.Now()}
	c.untilState(core.StateIdle)
	time.Sleep(200 * time.Millisecond) // nothing may be replayed after the cancel
	if n := len(m.run.runs()); n != 0 {
		t.Errorf("%d command(s) ran while paused or after the cancel", n)
	}
}

func TestM2TakeoverStopsARunningCommandWithoutReplay(t *testing.T) {
	posixOnly(t)
	outs := make(chan toolOut, 4)
	m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "run_command", `{"command":"sleep 60"}`)
		outs <- call(ctx, "run_command", `{"command":"echo again"}`)
		<-ctx.Done()
	})
	m.run.setBlock(true)
	c := m.subscribe()
	m.ask("run the long job")
	c.untilKind(core.EvApprovalRequested)
	m.mustCall("ctl.approve", nil, nil)
	select {
	case <-m.run.started:
	case <-time.After(waitFor):
		t.Fatal("the approved command never started")
	}

	m.watcher.events <- takeover.Event{Kind: takeover.Click, At: time.Now()}
	c.untilState(core.StatePaused)

	first := recvOut(t, outs)
	if !first.res.IsError || !strings.Contains(first.text(), orchestrator.PausedText) {
		t.Errorf("the interrupted command = %q (err %v), want the paused text", first.text(), first.err)
	}
	select {
	case err := <-m.run.ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the command's context ended with %v, want cancellation", err)
		}
	case <-time.After(waitFor):
		t.Error("the running command was never stopped")
	}
	// The next call is refused at once: no new approval, no second run.
	second := recvOut(t, outs)
	if !second.res.IsError || !strings.Contains(second.text(), orchestrator.PausedText) {
		t.Errorf("the call after the pause = %q (err %v)", second.text(), second.err)
	}
	m.waitFor("input released", func() bool { return hasLine(m.input.Lines(), "release-all") })
	if n := len(m.run.runs()); n != 1 {
		t.Errorf("%d runs after the pause, want only the interrupted one", n)
	}
	if n := c.count(core.EvApprovalRequested); n != 1 {
		t.Errorf("%d approvals requested, want 1", n)
	}

	m.watcher.events <- takeover.Event{Kind: takeover.Escape, At: time.Now()}
	c.untilState(core.StateIdle)
	time.Sleep(200 * time.Millisecond)
	if n := len(m.run.runs()); n != 1 {
		t.Errorf("%d runs after the cancel, want 1 (no replay)", n)
	}
}

func TestM2EscapeWhileACommandAwaitsApprovalDeniesIt(t *testing.T) {
	posixOnly(t)
	outs := make(chan toolOut, 2)
	m := newM2(t, m2Opts{}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "run_command", `{"command":"echo hi"}`)
		<-ctx.Done()
	})
	c := m.subscribe()
	m.ask("run it")
	c.untilKind(core.EvApprovalRequested)

	m.watcher.events <- takeover.Event{Kind: takeover.Escape, At: time.Now()}
	c.until("denied", approvalResolved(false))
	c.untilState(core.StateIdle)
	if o := recvOut(t, outs); !o.failed() {
		t.Errorf("a command cancelled with Escape reported success: %q", o.text())
	}
	if m.ctl.Status().Pending != nil {
		t.Error("the approval is still pending after Escape")
	}
	if n := len(m.run.runs()); n != 0 {
		t.Errorf("the command ran %d time(s) after Escape", n)
	}
}

func TestM2UnhealthyTakeoverRefusesActingToolsButNotReaders(t *testing.T) {
	posixOnly(t)
	w := newFakeWatcher()
	w.behave = func(_ int, ctx context.Context, _ func(takeover.Health)) error {
		<-ctx.Done() // never reports: takeover detection stays down
		return ctx.Err()
	}
	outs := make(chan toolOut, 8)
	m := newM2(t, m2Opts{startUnhealthy: true, tune: func(d *coreDeps) { d.Watcher = w }}, func(ctx context.Context, call callFn) {
		outs <- call(ctx, "run_command", `{"command":"echo hi"}`)
		outs <- call(ctx, "clipboard_set", `{"text":"x"}`)
		outs <- call(ctx, "launch_app", `{"app":"firefox"}`)
		outs <- call(ctx, "elements", `{}`)
	})
	c := m.subscribe()
	m.ask("do things")
	c.untilState(core.StateDone)
	for _, name := range []string{"run_command", "clipboard_set", "launch_app"} {
		o := recvOut(t, outs)
		if !o.res.IsError || !strings.Contains(o.text(), "takeover detection isn't working") {
			t.Errorf("%s with takeover down = %q (err %v)", name, o.text(), o.err)
		}
	}
	if o := recvOut(t, outs); o.failed() {
		t.Errorf("a read-only tool was refused with takeover down: %q", o.text())
	}
	if n := c.count(core.EvApprovalRequested); n != 0 {
		t.Errorf("%d approval(s) asked for a call that can't run", n)
	}
	if n := len(m.run.runs()); n != 0 {
		t.Errorf("%d command(s) started with takeover down", n)
	}
}

// ---- construction and ownership ----

type closableA11y struct {
	*fakedesk.A11y
	closes   atomic.Int32
	closeErr error
}

func (a *closableA11y) Close() error { a.closes.Add(1); return a.closeErr }

func m2BaseDeps() coreDeps {
	return coreDeps{
		Settings: core.DefaultSettings(), Screen: &fakedesk.Screen{}, Input: &fakedesk.Input{},
		Windows: fakedesk.NewWindows(), Voice: (&fakeVoice{}).start,
		NewAgent: (&fakeClaude{}).New, Watcher: newFakeWatcher(),
	}
}

func TestBuildCoreOwnsAndClosesAClosableA11y(t *testing.T) {
	a := &closableA11y{A11y: &fakedesk.A11y{}}
	d := m2BaseDeps()
	d.A11y = a
	c, err := buildCore(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if n := a.closes.Load(); n != 0 {
		t.Fatalf("the backend was closed %d time(s) while the core is alive", n)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if n := a.closes.Load(); n != 1 {
		t.Errorf("the backend was closed %d time(s), want exactly once", n)
	}
}

func TestBuildCoreClosesA11yWhenConstructionFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*coreDeps)
	}{
		{"no watcher", func(d *coreDeps) { d.Watcher = nil }},
		{"invalid settings", func(d *coreDeps) { d.Settings.Approvals = "sometimes" }},
		{"no agent factory", func(d *coreDeps) { d.NewAgent = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &closableA11y{A11y: &fakedesk.A11y{}}
			d := m2BaseDeps()
			d.A11y = a
			tc.mod(&d)
			if _, err := buildCore(context.Background(), d); err == nil {
				t.Fatal("construction succeeded")
			}
			if n := a.closes.Load(); n != 1 {
				t.Errorf("the backend was closed %d time(s) after a failed build, want 1", n)
			}
		})
	}
}

// A cleanup failure after a failed build is reported next to the build error, not instead of it.
func TestBuildCoreReportsA11yCloseFailureWithTheBuildError(t *testing.T) {
	closeErr := errors.New("bus connection stuck")
	a := &closableA11y{A11y: &fakedesk.A11y{}, closeErr: closeErr}
	d := m2BaseDeps()
	d.A11y = a
	d.Watcher = nil
	_, err := buildCore(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "watcher") {
		t.Fatalf("err = %v, want the build error", err)
	}
	if !errors.Is(err, closeErr) || !strings.Contains(err.Error(), "closing accessibility after construction failure") {
		t.Errorf("err = %v, want the close failure joined with context", err)
	}
	if n := a.closes.Load(); n != 1 {
		t.Errorf("closed %d time(s), want 1", n)
	}
}

// Close reports a failing backend close and still closes it only once.
func TestCoreCloseReportsA11yCloseFailure(t *testing.T) {
	closeErr := errors.New("bus connection stuck")
	a := &closableA11y{A11y: &fakedesk.A11y{}, closeErr: closeErr}
	d := m2BaseDeps()
	d.A11y = a
	c, err := buildCore(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); !errors.Is(err, closeErr) {
		t.Errorf("Close = %v, want the backend's close error", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
	if n := a.closes.Load(); n != 1 {
		t.Errorf("closed %d time(s), want 1", n)
	}
}

func TestNewCoreOwnsALazyAtspiBackend(t *testing.T) {
	posixOnly(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	c, err := newCore(context.Background(), core.NopOverlay{}, daemonOptions{})
	if err != nil {
		t.Fatal(err)
	}
	dc, ok := c.(*daemonCore)
	if !ok || dc.a11y == nil {
		t.Fatalf("the production core has no accessibility backend to own: %T", c)
	}
	// Building and closing never dials the accessibility bus.
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// ---- a whole fake-Claude vertical flow with the new tool classes ----

var snapshotIDRe = regexp.MustCompile(`Snapshot: (\S+)`)

// m2Tour is the fake model's turn for "m2-tour": it grounds with a screenshot (a PNG the fake
// decodes in memory), draws a label, reads the accessibility tree, sets a field from that
// snapshot, runs a command that waits for the user's approval, and clears the drawing. It reports
// each outcome in the reply so the test can compare the whole flow.
func (fc *fakeClaudeProc) m2Tour() string {
	var parts []string
	status := func(o toolOutcome) string {
		switch {
		case o.isError:
			return "failed: " + o.text
		case o.mime != "":
			return fmt.Sprintf("saw %s %dx%d", o.mime, o.width, o.height)
		}
		return "ok"
	}
	step := func(name string, args map[string]any) toolOutcome {
		fc.emitToolUse(fmt.Sprintf("toolu_m2_%d", len(parts)), name, args)
		o := fc.callTool(name, args)
		parts = append(parts, name+"="+status(o))
		return o
	}
	step("screenshot", map[string]any{})
	step("annotate", map[string]any{"kind": "label", "x": 640, "y": 400, "text": "here"})
	el := step("elements", map[string]any{})
	if m := snapshotIDRe.FindStringSubmatch(el.text); m != nil {
		step("set_text", map[string]any{"snapshot": m[1], "ref": 1, "text": "vertical"})
	} else {
		parts = append(parts, "set_text=no snapshot id in "+el.text)
	}
	step("run_command", map[string]any{"command": "echo vertical"})
	step("clear_annotations", map[string]any{})
	return strings.Join(parts, "; ")
}

func TestM2VerticalToolTourWithFakeClaude(t *testing.T) {
	posixOnly(t)
	e := newFakeEnv(t, "")
	a11y, run, ov := &fakedesk.A11y{}, newRecRunner(), &recOverlay{}
	run.setReply(func(tools.Cmd) tools.CmdResult { return tools.CmdResult{Stdout: []byte("vertical\n")} })
	h := newHarness(t, harnessOpts{mod: func(d *coreDeps, sock string) {
		d.NewAgent = orchestrator.Claude
		d.Agent = agent.Options{
			Executable: e.claude, MCPExecutable: e.mcp, Socket: sock,
			InterruptTimeout: 2 * time.Second, ShutdownTimeout: 2 * time.Second,
		}
		d.A11y, d.Overlay = a11y, ov
		d.Exec = tools.Exec{Runner: run, Environ: m2Env, Dir: "/home/fake"}
	}})
	c := h.subscribe()
	h.ask("do the m2-tour")

	// The tour is one blocked call away from done: run_command waits for the user.
	req := c.untilKind(core.EvApprovalRequested)
	if req.Approval == nil || req.Approval.Detail != "echo vertical\n(in /home/fake, stops after 30s)" {
		t.Fatalf("approval = %+v", req.Approval)
	}
	if n := len(run.runs()); n != 0 {
		t.Fatalf("%d command(s) ran before the approval", n)
	}
	h.mustCall("ctl.approve", nil, nil)
	c.untilState(core.StateDone)

	want := "screenshot=saw image/png 1280x800; annotate=ok; elements=ok; set_text=ok; run_command=ok; clear_annotations=ok"
	if got := c.reply(); got != want {
		t.Errorf("reply = %q\nwant    %q", got, want)
	}
	if want := []string{`set 1 "vertical"`}; !slices.Equal(a11y.Log, want) {
		t.Errorf("accessibility log = %q, want %q", a11y.Log, want)
	}
	runs := run.runs()
	if len(runs) != 1 || !slices.Equal(runs[0].Argv, []string{"/bin/sh", "-c", "echo vertical"}) {
		t.Errorf("runs = %+v, want the one approved shell command", runs)
	}
	if anns := ov.annotations(); len(anns) != 1 || anns[0].Kind != core.AnnLabel || anns[0].From != (desktop.Point{X: 768, Y: 480}) {
		t.Errorf("annotations = %+v", anns)
	}
	if !slices.Contains(ov.cleared(), "") {
		t.Errorf("clears = %q, want clear-all from clear_annotations", ov.cleared())
	}
	if h.screen.Shots != 1 {
		t.Errorf("screen captured %d times, want 1", h.screen.Shots)
	}
	if got, want := c.stepTools(), []string{"screenshot", "annotate", "elements", "set_text", "run_command", "clear_annotations"}; !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v", got, want)
	}
	h.closeNow()
	e.wantGone(t)
}
