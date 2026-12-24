package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// followUpPrefix starts the agent-only message sent on Resume; the original request follows.
const followUpPrefix = "The user is done; continue the task if it still makes sense: "

// The forbidden-tool step is fixed safe text: the backend's tool name, input and output are
// child-controlled and never reach the history.
const (
	forbiddenStepTool  = "forbidden"
	forbiddenStepTitle = "Blocking a forbidden tool"
	forbiddenStepError = "Tool access is limited to fazai"
)

// errStale marks work whose turn or session is no longer current; it is never shown.
var errStale = errors.New("orchestrator: stale")

type phase int

const (
	phaseListening phase = iota + 1
	phaseTranscribing
	phaseAgent
)

// turn is one user request from Listen/Submit to its terminal event. Its context is the parent
// of everything the turn starts: dictation, Claude subturns and admitted tool calls.
type turn struct {
	no     int
	ctx    context.Context
	cancel context.CancelFunc
	start  time.Time
	phase  phase

	// voice
	dict       Dictation
	dictCancel context.CancelFunc
	dictDone   bool // finished or cancelled; nothing left to clean up

	// agent
	request   string // what the user asked; repeated in the Resume follow-up
	routine   string // the request of the saved routine this turn runs, "" for none
	sub       *subturn
	acc       strings.Builder // deltas of the assistant message being streamed
	msgID     string          // ID of the last assistant message recorded
	msgIdx    int             // its index in the conversation
	steps     int             // started
	seq       int             // step IDs
	cost      float64
	model     string
	acted     bool // a tool call was admitted, so input may be held
	agentText bool // output exists, so a failed first turn must not be replayed
	agentTool bool // tool metadata or admission exists, so a failed first turn must not be replayed
	// modelFallback records the one verified stale-model fallback permitted for this turn.
	modelFallback  bool
	fallbackNotice bool // this turn already told the user about the model substitution

	paused    bool
	resumeGen int           // bumps on Resume and pause; a resume worker acts only on its own
	release   chan struct{} // closed when the pause's ReleaseAll finished

	calls       map[string]*call
	gate        chan struct{} // one tool call between approval and effect at a time
	noWatchNote bool          // the "takeover is off" notice was shown this turn

	trace     []string // finished steps that changed something, for SaveRoutine
	traceFull bool     // there were more than a routine holds
}

// subturn is one Claude Turn of a user turn: the request, then one per Resume.
type subturn struct {
	cancel   context.CancelFunc
	done     chan struct{} // closed once its result was handled
	fallback *fallbackRetry
}

type idState uint8

const (
	idLive idState = iota + 1
	idDone
	idCancelled
)

// modelFallbackState is the one selection-specific stale-model substitution the controller
// remembers. It is cleared by any agent/model/effort selection change, so an A-B-A selection
// tries the requested model again instead of accumulating permanent negative knowledge.
type modelFallbackState struct {
	kind      core.AgentKind
	requested string
	effort    core.Effort
}

// fallbackRetry pins the selection and original failure of the single fallback attempt. The
// factory must use this immutable selection even if settings change while the process starts.
type fallbackRetry struct {
	selection  modelFallbackState
	generation uint64
	err        error
}

// session is one Claude process and the capability that authorizes its tool calls. Request IDs
// seen under the capability stay recorded until it is revoked, so replays are always refused.
type session struct {
	agent            AgentSession
	capability       string
	verified         bool
	initCalled       bool // non-Claude init is a single-use startup proof
	revoked          bool
	ids              map[string]idState
	live             map[string]*call
	active           *turn          // the turn whose Claude Turn is running now
	last             chan struct{}  // closed when the latest Turn on this process returned
	kind             core.AgentKind // normalized; empty settings and "claude" share a process
	requested        string         // the model in settings when the process was started
	model            string         // the effective model passed to the CLI after any verified fallback
	effort           core.Effort
	selectionGen     uint64 // selectionGen when this session was acquired for the original attempt
	turns            int
	fallbackNotice   bool                // an adapter already reported its native fallback for this process
	browserConnected bool                // the connection boolean baked into this process's browser guidance
	forbidden        bool                // a forbidden-tool event was already handled for this process
	inventory        map[string]struct{} // frozen canonical inventory non-Claude init must match
}

// closeAgent stops a process off the lock; a failure is reported without its diagnostics.
func (c *Controller) closeAgent(a AgentSession, kind core.AgentKind) {
	if err := a.Close(); err != nil {
		c.mu.Lock()
		c.problemLocked(agentDisplayName(kind) + " didn't shut down cleanly")
		c.mu.Unlock()
	}
}

func (c *Controller) currentLocked(tr *turn) bool { return !c.closed && c.cur == tr }

// beginTurnLocked expires a stale conversation and starts the next turn.
func (c *Controller) beginTurnLocked(p phase) *turn {
	c.maybeExpireLocked()
	c.retryReleaseLocked()
	c.turnNo++
	ctx, cancel := context.WithCancel(c.base)
	tr := &turn{no: c.turnNo, ctx: ctx, cancel: cancel, start: c.now(), phase: p, msgIdx: -1,
		calls: map[string]*call{}, gate: make(chan struct{}, 1)}
	c.cur = tr
	if c.deps.TurnStarted != nil {
		c.deps.TurnStarted()
	}
	return tr
}

// endTurnLocked detaches tr and starts its cleanup. abort also releases held input and drops
// screenshot grounding.
func (c *Controller) endTurnLocked(tr *turn, abort bool) {
	c.cur = nil
	c.pending = nil
	c.lastActive = c.now()
	tr.cancel()
	if tr.dict != nil && !tr.dictDone {
		tr.dictDone = true
		d := tr.dict
		c.cleanupLocked(func(ctx context.Context) {
			if err := d.Cancel(ctx); err != nil {
				c.mu.Lock()
				c.problemLocked("Couldn't discard the recording in Hex")
				c.mu.Unlock()
			}
		})
	}
	// Effects still running (cancelled or not) must finish before input is released.
	if (abort && tr.acted) || len(c.effects) > 0 {
		c.releaseInputLocked()
	}
	if abort {
		c.deps.Tools.Reset()
	}
	if tr.phase == phaseAgent {
		c.clearOverlayLocked()
	}
	c.saveConvLocked()
}

func (c *Controller) usageLocked(tr *turn, cancelled bool) *core.Usage {
	return &core.Usage{Duration: c.now().Sub(tr.start), Steps: tr.steps, Model: tr.model, CostUSD: tr.cost, Cancelled: cancelled}
}

func (c *Controller) doneLocked(tr *turn) {
	// Claude finished while a call still waited for approval: that step never ran.
	c.denyPendingLocked(true)
	c.flushTextLocked(tr)
	c.rememberLocked(tr)
	c.emitLocked(core.Event{Kind: core.EvTurnDone, Usage: c.usageLocked(tr, false)})
	c.endTurnLocked(tr, false)
	c.setStateLocked(core.StateDone, "")
}

func (c *Controller) failLocked(tr *turn, msg string) {
	c.denyPendingLocked(true)
	c.emitLocked(core.Event{Kind: core.EvError, Text: msg})
	c.endTurnLocked(tr, true)
	c.setStateLocked(core.StateError, msg)
}

func (c *Controller) cancelLocked(reason string) {
	tr := c.cur
	if tr == nil {
		return
	}
	c.denyPendingLocked(false)
	c.emitLocked(core.Event{Kind: core.EvTurnDone, Usage: c.usageLocked(tr, true)})
	c.endTurnLocked(tr, true)
	c.setStateLocked(core.StateIdle, reason)
}

// denyPendingLocked resolves a waiting approval as denied because its turn is ending, before
// the terminal events. The call waiting on it sees its turn gone and returns without an effect.
// withStep also finishes the step as denied (a cancel's TurnDone already covers it).
func (c *Controller) denyPendingLocked(withStep bool) {
	aw := c.pending
	if aw == nil {
		return
	}
	c.pending = nil
	aw.a.Outcome = core.ApprovalDenied
	close(aw.decided)
	c.emitLocked(core.Event{Kind: core.EvApprovalResolved, Approval: copyApproval(&aw.a)})
	if withStep {
		st := aw.step
		st.Status = core.StepDenied
		st.Start = c.now() // it never ran: it starts and ends here
		st.End = st.Start
		st.Error = "The task ended first"
		c.addMessageLocked(core.Message{Role: core.RoleStep, Step: &st})
		c.emitLocked(core.Event{Kind: core.EvStepFinished, Step: copyStep(&st)})
	}
}

// Submit sends typed text as a new turn. Blank text and busy states are ignored.
func (c *Controller) Submit(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.state.Busy() {
		return
	}
	tr := c.beginTurnLocked(phaseAgent)
	c.askLocked(tr, text)
}

// askLocked records the user's request and starts Claude on it.
func (c *Controller) askLocked(tr *turn, text string) {
	tr.phase = phaseAgent
	tr.request = text
	c.lastDone = nil
	hist := len(c.conv.Messages)
	c.addMessageLocked(core.Message{Role: core.RoleUser, Text: text})
	c.emitLocked(core.Event{Kind: core.EvUserMessage, Text: text})
	c.setStateLocked(core.StateThinking, "")
	c.startSubLocked(tr, text, hist)
}

// Cancel stops the current turn now: pending approval denied, in-flight calls cancelled, held
// input released, state Idle.
func (c *Controller) Cancel() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !c.state.Busy() {
		return
	}
	c.cancelLocked("cancelled")
}

// NewConversation revokes the Claude session, cancels any turn, archives the conversation and
// starts a fresh one; the next turn starts a new process with the current model and effort.
func (c *Controller) NewConversation() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.revokeLocked()
	if c.cur != nil {
		c.cancelLocked("cancelled")
	}
	c.resetConversationLocked()
	if c.state != core.StateIdle {
		c.setStateLocked(core.StateIdle, "")
	}
}

// maybeExpireLocked starts a new conversation when the last turn ended more than
// ContinueWithin ago (0: never continue).
func (c *Controller) maybeExpireLocked() {
	if len(c.conv.Messages) == 0 {
		return
	}
	if cw := c.settings.ContinueWithin; cw > 0 && c.now().Sub(c.lastActive) < cw {
		return
	}
	c.revokeLocked()
	c.resetConversationLocked()
}

func (c *Controller) resetConversationLocked() {
	c.saveConvLocked() // the archived copy matches what is on disk
	if len(c.conv.Messages) > 0 {
		c.archiveLocked(copyConversation(c.conv))
	}
	now := c.now()
	c.conv = core.Conversation{ID: newID("conv"), Started: now, Updated: now}
	c.turnNo = 0
	c.deps.Tools.Reset()
	c.clearOverlayLocked()
	c.emitLocked(core.Event{Kind: core.EvConversationReset})
}

// revokeLocked invalidates the session's capability (and with it every recorded request ID)
// before the process is closed in the background.
func (c *Controller) revokeLocked() {
	s := c.sess
	if s == nil {
		return
	}
	c.sess = nil
	s.revoked = true
	s.verified = false
	s.active = nil
	s.ids = nil
	for _, cl := range s.live {
		cl.cancel(errStale)
	}
	s.live = nil
	if a := s.agent; a != nil {
		c.spawnLocked(func() { c.closeAgent(a, s.kind) })
	}
}

// startSubLocked starts one Claude Turn of tr. hist is how many conversation messages precede
// it, which is the text-only continuity a replacement process would get.
func (c *Controller) startSubLocked(tr *turn, text string, hist int) {
	ctx, cancel := context.WithCancel(tr.ctx)
	sub := &subturn{cancel: cancel, done: make(chan struct{})}
	tr.sub = sub
	c.spawnLocked(func() {
		defer close(sub.done)
		defer cancel()
		c.runSub(ctx, tr, sub, text, hist)
	})
}

func (c *Controller) runSub(ctx context.Context, tr *turn, sub *subturn, text string, hist int) {
	text = c.withMemory(tr, text)
	for attempt := 0; ; attempt++ {
		if sub.fallback != nil && !c.fallbackSelectionCurrent(sub.fallback) {
			c.subEnded(tr, sub, &session{kind: sub.fallback.selection.kind}, agent.Result{}, sub.fallback.err)
			return
		}
		s, err := c.sessionFor(tr, hist, sub.fallback)
		if err != nil {
			if c.useModelFallback(tr, sub, s, agent.Result{}, err, true) {
				continue
			}
			c.mu.Lock()
			if !errors.Is(err, errStale) && c.currentLocked(tr) && tr.sub == sub && !tr.paused {
				kind := c.settings.Agent
				if s != nil {
					kind = s.kind
				}
				c.failLocked(tr, "Couldn't start "+agentDisplayName(kind)+": "+err.Error())
			}
			c.mu.Unlock()
			return
		}
		// Claude runs one Turn at a time: wait for an interrupted earlier one to finish.
		c.mu.Lock()
		prev := s.last
		mine := make(chan struct{})
		s.last = mine
		c.mu.Unlock()
		select {
		case <-prev:
		case <-ctx.Done():
			// Keep the chain: the next Turn may start only after the earlier one returned,
			// which the agent's interrupt timeout bounds.
			<-prev
			close(mine)
			c.subEnded(tr, sub, s, agent.Result{Cancelled: true}, nil)
			return
		}
		c.mu.Lock()
		if !c.currentLocked(tr) || tr.sub != sub || ctx.Err() != nil {
			c.mu.Unlock()
			close(mine)
			c.subEnded(tr, sub, s, agent.Result{Cancelled: true}, nil)
			return
		}
		if sub.fallback != nil && !c.fallbackSelectionCurrentLocked(sub.fallback) {
			// Settings changed while the pinned fallback process was starting: close it without
			// replaying the user's message, then report the original verified failure.
			if c.sess == s {
				c.revokeLocked()
			}
			c.mu.Unlock()
			close(mine)
			c.subEnded(tr, sub, s, agent.Result{}, sub.fallback.err)
			return
		}
		if s.revoked || s.agent.Spent() {
			// The process died or was replaced while the earlier Turn wound down: start a
			// fresh one with text continuity instead of failing this request.
			if c.sess == s {
				c.revokeLocked()
			}
			c.mu.Unlock()
			close(mine)
			if attempt < 2 {
				continue
			}
			c.subEnded(tr, sub, nil, agent.Result{}, agent.ErrClosed)
			return
		}
		firstTurn := s.turns == 0
		s.turns++
		s.active = tr
		c.mu.Unlock()

		res, err := s.agent.Turn(ctx, text, func(ev agent.Event) { c.onAgentEvent(tr, sub, s, ev) })

		c.mu.Lock()
		if s.active == tr {
			s.active = nil
		}
		c.mu.Unlock()
		close(mine)
		if c.useModelFallback(tr, sub, s, res, err, firstTurn) {
			continue
		}
		c.subEnded(tr, sub, s, res, err)
		return
	}
}

// useModelFallback performs the one safe retry of a positively verified stale model. Claude
// and Codex retry on the CLI default; OpenCode retries on another positively image-capable
// catalog model chosen by its adapter. The retry is deliberately conservative: anything the
// agent may already have said or caused (text, a tool event or admitted call, a step or
// effect), a pause, cancellation, or a settings change makes the original failure terminal
// rather than a candidate for replay.
func (c *Controller) useModelFallback(tr *turn, sub *subturn, s *session, res agent.Result, err error, firstTurn bool) bool {
	var groupKill *tools.GroupKillError
	unsafeCleanup := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.As(err, &groupKill)
	if unsafeCleanup && errors.Is(err, agent.ErrModelUnavailable) {
		if s != nil {
			c.mu.Lock()
			if c.sess == s {
				c.revokeLocked()
			}
			c.mu.Unlock()
		}
		return false
	}
	if err == nil || errors.Is(err, agent.ErrForbiddenTool) || !errors.Is(err, agent.ErrModelUnavailable) || !firstTurn || s == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if tr.modelFallback || s.requested == "" || s.model != s.requested {
		return false
	}
	var unavailable *agent.ModelUnavailableError
	if errors.As(err, &unavailable) && unavailable.Model != "" && unavailable.Model != s.requested {
		return false
	}
	if !c.currentLocked(tr) || tr.sub != sub || tr.paused || tr.ctx.Err() != nil {
		return false
	}
	if c.selectionGen != s.selectionGen || agent.NormalizeKind(c.settings.Agent) != s.kind ||
		c.settings.Model != s.requested || c.settings.Effort != s.effort {
		return false
	}
	if tr.agentText || tr.agentTool || tr.steps != 0 || tr.acted || len(tr.calls) != 0 || c.pending != nil {
		return false
	}
	for cl := range c.effects {
		if cl.tr == tr {
			return false
		}
	}

	selection := modelFallbackState{kind: s.kind, requested: s.requested, effort: s.effort}
	c.modelFallback = &selection
	sub.fallback = &fallbackRetry{selection: selection, generation: c.selectionGen, err: err}
	tr.modelFallback = true
	tr.fallbackNotice = true
	tr.cost += res.CostUSD // the rejected attempt is not replayed, but its reported cost remains real
	if c.sess == s {
		c.revokeLocked()
	} else {
		s.revoked = true
	}
	c.noticeLocked(modelFallbackNotice(s.kind, s.requested, ""))
	return true
}

func (c *Controller) fallbackSelectionCurrent(retry *fallbackRetry) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fallbackSelectionCurrentLocked(retry)
}

func (c *Controller) fallbackSelectionCurrentLocked(retry *fallbackRetry) bool {
	sel := retry.selection
	return c.selectionGen == retry.generation && agent.NormalizeKind(c.settings.Agent) == sel.kind &&
		c.settings.Model == sel.requested && c.settings.Effort == sel.effort
}

// modelFallbackNotice is the controller's fixed copy for a verified stale model; adapters never
// supply notice text. Model names are bounded and stripped of controls before they reach the HUD.
func modelFallbackNotice(kind core.AgentKind, requested, effective string) string {
	requested = fallbackModelName(requested)
	if effective == "" {
		if agent.NormalizeKind(kind) == core.AgentOpenCode {
			return "The model \"" + requested + "\" isn't available; trying another image-capable OpenCode model"
		}
		return "The model \"" + requested + "\" isn't available; using " + agentDisplayName(kind) + "'s default model"
	}
	return "The model \"" + requested + "\" isn't available; using \"" + fallbackModelName(effective) + "\""
}

func fallbackModelName(model string) string {
	return shorten(agent.SanitizeDiag(model), 80)
}

// sessionFor returns the warm session, or starts a new process with a fresh capability. A
// fallback retry uses its pinned selection rather than rereading mutable settings.
func (c *Controller) sessionFor(tr *turn, hist int, retry *fallbackRetry) (*session, error) {
	c.mu.Lock()
	if !c.currentLocked(tr) {
		c.mu.Unlock()
		return nil, errStale
	}
	kind := agent.NormalizeKind(c.settings.Agent)
	requested := c.settings.Model
	effort := c.settings.Effort
	effective := requested
	openCodeFallbackFrom := ""
	fallbackUsed := false
	if retry != nil {
		kind = retry.selection.kind
		requested = retry.selection.requested
		effort = retry.selection.effort
		fallbackUsed = true
	} else if fallback := c.modelFallback; fallback != nil {
		if fallback.kind == kind && fallback.requested == requested && fallback.effort == effort {
			fallbackUsed = true
		} else {
			c.modelFallback = nil
		}
	}
	if fallbackUsed {
		effective = "" // the backend-specific verified substitute; OpenCode chooses it in the adapter
		if kind == core.AgentOpenCode {
			openCodeFallbackFrom = requested
		}
	}
	browserConnected := c.browserStatus() == ""
	if s := c.sess; s != nil && s.agent != nil && !s.agent.Spent() &&
		s.kind == kind && s.requested == requested && s.model == effective && s.effort == effort &&
		s.browserConnected == browserConnected {
		s.selectionGen = c.selectionGen
		c.mu.Unlock()
		return s, nil
	}
	var inventory map[string]struct{}
	var inventoryBare []string
	if kind != core.AgentClaude {
		var err error
		inventoryBare, inventory, err = inventorySnapshot(c.deps.Tools.List())
		if err != nil {
			c.revokeLocked()
			c.mu.Unlock()
			return nil, fmt.Errorf("capture fazai tool inventory: %w", err)
		}
	}
	// No process, a dead one, the agent/model/effort changed, or the browser connection boolean
	// baked into the system prompt changed: replace it (text-only continuity). Anything the old
	// process already caused stays recorded under its revoked capability and is never replayed.
	c.revokeLocked()
	done := make(chan struct{})
	close(done)
	s := &session{capability: newCapability(), ids: map[string]idState{}, live: map[string]*call{}, last: done,
		kind: kind, requested: requested, model: effective, effort: effort, selectionGen: c.selectionGen,
		browserConnected: browserConnected, inventory: inventory}
	c.sess = s
	c.deps.Tools.Reset() // a new process has seen no screenshot
	opts := c.deps.Agent
	opts.SessionCapability = s.capability
	opts.Kind, opts.Model, opts.Effort = s.kind, s.model, s.effort
	opts.OpenCodeFallbackFrom = openCodeFallbackFrom
	opts.KnownTools = nil
	if s.kind != core.AgentClaude {
		opts.KnownTools = inventoryBare
	}
	opts.PromptSuffix = tools.BrowserGuidance(s.browserConnected)
	opts.Continuity = c.continuityLocked(hist)
	opts.OnInit = func(in agent.Init) error { return c.onInit(s, in) }
	c.mu.Unlock()

	a, err := c.deps.NewAgent(c.base, opts)
	if err == nil && a == nil {
		err = errors.New("no session")
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if c.sess == s {
			c.sess = nil
		}
		s.revoked = true
		return s, err
	}
	if c.sess != s || s.revoked || c.closed {
		// Revoked while starting: close it here, on this tracked worker.
		c.mu.Unlock()
		c.closeAgent(a, s.kind)
		c.mu.Lock()
		return nil, errStale
	}
	s.agent = a
	base := c.base
	c.spawnLocked(func() {
		select {
		case <-a.Done():
			c.mu.Lock()
			if c.sess == s {
				c.revokeLocked()
			}
			c.mu.Unlock()
		case <-base.Done():
		}
	})
	return s, nil
}

// onInit authorizes s's capability once the selected backend verified its tool allowlist; until
// then (and for any revoked or replaced session) tool calls are refused.
func (c *Controller) onInit(s *session, in agent.Init) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.sess != s || s.revoked {
		return errors.New("orchestrator: session is no longer current")
	}
	if s.kind == core.AgentClaude {
		if len(in.Tools) == 0 {
			return fmt.Errorf("orchestrator: %s reported no fazai tools", agentDisplayName(s.kind))
		}
		for _, t := range in.Tools {
			if name, ok := strings.CutPrefix(t, canonicalToolPrefix); !ok || name == "" {
				return fmt.Errorf("orchestrator: unexpected tool %q", t)
			}
		}
	} else {
		if s.initCalled {
			s.verified = false
			return fmt.Errorf("orchestrator: %s repeated its initialization", agentDisplayName(s.kind))
		}
		s.initCalled = true
		if len(in.Capabilities) != 1 || in.Capabilities[0] != "fazai" {
			return fmt.Errorf("orchestrator: %s did not verify fazai as its only capability", agentDisplayName(s.kind))
		}
		if err := validateCanonicalInventory(s.inventory, in.Tools); err != nil {
			return fmt.Errorf("orchestrator: %s tool inventory rejected: %w", agentDisplayName(s.kind), err)
		}
	}
	s.verified = true
	return nil
}

func (c *Controller) continuityLocked(hist int) []agent.Entry {
	msgs := c.conv.Messages
	if hist > len(msgs) {
		hist = len(msgs)
	}
	out := make([]agent.Entry, 0, hist)
	for _, m := range msgs[:hist] {
		switch m.Role {
		case core.RoleUser:
			out = append(out, agent.Entry{Role: agent.RoleUser, Text: m.Text})
		case core.RoleAssistant:
			out = append(out, agent.Entry{Role: agent.RoleAssistant, Text: m.Text})
		case core.RoleStep:
			if m.Step != nil {
				out = append(out, agent.Entry{Role: agent.RoleStep, Text: stepSummary(m.Step)})
			}
		}
	}
	return out
}

func stepSummary(s *core.Step) string {
	t := fmt.Sprintf("%s (%s)", s.Title, s.Status)
	if s.Detail != "" {
		t += ": " + s.Detail
	}
	if s.Error != "" {
		t += " — " + s.Error
	}
	return t
}

func (c *Controller) onAgentEvent(tr *turn, sub *subturn, s *session, ev agent.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.currentLocked(tr) || tr.sub != sub {
		return
	}
	switch e := ev.(type) {
	case agent.Delta:
		if e.Text == "" {
			return
		}
		tr.agentText = true
		tr.acc.WriteString(e.Text)
		c.emitLocked(core.Event{Kind: core.EvAssistantDelta, Text: e.Text})
	case agent.AssistantText:
		// The complete text wins over the deltas, whether or not they diverged.
		tr.agentText = true
		tr.acc.Reset()
		c.assistantTextLocked(tr, e.ID, e.Text)
	case agent.ForbiddenTool:
		c.forbiddenToolLocked(tr, s)
	case agent.ToolUse:
		tr.agentTool = true
	case agent.ImageLost:
		c.noticeLocked(agentDisplayName(s.kind) + " couldn't read a screenshot and goes on without it")
	case agent.ModelFallback:
		requested := e.Requested
		if requested == "" {
			requested = s.requested
		}
		if requested == "" || requested != s.requested || s.fallbackNotice || tr.fallbackNotice {
			return
		}
		s.fallbackNotice = true
		tr.fallbackNotice = true
		c.noticeLocked(modelFallbackNotice(s.kind, requested, e.Effective))
	}
}

// forbiddenToolLocked revokes every capability and admitted call of the live session and
// records its one safe step for forbidden activity. The event is empty by contract, so the step
// cannot name or describe what the backend tried to run.
func (c *Controller) forbiddenToolLocked(tr *turn, s *session) {
	if c.sess != s || s.revoked || s.active != tr || s.forbidden {
		return
	}
	s.forbidden = true
	tr.agentTool = true
	c.revokeLocked()

	var step core.Step
	c.stepSeqLocked(tr, &step)
	step.Tool = forbiddenStepTool
	step.Title = forbiddenStepTitle
	step.Status = core.StepRunning
	step.Start = c.now()
	tr.steps++
	if !tr.paused {
		c.setStateLocked(core.StateActing, "")
	}
	c.emitLocked(core.Event{Kind: core.EvStepStarted, Step: copyStep(&step)})
	step.Status = core.StepFailed
	step.Error = forbiddenStepError
	step.End = c.now()
	c.addMessageLocked(core.Message{Role: core.RoleStep, Step: &step})
	c.emitLocked(core.Event{Kind: core.EvStepFinished, Step: copyStep(&step)})
	if !tr.paused && c.state == core.StateActing {
		c.setStateLocked(core.StateThinking, "")
	}
}

// assistantTextLocked records one complete assistant message. Claude may resend a message with
// the same ID as it grows; that replaces the earlier entry instead of adding a duplicate.
func (c *Controller) assistantTextLocked(tr *turn, id, text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	if id != "" && id == tr.msgID && tr.msgIdx >= 0 && tr.msgIdx < len(c.conv.Messages) {
		m := &c.conv.Messages[tr.msgIdx]
		m.Text = text
		c.conv.Updated = c.now()
		c.convDirty = true
		c.saveConvLocked() // the grown message replaces any queued snapshot
	} else {
		c.addMessageLocked(core.Message{Role: core.RoleAssistant, Text: text})
		tr.msgID, tr.msgIdx = id, len(c.conv.Messages)-1
	}
	c.emitLocked(core.Event{Kind: core.EvAssistantMessage, Text: text})
}

// flushTextLocked turns deltas that never got their complete message into one.
func (c *Controller) flushTextLocked(tr *turn) {
	if tr.acc.Len() == 0 {
		return
	}
	t := tr.acc.String()
	tr.acc.Reset()
	c.assistantTextLocked(tr, "", t)
}

func (c *Controller) subEnded(tr *turn, sub *subturn, s *session, res agent.Result, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s != nil && c.sess == s &&
		(errors.Is(err, agent.ErrClosed) || errors.Is(err, agent.ErrForbiddenTool) || s.agent.Spent()) {
		c.revokeLocked()
	}
	if !c.currentLocked(tr) || tr.sub != sub {
		return
	}
	// A forbidden-tool event is decisive even when the interrupted backend then reports a
	// cancellation, process loss or success. In particular it must end a paused turn rather
	// than let Resume continue a security-violating conversation.
	forbidden := errors.Is(err, agent.ErrForbiddenTool) || (s != nil && s.forbidden)
	if forbidden {
		err = agent.ErrForbiddenTool
	}
	tr.cost += res.CostUSD
	if res.Model != "" {
		tr.model = res.Model
	}
	if tr.paused && !forbidden {
		return // the turn stays paused until Resume or Cancel
	}
	kind := c.settings.Agent
	if s != nil {
		kind = s.kind
	}
	switch {
	case err != nil:
		c.failLocked(tr, agentErrText(kind, err))
	case res.Cancelled:
		c.failLocked(tr, agentDisplayName(kind)+" stopped before finishing")
	default:
		c.doneLocked(tr)
	}
}

// agentDisplayName is the user-facing CLI name. Claude keeps its long-standing capitalized
// messages; the other kinds are named by their CLI command.
func agentDisplayName(kind core.AgentKind) string {
	kind = agent.NormalizeKind(kind)
	if kind == core.AgentClaude {
		return "Claude"
	}
	return string(kind)
}

func agentErrText(kind core.AgentKind, err error) string {
	var te *agent.TurnError
	name := agentDisplayName(kind)
	switch {
	case errors.Is(err, agent.ErrForbiddenTool):
		return name + " tried to use a forbidden tool, so fazai stopped it"
	case errors.As(err, &te):
		if agent.NormalizeKind(kind) == core.AgentClaude {
			return te.Error()
		}
		if te.Message == "" {
			return name + " failed (" + te.Subtype + ")"
		}
		return name + " failed: " + te.Message
	case errors.Is(err, agent.ErrClosed):
		if cause := agent.CloseCause(err); cause != "" {
			return name + " stopped unexpectedly: " + cause
		}
		return name + " stopped unexpectedly"
	}
	return name + " failed: " + err.Error()
}

// Resume continues a paused turn: once the interrupted calls, the input release and the
// original Claude Turn have finished, Claude gets an agent-only follow-up in the same turn with
// fresh screenshot grounding. Nothing partial is replayed; approvals are asked again.
func (c *Controller) Resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	tr := c.cur
	if c.closed || tr == nil || c.state != core.StatePaused || !tr.paused {
		return
	}
	if c.settings.NeedTakeover && !c.takeoverOKLocked() {
		c.noticeLocked("Takeover detection isn't working, so fazai can't continue safely. Fix it in Setup or cancel.")
		return
	}
	tr.resumeGen++
	gen := tr.resumeGen
	var waits []chan struct{}
	for _, cl := range tr.calls {
		waits = append(waits, cl.done)
	}
	if tr.release != nil {
		waits = append(waits, tr.release)
	}
	c.retryReleaseLocked()
	if c.rel.batch != nil {
		waits = append(waits, c.rel.batch.done)
	}
	old := tr.sub
	c.setStateLocked(core.StateThinking, "")
	c.spawnLocked(func() { c.resume(tr, gen, waits, old) })
}

func (c *Controller) resume(tr *turn, gen int, waits []chan struct{}, old *subturn) {
	for _, w := range waits {
		select {
		case <-w:
		case <-tr.ctx.Done():
			return
		}
	}
	c.mu.Lock()
	stale := !c.currentLocked(tr) || tr.resumeGen != gen
	c.mu.Unlock()
	if stale {
		return // paused again or ended meanwhile: leave Claude alone
	}
	if old != nil {
		old.cancel()
		select {
		case <-old.done:
		case <-tr.ctx.Done():
			return
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.currentLocked(tr) || tr.resumeGen != gen || !tr.paused {
		return
	}
	if c.rel.failed != "" {
		// Never continue while fazai may still hold a key or button.
		c.setStateLocked(core.StatePaused, c.rel.failed)
		return
	}
	if c.settings.NeedTakeover && !c.takeoverOKLocked() {
		c.setStateLocked(core.StatePaused, "Takeover detection isn't working, so fazai can't continue safely")
		return
	}
	tr.paused = false
	c.flushTextLocked(tr)
	tr.msgID, tr.msgIdx = "", -1
	c.deps.Tools.Reset()
	c.startSubLocked(tr, followUpPrefix+tr.request, len(c.conv.Messages))
}

// pauseLocked stops acting the moment the user touches the mouse or keyboard: every admitted
// call is cancelled, held input released and grounding dropped. Claude is not interrupted; its
// tool calls fail at once until Resume or Cancel.
func (c *Controller) pauseLocked(tr *turn, reason string) {
	tr.paused = true
	tr.resumeGen++
	for _, cl := range tr.calls {
		cl.cancel(errPaused)
	}
	c.deps.Tools.Reset()
	tr.release = c.releaseInputLocked()
	c.clearOverlayLocked()
	c.setStateLocked(core.StatePaused, reason)
}
