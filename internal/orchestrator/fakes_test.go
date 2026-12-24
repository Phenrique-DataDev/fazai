package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const waitFor = 3 * time.Second

// ---- fake Claude session ----

type fakeAgent struct {
	opts     agent.Options
	turns    chan *fakeTurn
	done     chan struct{}
	once     sync.Once
	inited   atomic.Bool
	closes   atomic.Int32
	noInit   bool
	tools    []string      // reported at init; default one fazai tool
	hold     chan struct{} // when set, a cancelled Turn returns only after it is closed
	closeErr error         // returned by Close
}

type fakeRes struct {
	res agent.Result
	err error
}

type fakeTurn struct {
	text string
	ctx  context.Context
	ev   chan agent.Event
	ack  chan struct{}
	res  chan fakeRes
	out  chan struct{} // closed when Turn returned
	fn   func(agent.Event)
}

func (a *fakeAgent) Turn(ctx context.Context, text string, fn func(agent.Event)) (agent.Result, error) {
	if !a.noInit && a.inited.CompareAndSwap(false, true) {
		names := a.tools
		if names == nil {
			if a.opts.Kind == core.AgentClaude {
				names = []string{"mcp__fazai__click"}
			} else if a.opts.Kind == core.AgentOpenCode && len(a.opts.KnownTools) > 0 {
				names = canonicalToolNames(a.opts.KnownTools)
			} else {
				names = fakeCanonicalInventory()
			}
		}
		in := agent.Init{Tools: names}
		if a.opts.Kind != core.AgentClaude {
			in.Capabilities = []string{"fazai"}
		}
		if err := a.opts.OnInit(in); err != nil {
			_ = a.Close()
			return agent.Result{}, agent.ErrClosed
		}
	}
	ft := &fakeTurn{text: text, ctx: ctx, ev: make(chan agent.Event), ack: make(chan struct{}),
		res: make(chan fakeRes, 1), out: make(chan struct{}), fn: fn}
	defer close(ft.out)
	a.turns <- ft
	for {
		select {
		case e := <-ft.ev:
			fn(e)
			ft.ack <- struct{}{}
		case r := <-ft.res:
			return r.res, r.err
		case <-ctx.Done():
			if a.hold != nil {
				<-a.hold
			}
			return agent.Result{Cancelled: true}, nil
		case <-a.done:
			return agent.Result{}, agent.ErrClosed
		}
	}
}

func (a *fakeAgent) Done() <-chan struct{} { return a.done }
func (a *fakeAgent) Spent() bool {
	select {
	case <-a.done:
		return true
	default:
		return false
	}
}
func (a *fakeAgent) Close() error {
	a.closes.Add(1)
	a.once.Do(func() { close(a.done) })
	return a.closeErr
}

// ---- fake tools registry ----

var fakeToolNames = []string{"screenshot", "click", "send", "command"}

func fakeCanonicalInventory() []string {
	return canonicalToolNames(fakeToolNames)
}

func canonicalToolNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, canonicalToolPrefix+name)
	}
	return out
}

type toolSpec struct {
	mutates, consequential, mandatory bool
	block                             chan struct{} // Run waits for it (or ctx)
	ignoreCtx                         bool          // Run waits for block even when cancelled
	err                               error
	res                               *mcp.CallResult // returned instead of "<name> ok" (an IsError result, say)
	draw                              func()          // called once Run got past block, cancelled or not (a late annotation)
	stopErr                           error           // returned instead of ctx.Err() when cancelled while blocked
}

type fakeTools struct {
	mu         sync.Mutex
	specs      map[string]*toolSpec
	inventory  []string // nil uses fakeToolNames; non-nil is the exact List inventory
	effects    []string
	resets     int
	runs       chan string
	prepGate   chan struct{} // when set, Prepare waits for it
	prepIgnore bool          // ...even when cancelled
	preps      chan string
}

func newFakeTools() *fakeTools {
	return &fakeTools{
		runs:  make(chan string, 64),
		preps: make(chan string, 64),
		specs: map[string]*toolSpec{
			"screenshot": {},
			"click":      {mutates: true},
			"send":       {mutates: true, consequential: true},
			"command":    {mutates: true, mandatory: true},
		},
	}
}

func (f *fakeTools) spec(name string) *toolSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.specs[name]
}

func (f *fakeTools) setBlock(name string, ch chan struct{}, ignoreCtx bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[name].block = ch
	f.specs[name].ignoreCtx = ignoreCtx
}

func (f *fakeTools) setErr(name string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[name].err = err
}

func (f *fakeTools) setResult(name string, r *mcp.CallResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[name].res = r
}

func (f *fakeTools) setStopErr(name string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[name].stopErr = err
}

func (f *fakeTools) setDraw(name string, fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[name].draw = fn
}

func (f *fakeTools) setInventory(names ...string) {
	f.mu.Lock()
	f.inventory = append([]string{}, names...)
	f.mu.Unlock()
}

func (f *fakeTools) List() []mcp.Tool {
	f.mu.Lock()
	var names []string
	if f.inventory == nil {
		names = fakeToolNames
	} else {
		names = make([]string, len(f.inventory))
		copy(names, f.inventory)
	}
	f.mu.Unlock()
	out := make([]mcp.Tool, 0, len(names))
	for _, name := range names {
		out = append(out, mcp.Tool{Name: name, Description: name, InputSchema: json.RawMessage(`{"type":"object"}`)})
	}
	return out
}

func (f *fakeTools) Reset() {
	f.mu.Lock()
	f.resets++
	f.mu.Unlock()
}

func (f *fakeTools) resetCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.resets
}

func (f *fakeTools) effectList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.effects...)
}

func (f *fakeTools) Prepare(ctx context.Context, name string, _ json.RawMessage) (tools.Prepared, error) {
	sp := f.spec(name)
	if sp == nil {
		return tools.Prepared{}, fmt.Errorf("tools: unknown tool %q", name)
	}
	select {
	case f.preps <- name:
	default:
	}
	f.mu.Lock()
	gate, ignore := f.prepGate, f.prepIgnore
	f.mu.Unlock()
	if gate != nil && ignore {
		<-gate
	} else if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return tools.Prepared{}, ctx.Err()
		}
	}
	f.mu.Lock()
	block, runErr, ignore, runRes, draw, stopErr := sp.block, sp.err, sp.ignoreCtx, sp.res, sp.draw, sp.stopErr
	f.mu.Unlock()
	step := core.Step{Tool: name, Title: "Doing " + name, Detail: "exact " + name + " detail", Target: &desktop.Point{X: 10, Y: 20}}
	return tools.Prepared{
		Step: step, Mutates: sp.mutates, Consequential: sp.consequential,
		MandatoryApproval: sp.mandatory, RequiresTakeover: sp.mutates, Trace: name + " trace",
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			select {
			case f.runs <- name:
			default:
			}
			if block != nil && ignore {
				<-block // a noncooperative desktop call
			} else if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					if stopErr != nil {
						return mcp.CallResult{}, stopErr
					}
					return mcp.CallResult{}, ctx.Err()
				}
			}
			if draw != nil {
				draw()
			}
			if err := ctx.Err(); err != nil && !ignore {
				return mcp.CallResult{}, err
			}
			f.mu.Lock()
			f.effects = append(f.effects, name)
			f.mu.Unlock()
			if runErr != nil {
				return mcp.CallResult{}, runErr
			}
			if runRes != nil {
				return *runRes, nil
			}
			return mcp.CallResult{Content: []mcp.Content{{Type: "text", Text: name + " ok"}}}, nil
		},
	}, nil
}

// ---- fake input and overlay ----

type fakeInput struct {
	mu       sync.Mutex
	releases int
	err      error
	hold     bool               // each ReleaseAll waits for its own gate
	gates    chan chan struct{} // the gates of held ReleaseAll calls, in call order
	unblock  chan struct{}      // closed at cleanup: frees every held ReleaseAll
}

func (f *fakeInput) ReleaseAll(ctx context.Context) error {
	f.mu.Lock()
	f.releases++
	err, hold := f.err, f.hold
	f.mu.Unlock()
	if hold {
		g := make(chan struct{})
		f.gates <- g
		select {
		case <-g:
		case <-f.unblock:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeInput) setHold(v bool) {
	f.mu.Lock()
	f.hold = v
	f.mu.Unlock()
}

// holdReleases makes every ReleaseAll wait for its gate until the test ends. The cleanup runs
// before the harness's Close (cleanups run last-in first-out), so Close's own release and any
// gate a failed test left closed never block shutdown.
func (h *harness) holdReleases() {
	h.input.setHold(true)
	h.t.Cleanup(func() {
		h.input.setHold(false)
		close(h.input.unblock)
	})
}

func (f *fakeInput) nextGate(t *testing.T) chan struct{} {
	t.Helper()
	select {
	case g := <-f.gates:
		return g
	case <-time.After(waitFor):
		t.Fatal("no ReleaseAll started")
	}
	return nil
}

func (f *fakeInput) noGate(t *testing.T) {
	t.Helper()
	select {
	case <-f.gates:
		t.Fatal("ReleaseAll started early")
	case <-time.After(30 * time.Millisecond):
	}
}

func (f *fakeInput) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.releases
}

func (f *fakeInput) setErr(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
}

type fakeOverlay struct {
	core.NopOverlay
	clears  atomic.Int32
	live    atomic.Int32 // annotations drawn since the last clear-all
	mu      sync.Mutex
	hold    chan struct{} // when set, ClearAnnotations waits for it
	started chan struct{} // one value per ClearAnnotations that began
}

func (o *fakeOverlay) ClearAnnotations(string) {
	select {
	case o.started <- struct{}{}:
	default:
	}
	o.mu.Lock()
	hold := o.hold
	o.mu.Unlock()
	if hold != nil {
		<-hold
	}
	o.live.Store(0)
	o.clears.Add(1)
}

func (o *fakeOverlay) Annotate(core.Annotation) string {
	o.live.Add(1)
	return "ann"
}

// holdClears makes ClearAnnotations block until the returned func is called (or the test ends,
// before the harness's Close).
func (h *harness) holdClears() func() {
	ch := make(chan struct{})
	h.overlay.mu.Lock()
	h.overlay.hold = ch
	h.overlay.mu.Unlock()
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	h.t.Cleanup(release)
	return release
}

func (h *harness) nextClear() {
	h.t.Helper()
	select {
	case <-h.overlay.started:
	case <-time.After(waitFor):
		h.t.Fatal("no ClearAnnotations started")
	}
}

// ---- fake Hex dictation ----

type fakeDict struct {
	pfail      chan error
	partials   chan hexapi.Partial
	levels     chan hexapi.Level
	hb         chan error
	finishGate chan struct{}
	transcript string
	finishErr  error
	cancels    atomic.Int32
	finishes   atomic.Int32
}

func newFakeDict(transcript string) *fakeDict {
	return &fakeDict{pfail: make(chan error, 1), partials: make(chan hexapi.Partial), levels: make(chan hexapi.Level), hb: make(chan error, 1), transcript: transcript}
}

func (d *fakeDict) Partials(ctx context.Context, fn func(hexapi.Partial)) error {
	for {
		select {
		case p := <-d.partials:
			fn(p)
		case err := <-d.pfail:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *fakeDict) Levels(ctx context.Context, fn func(hexapi.Level)) error {
	for {
		select {
		case l := <-d.levels:
			fn(l)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (d *fakeDict) HeartbeatErr() <-chan error { return d.hb }

func (d *fakeDict) Finish(ctx context.Context) (hexapi.Result, error) {
	d.finishes.Add(1)
	if d.finishGate != nil {
		<-d.finishGate // Hex answers even when the caller gave up
	}
	return hexapi.Result{Transcript: d.transcript}, d.finishErr
}

func (d *fakeDict) Cancel(context.Context) error {
	d.cancels.Add(1)
	return nil
}

// ---- harness ----

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type harness struct {
	t       *testing.T
	c       *Controller
	ev      <-chan core.Event
	unsub   func()
	agents  chan *fakeAgent
	tools   *fakeTools
	input   *fakeInput
	overlay *fakeOverlay

	voiceMu   sync.Mutex
	dict      *fakeDict
	startGate chan struct{}
	startErr  error
	starts    chan string

	agentErr    error
	agentErrs   chan error
	agentOpts   chan agent.Options
	agentHook   func(*fakeAgent)
	skipWatcher bool
}

type option func(*harness, *Dependencies, *core.Settings)

func withSettings(f func(*core.Settings)) option {
	return func(_ *harness, _ *Dependencies, s *core.Settings) { f(s) }
}

func withDeps(f func(*Dependencies)) option {
	return func(_ *harness, d *Dependencies, _ *core.Settings) { f(d) }
}

// noWatcher skips the healthy takeover report the harness sends by default.
var noWatcher option = func(h *harness, _ *Dependencies, _ *core.Settings) { h.skipWatcher = true }

func newHarness(t *testing.T, opts ...option) *harness {
	t.Helper()
	h := &harness{
		t:         t,
		agents:    make(chan *fakeAgent, 16),
		tools:     newFakeTools(),
		input:     &fakeInput{gates: make(chan chan struct{}, 16), unblock: make(chan struct{})},
		overlay:   &fakeOverlay{started: make(chan struct{}, 64)},
		starts:    make(chan string, 16),
		agentErrs: make(chan error, 16),
		agentOpts: make(chan agent.Options, 16),
	}
	deps := Dependencies{
		NewAgent: func(ctx context.Context, o agent.Options) (AgentSession, error) {
			h.agentOpts <- o
			select {
			case err := <-h.agentErrs:
				return nil, err
			default:
			}
			if h.agentErr != nil {
				return nil, h.agentErr
			}
			a := &fakeAgent{opts: o, turns: make(chan *fakeTurn, 16), done: make(chan struct{})}
			if h.agentHook != nil {
				h.agentHook(a)
			}
			h.agents <- a
			return a, nil
		},
		StartVoice: func(ctx context.Context, lang string) (Dictation, error) {
			h.starts <- lang
			h.voiceMu.Lock()
			gate, d, err := h.startGate, h.dict, h.startErr
			h.voiceMu.Unlock()
			if gate != nil {
				<-gate
			}
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		Tools:   h.tools,
		Input:   h.input,
		Overlay: h.overlay,
		Timing:  Timing{TakeoverStale: time.Hour, CleanupTimeout: time.Second, CloseTimeout: 2 * time.Second},
	}
	set := core.DefaultSettings()
	for _, o := range opts {
		o(h, &deps, &set)
	}
	c, err := New(context.Background(), deps, set)
	if err != nil {
		t.Fatal(err)
	}
	h.c = c
	h.ev, h.unsub = c.Subscribe()
	if !h.skipWatcher {
		c.ReportTakeover(takeover.Health{Alive: true, Keyboard: true, Pointer: true})
		h.until(func(e core.Event) bool { return e.Kind == core.EvHealth })
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		h.unsub()
	})
	return h
}

func (h *harness) nextAgent() *fakeAgent {
	h.t.Helper()
	select {
	case a := <-h.agents:
		return a
	case <-time.After(waitFor):
		h.t.Fatal("no Claude session started")
	}
	return nil
}

func (h *harness) noAgent() {
	h.t.Helper()
	select {
	case <-h.agents:
		h.t.Fatal("unexpected Claude session")
	case <-time.After(30 * time.Millisecond):
	}
}

func (h *harness) nextAgentOptions() agent.Options {
	h.t.Helper()
	select {
	case o := <-h.agentOpts:
		return o
	case <-time.After(waitFor):
		h.t.Fatal("no agent factory call")
	}
	return agent.Options{}
}

func withAgentStartErrors(errs ...error) option {
	return func(h *harness, _ *Dependencies, _ *core.Settings) {
		for _, err := range errs {
			h.agentErrs <- err
		}
	}
}

func (h *harness) nextTurn(a *fakeAgent) *fakeTurn {
	h.t.Helper()
	select {
	case ft := <-a.turns:
		return ft
	case <-time.After(waitFor):
		h.t.Fatal("no Claude turn started")
	}
	return nil
}

func (h *harness) noTurn(a *fakeAgent, d time.Duration) {
	h.t.Helper()
	select {
	case ft := <-a.turns:
		h.t.Fatalf("unexpected Claude turn %q", ft.text)
	case <-time.After(d):
	}
}

func (h *harness) emit(ft *fakeTurn, e agent.Event) {
	h.t.Helper()
	select {
	case ft.ev <- e:
		<-ft.ack
	case <-time.After(waitFor):
		h.t.Fatal("Claude turn is not consuming events")
	}
}

func (h *harness) finish(ft *fakeTurn, res agent.Result, err error) {
	ft.res <- fakeRes{res, err}
}

func (h *harness) turnReturned(ft *fakeTurn) {
	h.t.Helper()
	select {
	case <-ft.out:
	case <-time.After(waitFor):
		h.t.Fatal("Claude turn did not return")
	}
}

type callOut struct {
	res mcp.CallResult
	err error
}

func (h *harness) call(a *fakeAgent, id, name string) <-chan callOut {
	return h.callCtx(context.Background(), a.opts.SessionCapability, id, name)
}

func (h *harness) callCtx(ctx context.Context, capability, id, name string) <-chan callOut {
	out := make(chan callOut, 1)
	go func() {
		r, err := h.c.CallTool(ctx, mcp.CallParams{Name: name, Arguments: json.RawMessage(`{}`), Session: capability, RequestID: id})
		out <- callOut{r, err}
	}()
	return out
}

func (h *harness) result(ch <-chan callOut) callOut {
	h.t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(waitFor):
		h.t.Fatal("tool call did not return")
	}
	return callOut{}
}

func (h *harness) pendingCall(ch <-chan callOut) {
	h.t.Helper()
	select {
	case r := <-ch:
		h.t.Fatalf("tool call returned early: %+v", r)
	case <-time.After(30 * time.Millisecond):
	}
}

// until reads events until pred matches one and returns all read, including it.
func (h *harness) until(pred func(core.Event) bool) []core.Event {
	h.t.Helper()
	var seen []core.Event
	timeout := time.After(waitFor)
	for {
		select {
		case e := <-h.ev:
			seen = append(seen, e)
			if pred(e) {
				return seen
			}
		case <-timeout:
			h.t.Fatalf("event not seen; got %v", kinds(seen))
		}
	}
}

func (h *harness) untilState(s core.State) []core.Event {
	h.t.Helper()
	return h.until(func(e core.Event) bool { return e.Kind == core.EvState && e.State == s })
}

func (h *harness) untilKind(k core.EventKind) core.Event {
	h.t.Helper()
	evs := h.until(func(e core.Event) bool { return e.Kind == k })
	return evs[len(evs)-1]
}

// quiet collects events for d.
func (h *harness) quiet(d time.Duration) []core.Event {
	var seen []core.Event
	timeout := time.After(d)
	for {
		select {
		case e := <-h.ev:
			seen = append(seen, e)
		case <-timeout:
			return seen
		}
	}
}

// kinds renders events compactly for sequence assertions, skipping level/partial/health.
func kinds(evs []core.Event) []string {
	var out []string
	for _, e := range evs {
		switch e.Kind {
		case core.EvLevel, core.EvPartial, core.EvHealth:
			continue
		case core.EvState:
			out = append(out, "state:"+string(e.State))
		case core.EvStepFinished:
			out = append(out, "step_finished:"+string(e.Step.Status))
		default:
			out = append(out, string(e.Kind))
		}
	}
	return out
}

func seq(evs []core.Event) string { return strings.Join(kinds(evs), " ") }

func text(r mcp.CallResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

func (h *harness) wantEffects(want ...string) {
	h.t.Helper()
	got := h.tools.effectList()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		h.t.Fatalf("effects = %v, want %v", got, want)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

var errBoom = errors.New("boom")
