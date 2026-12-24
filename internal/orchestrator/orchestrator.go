// Package orchestrator is fazai's brain: it implements core.Controller on top of Hex dictation,
// a warm Claude Code session per conversation and the tools registry, and it owns every state
// transition, approval and takeover decision.
//
// Concurrency: one mutex guards all controller state, and every state change and event is
// published while holding it, so the event stream is totally ordered and Status always agrees
// with the last published event. Nothing external (Hex, Claude, tools, overlay, input) is ever
// called with the mutex held: workers run those calls unlocked, then re-take the lock and drop
// their results when the turn they belong to is no longer current.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// AgentSession is the part of *agent.Session the controller uses.
type AgentSession interface {
	Turn(ctx context.Context, text string, fn func(agent.Event)) (agent.Result, error)
	Done() <-chan struct{}
	Spent() bool
	Close() error
}

// AgentFactory starts one agent process. ctx is the controller's lifetime, never a turn's.
type AgentFactory func(ctx context.Context, opts agent.Options) (AgentSession, error)

// Claude adapts agent.New to an AgentFactory.
func Claude(ctx context.Context, opts agent.Options) (AgentSession, error) {
	s, err := agent.New(ctx, opts)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// StartAgent is the production backend dispatch; an unknown kind never falls back to Claude
// silently.
func StartAgent(ctx context.Context, opts agent.Options) (AgentSession, error) {
	opts.Kind = agent.NormalizeKind(opts.Kind)
	switch opts.Kind {
	case core.AgentClaude:
		return Claude(ctx, opts)
	case core.AgentCodex:
		s, err := agent.NewCodex(ctx, opts)
		if err != nil {
			return nil, err
		}
		return s, nil
	case core.AgentOpenCode:
		s, err := agent.NewOpenCode(ctx, opts)
		if err != nil {
			return nil, err
		}
		return s, nil
	default:
		return nil, fmt.Errorf("agent %q is not supported", string(opts.Kind))
	}
}

// canonicalToolPrefix is the only MCP namespace fazai agents may use. Registry inventory is
// bare (click); backend init metadata is canonical (mcp__fazai__click).
const canonicalToolPrefix = "mcp__fazai__"

// inventorySnapshot freezes the registry's bare tool names for one non-Claude session and the
// canonical set its init must report. The bare names are also the adapter's local inventory,
// so anything empty, malformed or duplicated fails before a process starts.
func inventorySnapshot(list []mcp.Tool) (bare []string, canonical map[string]struct{}, err error) {
	if len(list) == 0 {
		return nil, nil, errors.New("fazai tool inventory is empty")
	}
	bare = make([]string, 0, len(list))
	canonical = make(map[string]struct{}, len(list))
	for i, tool := range list {
		name := tool.Name
		if !validInventoryToolName(name) || strings.HasPrefix(name, "mcp__") {
			return nil, nil, fmt.Errorf("fazai tool inventory entry %d is not a valid bare tool name", i)
		}
		qualified := canonicalToolPrefix + name
		if _, dup := canonical[qualified]; dup {
			return nil, nil, errors.New("fazai tool inventory has duplicate tool names")
		}
		bare = append(bare, name)
		canonical[qualified] = struct{}{}
	}
	return bare, canonical, nil
}

func validInventoryToolName(s string) bool {
	if s == "" || len(s) > 128 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' {
			continue
		}
		return false
	}
	return true
}

// validateCanonicalInventory accepts exactly the frozen canonical inventory: every reported
// name must be canonical and expected, duplicates are never collapsed away, and a short list is
// a missing-tool failure even when every element is valid.
func validateCanonicalInventory(expected map[string]struct{}, reported []string) error {
	if len(expected) == 0 {
		return errors.New("fazai tool inventory is empty")
	}
	if len(reported) == 0 {
		return errors.New("reported no fazai tools")
	}
	seen := make(map[string]struct{}, len(reported))
	for _, name := range reported {
		bare, ok := strings.CutPrefix(name, canonicalToolPrefix)
		if !ok || bare == "" {
			return errors.New("reported a tool outside fazai's namespace")
		}
		if _, dup := seen[name]; dup {
			return errors.New("reported duplicate fazai tools")
		}
		seen[name] = struct{}{}
		if _, ok := expected[name]; !ok {
			return errors.New("reported a tool outside fazai's inventory")
		}
	}
	if len(seen) != len(expected) {
		return errors.New("did not report every fazai tool")
	}
	return nil
}

// Dictation is the part of *hexapi.Dictation the controller uses.
type Dictation interface {
	Partials(ctx context.Context, fn func(hexapi.Partial)) error
	Levels(ctx context.Context, fn func(hexapi.Level)) error
	HeartbeatErr() <-chan error
	Finish(ctx context.Context) (hexapi.Result, error)
	Cancel(ctx context.Context) error
}

// VoiceStarter starts one dictation.
type VoiceStarter func(ctx context.Context, language string) (Dictation, error)

// HexVoice adapts a Hex client to a VoiceStarter.
func HexVoice(c *hexapi.Client) VoiceStarter {
	return func(ctx context.Context, language string) (Dictation, error) {
		d, err := c.Start(ctx, language)
		if err != nil {
			return nil, err
		}
		return d, nil
	}
}

// Registry is the part of *tools.Registry the controller uses. Reset must be quick and
// in-memory: the controller calls it with its mutex held so no call prepared before a reset can
// ground against the old screenshot map.
type Registry interface {
	List() []mcp.Tool
	Prepare(ctx context.Context, name string, args json.RawMessage) (tools.Prepared, error)
	Reset()
}

// Releaser is the part of desktop.Input the controller uses directly.
type Releaser interface {
	ReleaseAll(ctx context.Context) error
}

var _ Releaser = desktop.Input(nil)

// Timing holds the controller's durations; zero fields take the defaults.
type Timing struct {
	ApprovalTimeout time.Duration // how long an approval waits before it is denied; 120 s
	TakeoverStale   time.Duration // watcher heartbeat age that counts as dead; 1 s (reports every 200 ms)
	HealthTick      time.Duration // how often Run re-checks heartbeat age; 200 ms
	CleanupTimeout  time.Duration // bound for ReleaseAll, dictation cancel; 2 s
	CloseTimeout    time.Duration // how long Close waits for workers; 5 s
}

func (t Timing) withDefaults() Timing {
	def := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	def(&t.ApprovalTimeout, 120*time.Second)
	def(&t.TakeoverStale, time.Second)
	def(&t.HealthTick, 200*time.Millisecond)
	def(&t.CleanupTimeout, 2*time.Second)
	def(&t.CloseTimeout, 5*time.Second)
	return t
}

// Dependencies are what the controller drives. NewAgent, StartVoice and Tools are required.
type Dependencies struct {
	NewAgent AgentFactory
	// Agent is the base for every process: Executable, MCPExecutable, Socket, Env and timeouts.
	// The controller sets SessionCapability, Kind, Model, Effort, PromptSuffix, Continuity and
	// OnInit itself.
	Agent      agent.Options
	StartVoice VoiceStarter
	Tools      Registry
	Input      Releaser     // ReleaseAll after cancel or pause; nil skips it
	Overlay    core.Overlay // ClearAnnotations at turn end; nil skips it
	// Store persists settings and history; nil keeps both in memory only. New reads the saved
	// history from it synchronously, so build the controller off the UI thread.
	Store Store
	// Memory keeps the user's app notes and routines; nil turns both off.
	Memory Memory
	// CheckHealth runs the setup probes (health.Checker.Run) for the selected agent kind it is
	// given; nil leaves Health to the live takeover and release state. It must return promptly
	// once ctx ends.
	CheckHealth func(ctx context.Context, kind core.AgentKind) health.Report
	// BrowserStatus is the browser bridge's cheap status snapshot: empty means the extension is
	// connected, anything else is the reason it is not. It must never block or do I/O; nil
	// reports the extension as disconnected.
	BrowserStatus func() string
	// ListModels reads the vision-capable models of one agent. It must return promptly once
	// ctx ends; nil reports model listing unavailable. The controller owns caching and
	// single-flight, so implementations only query the CLI.
	ListModels func(context.Context, core.AgentKind) ([]core.ModelInfo, error)
	Timing     Timing
	// TurnStarted is called as each turn begins, with the controller locked: it must not block or
	// call back. The Windows takeover watcher uses it to renew its hooks. nil does nothing.
	TurnStarted func()
	Now         func() time.Time // tests
}

// Errors returned to the IPC layer for tool calls that are refused before admission.
var (
	ErrUnauthorized = errors.New("tool call is not authorized for the current agent session")
	ErrStaleRequest = errors.New("tool request is stale or was already used")
	ErrBadRequest   = errors.New("tool request id is missing or malformed")
	ErrClosed       = errors.New("fazai is shutting down")
)

// ErrYoloDuringTurn refuses turning yolo on while a turn is active, so a running turn never loses
// the approval run_command always needs outside yolo. Its text is shown to the user. Callers that
// can't import this package recognize it with errors.As on
// interface{ YoloRequiresIdle() bool }.
var ErrYoloDuringTurn error = yoloDuringTurnError{}

type yoloDuringTurnError struct{}

func (yoloDuringTurnError) Error() string {
	return "Wait for the current turn to finish before turning on Yolo"
}

// YoloRequiresIdle reports that the same change is accepted once no turn is active.
func (yoloDuringTurnError) YoloRequiresIdle() bool { return true }

// Controller implements core.Controller plus the daemon-side tool and takeover entry points.
type Controller struct {
	deps Dependencies
	t    Timing
	bus  core.Bus

	base context.Context // controller lifetime
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu         sync.Mutex
	closed     bool
	state      core.State
	settings   core.Settings
	health     core.Health
	conv       core.Conversation
	convDirty  bool // conv changed since it was last queued for saving
	turnNo     int
	history    []core.Conversation // archived, newest first
	loadErr    error               // saved conversations New couldn't read
	started    bool                // Run began (startup notice and first probe happen once)
	pq         persistQueue
	hp         probeStatus
	shutdown   []string // problems after Close began, which no notice can show any more
	lastActive time.Time
	cur        *turn
	sess       *session
	pending    *approvalWait
	tk         takeoverStatus
	rel        releaseStatus
	effects    map[*call]struct{} // calls whose effect started and whose worker hasn't finished
	ovClear    chan struct{}      // closed when the latest ClearAnnotations (and every earlier one) returned

	modelCache    map[core.AgentKind]modelCacheEntry
	modelFetches  map[core.AgentKind]*modelFetch
	modelFallback *modelFallbackState
	selectionGen  uint64 // bumps on every agent/model/effort selection change

	lastDone *doneTurn // the last request, once it finished; what SaveRoutine saves

	memMu sync.Mutex // serializes read-change-write of deps.Memory; never taken with mu held
}

// releaseStatus tracks ReleaseAll batches. Mutating effects wait for a pending release and are
// refused while the last one failed, since fazai may still hold a key or button.
type releaseStatus struct {
	batch  *releaseBatch // the latest; nil when none ran
	failed string        // error of the latest finished batch, "" when it succeeded
}

// releaseBatch is one ReleaseAll. Batches run strictly in order (each waits for the previous
// one), so an older release can never finish after a newer one. Requests that arrive while the
// latest batch is still waiting for effects join it instead of starting another.
type releaseBatch struct {
	waits   []chan struct{} // effects (and the previous batch) to wait for; guarded by mu
	started bool            // ReleaseAll began: later requests need a new batch
	done    chan struct{}
}

var _ core.Controller = (*Controller)(nil)

// New builds a controller with the given starting settings. ctx bounds its lifetime (Close
// also ends it). It starts no process and touches no device.
func New(ctx context.Context, deps Dependencies, settings core.Settings) (*Controller, error) {
	if deps.NewAgent == nil || deps.StartVoice == nil || deps.Tools == nil {
		return nil, errors.New("orchestrator: NewAgent, StartVoice and Tools are required")
	}
	if err := config.Validate(settings); err != nil {
		return nil, fmt.Errorf("orchestrator: %w", err)
	}
	base, stop := context.WithCancel(ctx)
	c := &Controller{
		deps:     deps,
		t:        deps.Timing.withDefaults(),
		base:     base,
		stop:     stop,
		state:    core.StateIdle,
		settings: settings,
		effects:  map[*call]struct{}{},
		pq:       newPersistQueue(),

		modelCache:   map[core.AgentKind]modelCacheEntry{},
		modelFetches: map[core.AgentKind]*modelFetch{},
	}
	if deps.Store != nil {
		// Before any getter can run: the UI's first History view already has it.
		c.history, c.loadErr = loadHistory(deps.Store)
	}
	now := c.now()
	c.conv = core.Conversation{ID: newID("conv"), Started: now, Updated: now}
	c.health.Takeover = c.takeoverTextLocked()
	c.health.Browser = c.browserStatus()
	return c, nil
}

func (c *Controller) now() time.Time {
	if c.deps.Now != nil {
		return c.deps.Now()
	}
	return time.Now()
}

// Run shows history load problems, starts the first setup probe and watches the takeover
// heartbeat until ctx ends or the controller closes.
func (c *Controller) Run(ctx context.Context) error {
	c.mu.Lock()
	if !c.closed && !c.started {
		c.started = true
		if msg := loadNotice(c.loadErr); msg != "" {
			c.noticeLocked(msg)
		}
		if c.deps.CheckHealth != nil {
			c.probeLocked()
		}
	}
	c.mu.Unlock()
	t := time.NewTicker(c.t.HealthTick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-c.base.Done():
			return nil
		case <-t.C:
			c.mu.Lock()
			if !c.closed {
				c.updateTakeoverLocked()
				c.updateBrowserLocked()
			}
			c.mu.Unlock()
		}
	}
}

// Close revokes the Claude session, cancels the current turn (releasing input), flushes
// history and settings writes and waits a bounded time for workers. The error reports what is
// still wrong, since no event can carry it any more: writes that failed and were never retried
// successfully, writes that did not finish, cleanup problems (Claude, Hex) that happened after
// Close began, and keys or buttons fazai may still hold (a standing release failure is retried
// once first).
func (c *Controller) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.revokeLocked()
	if c.cur != nil {
		c.cancelLocked("fazai is shutting down")
	}
	c.retryReleaseLocked() // a standing failed release gets one more try before fazai exits
	c.saveConvLocked()     // queued before closed, so the persistence worker still takes it
	c.closed = true
	c.mu.Unlock()
	c.stop()
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	var errs []error
	select {
	case <-done:
	case <-time.After(c.t.CloseTimeout):
		errs = append(errs, errors.New("orchestrator: background work did not stop in time"))
	}
	c.mu.Lock()
	if n := c.pq.unfinished(); n > 0 {
		errs = append(errs, fmt.Errorf("orchestrator: %d history or settings writes did not finish", n))
	}
	errs = append(errs, c.pq.unresolvedErrs()...)
	if c.rel.failed != "" {
		c.problemLocked(c.rel.failed) // still failed (or its retry didn't finish); once only
	}
	for _, msg := range c.shutdown {
		errs = append(errs, errors.New("orchestrator: "+msg))
	}
	c.mu.Unlock()
	return errors.Join(errs...)
}

// spawnLocked runs fn on a tracked goroutine. Callers hold mu, which orders every Add before
// Close's Wait; after Close nothing new starts (late resources are cleaned up inline by the
// tracked worker that acquired them).
func (c *Controller) spawnLocked(fn func()) bool {
	if c.closed {
		return false
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		fn()
	}()
	return true
}

// cleanupLocked runs fn on a tracked goroutine with an independent bounded context, so cleanup
// still happens after the turn or the controller was cancelled.
func (c *Controller) cleanupLocked(fn func(ctx context.Context)) chan struct{} {
	done := make(chan struct{})
	d := c.t.CleanupTimeout
	if !c.spawnLocked(func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		fn(ctx)
	}) {
		close(done)
	}
	return done
}

// bounded runs fn inline with an independent bounded context (late cleanup in a worker).
func (c *Controller) bounded(fn func(ctx context.Context)) {
	ctx, cancel := context.WithTimeout(context.Background(), c.t.CleanupTimeout)
	defer cancel()
	fn(ctx)
}

// releaseInputLocked requests a ReleaseAll that runs only after every effect still running
// (cancelled ones included) has ended, so nothing can press a key after the release. Until it
// finishes, mutating effects wait; if it fails they are refused, and the failure is surfaced as
// a notice and in Health.Input until a later release succeeds. It returns the batch's done
// channel, or nil when there is nothing to release.
func (c *Controller) releaseInputLocked() chan struct{} {
	var waits []chan struct{}
	for cl := range c.effects {
		if !cl.covered {
			cl.covered = true
			waits = append(waits, cl.done)
		}
	}
	if b := c.rel.batch; b != nil && !b.started {
		b.waits = append(b.waits, waits...)
		return b.done
	}
	in := c.deps.Input
	if in == nil && len(waits) == 0 {
		return nil
	}
	b := &releaseBatch{waits: waits, done: make(chan struct{})}
	if prev := c.rel.batch; prev != nil {
		b.waits = append(b.waits, prev.done)
	}
	c.rel.batch = b
	d := c.t.CleanupTimeout
	if !c.spawnLocked(func() {
		defer close(b.done)
		for {
			c.mu.Lock()
			w := b.waits
			b.waits = nil
			if len(w) == 0 {
				b.started = true
				c.mu.Unlock()
				break
			}
			c.mu.Unlock()
			c.awaitEffects(w, d)
		}
		var err error
		if in != nil {
			ctx, cancel := context.WithTimeout(context.Background(), d)
			err = in.ReleaseAll(ctx)
			cancel()
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.rel.batch == b {
			c.releaseResultLocked(err) // a newer batch reports for itself
		}
	}) {
		close(b.done)
	}
	return b.done
}

// awaitEffects waits for running effects; one that outlives the cleanup bound is reported once
// and still waited for, since releasing input under it could leave a key held.
func (c *Controller) awaitEffects(waits []chan struct{}, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	warned := false
	for _, w := range waits {
		for done := false; !done; {
			select {
			case <-w:
				done = true
			case <-t.C:
				if !warned {
					warned = true
					c.mu.Lock()
					c.noticeLocked("An earlier action is still finishing; fazai will wait for it before acting again.")
					c.mu.Unlock()
				}
			}
		}
	}
}

func (c *Controller) releaseResultLocked(err error) {
	msg := ""
	if err != nil {
		msg = "Couldn't release keys or buttons fazai may hold; it won't act until that works"
	}
	c.rel.failed = msg
	if msg != "" && c.closed {
		c.problemLocked(msg)
	}
	want := msg
	if want == "" {
		want = c.hp.input // the last probe's view of virtual input
	}
	if c.health.Input != want {
		c.health.Input = want
		h := c.health
		c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
		if msg != "" {
			c.noticeLocked(msg)
		}
	}
}

// retryReleaseLocked starts another ReleaseAll when the last one failed.
func (c *Controller) retryReleaseLocked() {
	if c.rel.failed != "" && !c.releasePendingLocked() {
		c.releaseInputLocked()
	}
}

func (c *Controller) releasePendingLocked() bool {
	if c.rel.batch == nil {
		return false
	}
	select {
	case <-c.rel.batch.done:
		return false
	default:
		return true
	}
}

// clearOverlayLocked removes every annotation off the lock: at once, and again after every
// effect still running has ended, since one that ignores cancellation can still draw. Clears
// form a chain (each finishes only after the previous), so c.ovClear closing means none is still
// on its way to the UI; a step never starts before that (see settleOverlayLocked), or a late
// clear could erase what it draws.
func (c *Controller) clearOverlayLocked() {
	if c.deps.Overlay == nil {
		return
	}
	ov := c.deps.Overlay
	prev := c.ovClear
	var running []chan struct{}
	for cl := range c.effects {
		running = append(running, cl.done)
	}
	done := make(chan struct{})
	c.ovClear = done
	if !c.spawnLocked(func() {
		defer close(done)
		ov.ClearAnnotations("")
		if len(running) > 0 {
			for _, w := range running {
				<-w
			}
			ov.ClearAnnotations("")
		}
		if prev != nil {
			<-prev
		}
	}) {
		close(done)
	}
}

func (c *Controller) overlayPendingLocked() bool {
	if c.ovClear == nil {
		return false
	}
	select {
	case <-c.ovClear:
		return false
	default:
		return true
	}
}

// settleOverlayLocked is called with mu held right before a step starts. It waits, unlocked, for
// pending annotation clears, rechecking the latest one after every wait, and returns with mu
// held: stop false means none is pending and the call may still go ahead.
func (c *Controller) settleOverlayLocked(cl *call, acts bool) (mcp.CallResult, bool) {
	for c.overlayPendingLocked() {
		if c.state == core.StateWaiting && c.pending == nil {
			// Approved, but not acting yet: physical input is ignored only while an approval
			// is actually pending, so the user can still take over during this wait.
			c.setStateLocked(core.StateThinking, "")
		}
		w := c.ovClear
		c.mu.Unlock()
		select {
		case <-w:
		case <-cl.ctx.Done():
		}
		c.mu.Lock()
		if r, stop := c.checkLocked(cl, acts); stop {
			return r, true
		}
	}
	return mcp.CallResult{}, false
}
