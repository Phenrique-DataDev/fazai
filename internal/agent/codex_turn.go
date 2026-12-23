package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

var (
	errCodexStartRejected      = errors.New("Codex couldn't start the turn")
	errCodexInterruptTimeout   = errors.New("Codex did not stop when asked and was ended")
	errCodexTerminalIncomplete = errors.New("Codex ended a turn with incomplete item activity")
)

const (
	codexMaxItemIDBytes = 256
	codexMaxTurnIDBytes = 256
	codexMaxTurnItems   = 1024
	codexMaxSeenTurnIDs = 1024

	codexLogsBlockedWarning          = "Codex couldn't save diagnostic logs to its local database. Run `codex doctor` for diagnostics."
	codexCodeModeHostDisabledWarning = "Code Mode is unavailable because code-mode host is disabled. Code mode will fail closed; enable `features.code_mode_host` and install `codex-code-mode-host`."
)

// codexTurnWire is the trusted shape of a Turn object reduced to the fields fazai uses. Raw
// error details, item results and all other server-controlled payloads stay out of this struct.
type codexTurnWire struct {
	id            string
	status        string
	items         []json.RawMessage
	duration      time.Duration
	hasDuration   bool
	modelNotFound bool
	errorKind     string
}

type codexTurnItemState struct {
	kind        string
	started     bool
	completed   bool
	finalText   string
	toolEmitted bool
	toolName    string
}

type codexTurnRun struct {
	session   *CodexSession
	fn        func(Event)
	ctx       context.Context
	startedAt time.Time

	startID         int64
	interruptID     int64
	turnID          string
	startAcked      bool
	startedNotified bool
	interruptAcked  bool
	terminal        *codexTurnWire
	retireTerminal  bool

	cancelled  bool
	emitEvents bool
	preflight  bool

	items          map[string]*codexTurnItemState
	rec            reconciler
	usage          Usage
	assistantBytes int64
}

func codexTurnProtocolError(reason string) error {
	return fmt.Errorf("Codex turn protocol violation: %s", reason)
}

func codexClosedTurnError(proc *rpcProcess) error {
	err := proc.closedErr()
	if cerr := proc.Close(); cerr != nil {
		return errors.Join(err, cerr)
	}
	return err
}

// Turn sends one user message on the verified ephemeral thread and streams typed events until
// the correlated terminal turn notification. Only one turn runs at a time. Cancellation uses a
// bounded turn/interrupt RPC and keeps the process warm only after both the correlated ack and
// terminal turn prove there is no active work; otherwise the process group is killed and reaped.
func (s *CodexSession) Turn(ctx context.Context, text string, fn func(Event)) (Result, error) {
	if fn == nil {
		fn = func(Event) {}
	}
	if strings.TrimSpace(text) == "" {
		return Result{}, errors.New("Codex needs a non-empty message")
	}
	select {
	case s.turnSem <- struct{}{}:
	default:
		return Result{}, ErrBusy
	}
	defer func() { <-s.turnSem }()

	select {
	case <-s.proc.Done():
		return Result{}, codexClosedTurnError(s.proc)
	default:
	}
	if s.proc.Spent() {
		return Result{}, codexClosedTurnError(s.proc)
	}
	if ctx.Err() != nil {
		return Result{Cancelled: true}, nil
	}
	msg := text
	if !s.continuityUsed {
		msg = withContinuity(s.continuity, text)
	}
	run := &codexTurnRun{
		session:    s,
		fn:         fn,
		ctx:        ctx,
		startedAt:  time.Now(),
		items:      map[string]*codexTurnItemState{},
		emitEvents: true,
	}
	run.emitSessionMetadata()
	if err := run.drainQueuedBeforeStart(s.proc.inbound); err != nil {
		return run.handleFailure(err)
	}
	turnIDLimit := s.maxSeenTurnIDs
	if turnIDLimit <= 0 {
		turnIDLimit = codexMaxSeenTurnIDs
	}
	if len(s.seenTurnIDs) >= turnIDLimit {
		err := errors.New("Codex session reached its turn-id tracking limit")
		s.proc.fail(err)
		if cerr := s.proc.Close(); cerr != nil {
			return Result{}, errors.Join(err, cerr)
		}
		return Result{}, err
	}

	run.startID = s.nextRequestID()
	params := map[string]any{
		"threadId": s.threadID,
		"input": []any{map[string]any{
			"type": "text",
			"text": msg,
		}},
		"model":          s.model,
		"approvalPolicy": "never",
		"sandboxPolicy":  map[string]any{"type": "readOnly", "networkAccess": false},
		"environments":   []any{},
		"cwd":            s.cwd,
	}
	if s.effort != "" {
		params["effort"] = s.effort
	}
	if err := s.proc.send(ctx, codexRPCRequest{ID: run.startID, Method: "turn/start", Params: params}); err != nil {
		if ctx.Err() != nil {
			res := Result{Cancelled: true, Duration: time.Since(run.startedAt)}
			if !s.proc.Spent() {
				// The write never started, so no partial turn/start can be on the wire and the
				// verified warm process is still safe to reuse.
				return res, nil
			}
			if cerr := s.proc.Close(); cerr != nil {
				return res, cerr
			}
			return res, nil
		}
		if s.proc.Spent() {
			return Result{}, codexClosedTurnError(s.proc)
		}
		return Result{}, err
	}
	return run.run()
}

func (s *CodexSession) nextRequestID() int64 {
	id := s.nextRPCID
	s.nextRPCID++
	return id
}

func (r *codexTurnRun) emitSessionMetadata() {
	s := r.session
	if !s.initSent {
		s.initSent = true
		r.fn(s.Init())
	}
	if s.fallback != nil && !s.fallbackSent {
		s.fallbackSent = true
		r.fn(ModelFallback{Requested: s.fallback.asked, Effective: s.fallback.effective})
	}
}

func (r *codexTurnRun) emit(ev Event) {
	if !r.emitEvents || r.cancelled || r.ctx.Err() != nil {
		return
	}
	r.fn(ev)
}

// accountAssistantEvents bounds the logical assistant text a turn can emit or retain. Reconciled
// Deltas are the canonical unique byte stream, including final-only text; a non-replacing
// AssistantText is only a duplicate confirmation of those bytes. A replacing AssistantText is a
// second retained version and therefore consumes budget too. The total spans every message ID.
func (r *codexTurnRun) accountAssistantEvents(events []Event) error {
	var n int64
	for _, ev := range events {
		switch ev := ev.(type) {
		case Delta:
			n += int64(len(ev.Text))
		case AssistantText:
			if ev.Replace {
				n += int64(len(ev.Text))
			}
		}
	}
	if n == 0 {
		return nil
	}
	limit := r.session.assistantTextLimit
	if limit <= 0 {
		limit = maxLineBytes
	}
	remaining := limit - r.assistantBytes
	if remaining < 0 || n > remaining {
		return r.failUnexpected("assistant text exceeded its turn budget")
	}
	r.assistantBytes += n
	return nil
}

// drainQueuedBeforeStart consumes only frames the reader has already queued between turns. It
// never waits for new output: valid late session metadata is folded into session state, while
// stale turn activity, responses and forbidden tool frames make the turn fail before any prompt
// bytes are written. The queue itself is bounded, so draining at most its capacity is a small
// constant-time preflight.
func (r *codexTurnRun) drainQueuedBeforeStart(queue <-chan rpcMessage) error {
	r.preflight = true
	defer func() { r.preflight = false }()
	for i := 0; i < inboundBuffer; i++ {
		select {
		case m, open := <-queue:
			if !open {
				return r.session.proc.closedErr()
			}
			if m.Method == "" {
				return r.failUnexpected("RPC response arrived before turn start")
			}
			if m.Method == "turn/started" {
				return r.failUnexpected("stale turn activity arrived before turn start")
			}
			if err := r.handleMessage(m, false); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	if len(queue) != 0 {
		return r.failUnexpected("inbound activity remained queued before turn start")
	}
	return nil
}

// preflightForbiddenItem verifies queued item identities before their stale turn scope is
// rejected. A well-formed native item or an MCP call whose server/name is not exactly an
// advertised fazai tool is forbidden no matter which old turn it claims; ordinary well-formed
// assistant items still fall through as protocol-scoped stale activity.
func (r *codexTurnRun) preflightForbiddenItem(raw json.RawMessage) error {
	item, err := r.validatedItem(raw)
	if err != nil {
		return err
	}
	if *item.Type != "mcpToolCall" {
		return nil
	}
	if _, approved := approvedCodexFazaiTool(*item.Server, *item.Tool, r.session.init.Tools); !approved {
		return r.failForbidden()
	}
	return nil
}

func (r *codexTurnRun) run() (Result, error) {
	for {
		if r.ctx.Err() != nil {
			return r.cancelTurn()
		}
		if r.complete() {
			return r.finish()
		}
		m, err := r.session.proc.recv(r.ctx)
		if err != nil {
			if r.ctx.Err() != nil {
				return r.cancelTurn()
			}
			if cerr := r.session.proc.Close(); cerr != nil {
				return Result{}, errors.Join(err, cerr)
			}
			return Result{}, err
		}
		if err := r.handleMessage(m, true); err != nil {
			return r.handleFailure(err)
		}
	}
}

func (r *codexTurnRun) complete() bool {
	return r.startAcked && r.terminal != nil
}

func (r *codexTurnRun) handleFailure(err error) (Result, error) {
	if errors.Is(err, errCodexStartRejected) {
		return Result{}, err
	}
	if errors.Is(err, ErrForbiddenTool) {
		// proc.fail already ran at the point the forbidden activity was seen; only after that
		// may the controller receive this deliberately empty event.
		r.fn(ForbiddenTool{})
	}
	if cerr := r.session.proc.Close(); cerr != nil {
		return Result{}, errors.Join(err, cerr)
	}
	return Result{}, err
}

func (r *codexTurnRun) failUnexpected(reason string) error {
	err := codexTurnProtocolError(reason)
	r.session.proc.fail(err)
	return err
}

func (r *codexTurnRun) failForbidden() error {
	r.session.proc.fail(ErrForbiddenTool)
	return ErrForbiddenTool
}

func (r *codexTurnRun) handleMessage(m rpcMessage, emit bool) error {
	if len(m.ID) != 0 && m.Method != "" {
		return r.failForbidden()
	}
	if m.Method == "" {
		return r.handleResponse(m, emit)
	}
	return r.handleNotification(m, emit)
}

func (r *codexTurnRun) handleResponse(m rpcMessage, emit bool) error {
	if !r.startAcked {
		if !sameCodexRPCID(m.ID, r.startID) {
			return r.failUnexpected("startup response id did not match its request")
		}
		if m.Error != nil {
			if r.turnID != "" || r.terminal != nil {
				return r.failUnexpected("turn start was rejected after turn activity")
			}
			return errCodexStartRejected
		}
		var out struct {
			Turn json.RawMessage `json:"turn"`
		}
		if !rawObject(m.Result) || json.Unmarshal(m.Result, &out) != nil || !rawObject(out.Turn) {
			return r.failUnexpected("turn start response was malformed")
		}
		turn, err := parseCodexTurn(out.Turn)
		if err != nil || turn.status != "inProgress" {
			return r.failUnexpected("turn start response did not start exactly one active turn")
		}
		if err := r.bindTurn(turn.id); err != nil {
			return err
		}
		r.startAcked = true
		r.session.continuityUsed = true
		return r.observeTurnItems(turn, false, emit)
	}
	if r.interruptID != 0 && !r.interruptAcked {
		if !sameCodexRPCID(m.ID, r.interruptID) {
			return r.failUnexpected("interrupt response id did not match its request")
		}
		if m.Error != nil {
			return r.failUnexpected("turn interrupt was rejected")
		}
		if !rawObject(m.Result) {
			return r.failUnexpected("turn interrupt ack was malformed")
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(m.Result, &fields) != nil || len(fields) != 0 {
			return r.failUnexpected("turn interrupt ack was not an empty object")
		}
		r.interruptAcked = true
		return nil
	}
	return r.failUnexpected("unexpected response")
}

func (r *codexTurnRun) bindTurn(id string) error {
	if id == "" {
		return r.failUnexpected("turn id was empty")
	}
	if len(id) > codexMaxTurnIDBytes {
		return r.failUnexpected("turn id was too long")
	}
	if r.turnID != "" {
		if r.turnID != id {
			return r.failUnexpected("activity named a different turn")
		}
		return nil
	}
	if _, seen := r.session.seenTurnIDs[id]; seen {
		return r.failUnexpected("server reused a previous turn id")
	}
	limit := r.session.maxSeenTurnIDs
	if limit <= 0 {
		limit = codexMaxSeenTurnIDs
	}
	if len(r.session.seenTurnIDs) >= limit {
		return r.failUnexpected("turn id tracking capacity was exhausted")
	}
	r.session.seenTurnIDs[id] = struct{}{}
	r.turnID = id
	return nil
}

func (r *codexTurnRun) requireTurn(threadID, turnID string) error {
	if threadID != r.session.threadID {
		return r.failUnexpected("activity named a different thread")
	}
	if r.turnID == "" {
		return r.failUnexpected("turn activity arrived before its turn was known")
	}
	if turnID != r.turnID {
		return r.failUnexpected("activity named a different turn")
	}
	return nil
}

func parseCodexTurn(raw json.RawMessage) (codexTurnWire, error) {
	var wire struct {
		ID          *string         `json:"id"`
		Status      *string         `json:"status"`
		Items       json.RawMessage `json:"items"`
		ItemsView   json.RawMessage `json:"itemsView"`
		DurationMS  json.RawMessage `json:"durationMs"`
		Error       json.RawMessage `json:"error"`
		ClientTurn  json.RawMessage `json:"clientTurnId"`
		RootTurn    json.RawMessage `json:"rootTurnId"`
		StartedAt   json.RawMessage `json:"startedAt"`
		CompletedAt json.RawMessage `json:"completedAt"`
	}
	if !rawObject(raw) || json.Unmarshal(raw, &wire) != nil || wire.ID == nil || wire.Status == nil || !rawNonNullArray(wire.Items) {
		return codexTurnWire{}, errors.New("malformed turn")
	}
	if *wire.ID == "" {
		return codexTurnWire{}, errors.New("empty turn id")
	}
	if _, _, ok := rawNullableString(wire.ClientTurn); !ok {
		return codexTurnWire{}, errors.New("malformed client turn id")
	}
	if _, _, ok := rawNullableString(wire.RootTurn); !ok {
		return codexTurnWire{}, errors.New("malformed root turn id")
	}
	if _, _, ok := rawNullableInt64(wire.StartedAt); !ok {
		return codexTurnWire{}, errors.New("malformed turn start time")
	}
	if _, _, ok := rawNullableInt64(wire.CompletedAt); !ok {
		return codexTurnWire{}, errors.New("malformed turn completion time")
	}
	switch *wire.Status {
	case "inProgress", "completed", "interrupted", "failed":
	default:
		return codexTurnWire{}, errors.New("unknown turn status")
	}
	var items []json.RawMessage
	if json.Unmarshal(wire.Items, &items) != nil || items == nil {
		return codexTurnWire{}, errors.New("malformed turn items")
	}
	out := codexTurnWire{id: *wire.ID, status: *wire.Status, items: items}
	if view, present, ok := rawNullableString(wire.ItemsView); !ok {
		return codexTurnWire{}, errors.New("malformed turn items view")
	} else if present {
		switch view {
		case "notLoaded", "summary", "full":
		default:
			return codexTurnWire{}, errors.New("unknown turn items view")
		}
	}
	if ms, present, ok := rawNullableInt64(wire.DurationMS); !ok || ms < 0 || ms > math.MaxInt64/int64(time.Millisecond) {
		return codexTurnWire{}, errors.New("malformed turn duration")
	} else if present {
		out.duration = time.Duration(ms) * time.Millisecond
		out.hasDuration = true
	}
	if len(bytes.TrimSpace(wire.Error)) != 0 && !rawIsNull(wire.Error) {
		if out.status == "inProgress" || out.status == "completed" {
			return codexTurnWire{}, errors.New("non-failed turn carried an error")
		}
		var turnErr struct {
			Message        *string         `json:"message"`
			CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
		}
		if !rawObject(wire.Error) || json.Unmarshal(wire.Error, &turnErr) != nil || turnErr.Message == nil {
			return codexTurnWire{}, errors.New("malformed turn error")
		}
		var info string
		if json.Unmarshal(turnErr.CodexErrorInfo, &info) == nil {
			out.errorKind = info
			out.modelNotFound = out.status == "failed" && info == "modelNotFound"
		}
	}
	return out, nil
}

func rawNullableInt64(raw json.RawMessage) (value int64, present bool, ok bool) {
	if len(bytes.TrimSpace(raw)) == 0 || rawIsNull(raw) {
		return 0, false, true
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false, false
	}
	return value, true, true
}

func parseTurnEnvelope(raw json.RawMessage) (threadID string, turn codexTurnWire, ok bool) {
	var p struct {
		ThreadID *string         `json:"threadId"`
		Turn     json.RawMessage `json:"turn"`
	}
	if json.Unmarshal(raw, &p) != nil || p.ThreadID == nil || !rawObject(p.Turn) {
		return "", codexTurnWire{}, false
	}
	turn, err := parseCodexTurn(p.Turn)
	if err != nil {
		return "", codexTurnWire{}, false
	}
	return *p.ThreadID, turn, true
}

func parseCodexErrorNotification(raw json.RawMessage) (threadID, turnID string, ok bool) {
	var p struct {
		ThreadID  *string         `json:"threadId"`
		TurnID    *string         `json:"turnId"`
		WillRetry *bool           `json:"willRetry"`
		Error     json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &p) != nil || p.ThreadID == nil || p.TurnID == nil || p.WillRetry == nil || !rawObject(p.Error) {
		return "", "", false
	}
	var turnErr struct {
		Message        *string         `json:"message"`
		CodexErrorInfo json.RawMessage `json:"codexErrorInfo"`
	}
	if json.Unmarshal(p.Error, &turnErr) != nil || turnErr.Message == nil {
		return "", "", false
	}
	info := bytes.TrimSpace(turnErr.CodexErrorInfo)
	if len(info) != 0 && !rawIsNull(info) && info[0] != '"' && info[0] != '{' {
		return "", "", false
	}
	return *p.ThreadID, *p.TurnID, true
}

func (r *codexTurnRun) handleNotification(m rpcMessage, emit bool) error {
	if !rawObject(m.Params) {
		return r.failUnexpected(codexMalformedTurnNotificationReason(m.Method))
	}
	switch m.Method {
	case "thread/started":
		return r.handleLateThreadStarted(m.Params)
	case "thread/status/changed":
		return r.handleThreadStatus(m.Params)
	case "mcpServer/startupStatus/updated":
		return r.handleLateMCPStartup(m.Params)
	case "account/updated":
		if !validCodexAccountUpdate(m.Params) {
			return r.failUnexpected("account update was not valid managed ChatGPT metadata")
		}
		return nil
	case "account/rateLimits/updated":
		if !validCodexRateLimitsUpdate(m.Params) {
			return r.failUnexpected("rate-limit update was malformed")
		}
		return nil
	case codexRemoteControlStatusChanged:
		if !validCodexRemoteControlDisabled(m.Params) {
			return r.failUnexpected(codexRemoteControlDisabledRejection)
		}
		return nil
	case "thread/tokenUsage/updated":
		return r.handleTokenUsage(m.Params)
	case "warning":
		return r.handleWarning(m.Params)
	case "turn/moderationMetadata":
		return r.handleTurnModerationMetadata(m.Params)
	case "error":
		threadID, turnID, ok := parseCodexErrorNotification(m.Params)
		if !ok {
			return r.failUnexpected("error notification was malformed")
		}
		return r.requireTurn(threadID, turnID)
	case "turn/started":
		threadID, turn, ok := parseTurnEnvelope(m.Params)
		if !ok || threadID != r.session.threadID || turn.status != "inProgress" {
			return r.failUnexpected("turn started notification was malformed")
		}
		if r.startedNotified {
			return r.failUnexpected("turn started notification was repeated")
		}
		if err := r.bindTurn(turn.id); err != nil {
			return err
		}
		r.startedNotified = true
		return r.observeTurnItems(turn, false, emit)
	case "turn/completed":
		threadID, turn, ok := parseTurnEnvelope(m.Params)
		if !ok {
			return r.failUnexpected("turn completed notification was malformed")
		}
		if err := r.requireTurn(threadID, turn.id); err != nil {
			return err
		}
		if r.terminal != nil {
			return r.failUnexpected("turn completed notification was repeated")
		}
		if turn.status == "inProgress" {
			return r.failUnexpected("turn completion was not terminal")
		}
		if err := r.observeTurnItems(turn, true, emit); err != nil {
			return err
		}
		incomplete := r.hasIncompleteEffectItems()
		if turn.status == "completed" && incomplete {
			return r.failUnexpected("completed turn left tool or assistant items active")
		}
		// The terminal object is proof of state only after its validated items have been
		// folded into the bounded item states. Never retain their raw arguments or results.
		turn.items = nil
		r.retireTerminal = incomplete
		r.terminal = &turn
		return nil
	case "item/started", "item/completed":
		var p struct {
			ThreadID          *string         `json:"threadId"`
			TurnID            *string         `json:"turnId"`
			Item              json.RawMessage `json:"item"`
			StartedAtMS       *int64          `json:"startedAtMs"`
			CompletedAtMS     *int64          `json:"completedAtMs"`
			ContentTokenCount json.RawMessage `json:"contentTokenCount"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ThreadID == nil || p.TurnID == nil || !rawObject(p.Item) {
			return r.failUnexpected("item notification was malformed")
		}
		if m.Method == "item/started" && p.StartedAtMS == nil {
			return r.failUnexpected("item notification was malformed")
		}
		if m.Method == "item/completed" && p.CompletedAtMS == nil {
			return r.failUnexpected("item notification was malformed")
		}
		if tokens, present, ok := rawNullableInt64(p.ContentTokenCount); !ok || (present && tokens < 0) {
			return r.failUnexpected("item completion token metadata was malformed")
		}
		if r.preflight {
			if err := r.preflightForbiddenItem(p.Item); err != nil {
				return err
			}
		}
		if err := r.requireTurn(*p.ThreadID, *p.TurnID); err != nil {
			return err
		}
		if r.terminal != nil {
			return r.failUnexpected("item activity arrived after the terminal turn")
		}
		if m.Method == "item/started" {
			return r.itemStarted(p.Item, emit)
		}
		return r.itemCompleted(p.Item, emit)
	case "item/agentMessage/delta":
		var p struct {
			ThreadID *string `json:"threadId"`
			TurnID   *string `json:"turnId"`
			ItemID   *string `json:"itemId"`
			Delta    *string `json:"delta"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ThreadID == nil || p.TurnID == nil || p.ItemID == nil || p.Delta == nil {
			return r.failUnexpected("assistant delta was malformed")
		}
		if err := r.requireTurn(*p.ThreadID, *p.TurnID); err != nil {
			return err
		}
		st := r.items[*p.ItemID]
		if st == nil || st.kind != "agentMessage" || !st.started || st.completed {
			return r.failUnexpected("assistant delta was out of order")
		}
		if *p.Delta != "" {
			ev := r.rec.delta(*p.Delta)
			if err := r.accountAssistantEvents([]Event{ev}); err != nil {
				return err
			}
			r.emit(ev)
		}
		return nil
	case "item/plan/delta", "item/reasoning/textDelta", "item/reasoning/summaryTextDelta", "item/reasoning/summaryPartAdded":
		return r.handleHarmlessItemDelta(m.Method, m.Params)
	case "turn/plan/updated":
		return r.handleTurnPlan(m.Params)
	case "thread/compacted":
		var p struct {
			ThreadID *string `json:"threadId"`
			TurnID   *string `json:"turnId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ThreadID == nil || p.TurnID == nil {
			return r.failUnexpected("context compaction notification was malformed")
		}
		return r.requireTurn(*p.ThreadID, *p.TurnID)
	case "item/commandExecution/outputDelta", "item/commandExecution/terminalInteraction",
		"item/fileChange/outputDelta", "item/fileChange/patchUpdated", "item/mcpToolCall/progress",
		"item/autoApprovalReview/started", "item/autoApprovalReview/completed":
		return r.failForbidden()
	default:
		return r.failUnexpected(codexUnexpectedTurnNotificationReason(m.Method))
	}
}

func codexMalformedTurnNotificationReason(method string) string {
	if token, ok := codexMethodDiagnostic(method); ok {
		return "notification was malformed: " + token
	}
	return "notification was malformed"
}

func codexUnexpectedTurnNotificationReason(method string) string {
	if token, ok := codexMethodDiagnostic(method); ok {
		return "server sent an unexpected notification: " + token
	}
	return "server sent an unexpected notification"
}

func (r *codexTurnRun) handleLateThreadStarted(params json.RawMessage) error {
	var p struct {
		Thread json.RawMessage `json:"thread"`
	}
	if json.Unmarshal(params, &p) != nil || !rawObject(p.Thread) {
		return r.failUnexpected("late thread startup notification was malformed")
	}
	var th struct {
		ID *string `json:"id"`
	}
	if json.Unmarshal(p.Thread, &th) != nil || th.ID == nil || *th.ID != r.session.threadID {
		return r.failUnexpected("late thread startup notification named another thread")
	}
	return nil
}

func (r *codexTurnRun) handleThreadStatus(params json.RawMessage) error {
	var p struct {
		ThreadID *string         `json:"threadId"`
		Status   json.RawMessage `json:"status"`
	}
	if json.Unmarshal(params, &p) != nil || p.ThreadID == nil || *p.ThreadID != r.session.threadID || !rawObject(p.Status) {
		return r.failUnexpected("thread status notification was malformed")
	}
	var st struct {
		Type        *string         `json:"type"`
		ActiveFlags json.RawMessage `json:"activeFlags"`
	}
	if json.Unmarshal(p.Status, &st) != nil || st.Type == nil {
		return r.failUnexpected("thread status notification was malformed")
	}
	switch *st.Type {
	case "idle":
		return nil
	case "active":
		if !rawNonNullArray(st.ActiveFlags) || !rawEmptyArray(st.ActiveFlags) {
			return r.failUnexpected("thread was waiting for unsupported input")
		}
		return nil
	default:
		return r.failUnexpected("thread entered an unexpected status")
	}
}

// decodeCodexStrictObject reads one complete top-level object without accepting duplicate keys.
// It is scoped to rare notifications whose correlation keys decide whether a frame is inert; the
// rest of the protocol keeps its existing typed decoding.
func decodeCodexStrictObject(params json.RawMessage) (map[string]json.RawMessage, bool) {
	raw := bytes.TrimSpace(params)
	if len(raw) == 0 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	open, ok := tok.(json.Delim)
	if !ok || open != '{' {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyToken.(string)
		if !ok {
			return nil, false
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		fields[key] = value
	}
	tok, err = dec.Token()
	if err != nil {
		return nil, false
	}
	closeObject, ok := tok.(json.Delim)
	if !ok || closeObject != '}' || dec.InputOffset() != int64(len(raw)) {
		return nil, false
	}
	return fields, true
}

// handleWarning admits the one inert 0.177.4 code-mode lifecycle warning that can precede the
// turn/start response. The warning text itself is server-controlled, so only the exact upstream
// literal is accepted; every byte of params is then discarded.
func (r *codexTurnRun) handleWarning(params json.RawMessage) error {
	// Codex sends this one once, at any time: between turns, too.
	if r.session.logsBlocked && isCodexLogsBlockedWarning(params) {
		return nil
	}
	fields, ok := decodeCodexStrictObject(params)
	if !ok {
		return r.failUnexpected("warning notification was malformed")
	}
	messageRaw, present := fields["message"]
	if !present {
		return r.failUnexpected("warning notification was malformed")
	}
	var message *string
	if json.Unmarshal(messageRaw, &message) != nil || message == nil {
		return r.failUnexpected("warning notification was malformed")
	}
	threadID, scoped, ok := rawNullableString(fields["threadId"])
	if !ok {
		return r.failUnexpected("warning notification was malformed")
	}
	if scoped && threadID != r.session.threadID {
		return r.failUnexpected("warning named another thread")
	}
	if *message != codexCodeModeHostDisabledWarning {
		return r.failUnexpected("server sent an unexpected warning")
	}
	if r.preflight {
		return r.failUnexpected("stale warning arrived before turn start")
	}
	if r.terminal != nil {
		return r.failUnexpected("warning arrived after the terminal turn")
	}
	return nil
}

// isCodexLogsBlockedWarning recognizes the warning Codex sends when it first fails to write its log
// database, which is what blockCodexLogs is for.
func isCodexLogsBlockedWarning(params json.RawMessage) bool {
	fields, ok := decodeCodexStrictObject(params)
	if !ok {
		return false
	}
	_, scoped, ok := rawNullableString(fields["threadId"])
	if !ok || scoped {
		return false
	}
	message, present, ok := rawNullableString(fields["message"])
	return ok && present && message == codexLogsBlockedWarning
}

// handleTurnModerationMetadata correlates and discards moderation metadata. The schema allows
// any metadata value, but none of it is a fazai trust signal and it must never reach events,
// errors or retained state.
func (r *codexTurnRun) handleTurnModerationMetadata(params json.RawMessage) error {
	fields, ok := decodeCodexStrictObject(params)
	if !ok {
		return r.failUnexpected("turn/moderationMetadata was malformed")
	}
	metadata, metadataPresent := fields["metadata"]
	threadRaw, threadPresent := fields["threadId"]
	turnRaw, turnPresent := fields["turnId"]
	if !metadataPresent || !threadPresent || !turnPresent || len(bytes.TrimSpace(metadata)) == 0 {
		return r.failUnexpected("turn/moderationMetadata was malformed")
	}
	var threadID, turnID *string
	if json.Unmarshal(threadRaw, &threadID) != nil || threadID == nil ||
		json.Unmarshal(turnRaw, &turnID) != nil || turnID == nil {
		return r.failUnexpected("turn/moderationMetadata was malformed")
	}
	if err := r.requireTurn(*threadID, *turnID); err != nil {
		return err
	}
	if r.terminal != nil {
		return r.failUnexpected("turn/moderationMetadata arrived after the terminal turn")
	}
	return nil
}

func (r *codexTurnRun) handleLateMCPStartup(params json.RawMessage) error {
	var p struct {
		Name          *string         `json:"name"`
		Status        *string         `json:"status"`
		ThreadID      json.RawMessage `json:"threadId"`
		EnvironmentID json.RawMessage `json:"environmentId"`
	}
	if json.Unmarshal(params, &p) != nil || p.Name == nil || p.Status == nil {
		return r.failUnexpected("MCP startup notification was malformed")
	}
	if *p.Name != mcpServerName {
		return r.failUnexpected("an unexpected MCP server started")
	}
	switch *p.Status {
	case "starting", "ready":
	default:
		return r.failUnexpected("the fazai MCP server did not remain ready")
	}
	if len(bytes.TrimSpace(p.EnvironmentID)) != 0 && !rawIsNull(p.EnvironmentID) {
		return r.failUnexpected("MCP startup used an environment registration")
	}
	if threadID, present, ok := rawNullableString(p.ThreadID); !ok || (present && threadID != r.session.threadID) {
		return r.failUnexpected("MCP startup notification named another thread")
	}
	return nil
}

func (r *codexTurnRun) handleTokenUsage(params json.RawMessage) error {
	var p struct {
		ThreadID   *string         `json:"threadId"`
		TurnID     *string         `json:"turnId"`
		TokenUsage json.RawMessage `json:"tokenUsage"`
	}
	if json.Unmarshal(params, &p) != nil || p.ThreadID == nil || p.TurnID == nil || !rawObject(p.TokenUsage) {
		return r.failUnexpected("token usage notification was malformed")
	}
	if *p.ThreadID != r.session.threadID {
		return r.failUnexpected("token usage named another thread")
	}
	current := r.turnID != "" && *p.TurnID == r.turnID
	late := r.session.lastTurnID != "" && *p.TurnID == r.session.lastTurnID
	if !current && !late {
		return r.failUnexpected("token usage named another turn")
	}
	usage, err := parseCodexTokenUsage(p.TokenUsage)
	if err != nil {
		return r.failUnexpected("token usage notification was malformed")
	}
	delta, err := codexTokenBreakdownDelta(usage.total, r.session.usageTotal)
	if err != nil {
		return r.failUnexpected("token usage notification was inconsistent")
	}
	r.session.usageTotal = usage.total
	if current {
		if err := addCodexUsage(&r.usage, codexUsageForBreakdown(delta)); err != nil {
			return r.failUnexpected("token usage overflowed")
		}
	}
	return nil
}

// codexTokenBreakdown is one Codex usage increment or cumulative snapshot. In Codex's
// Responses API accounting inputTokens includes both cachedInputTokens and
// cacheWriteInputTokens; Usage.InputTokens is the remaining ordinary input so cache traffic is
// not double-counted alongside the Claude-shaped cache fields.
type codexTokenBreakdown struct {
	inputTokens           int64
	cachedInputTokens     int64
	cacheWriteInputTokens int64
	outputTokens          int64
	reasoningOutputTokens int64
	totalTokens           int64
}

type codexThreadTokenUsage struct {
	total codexTokenBreakdown
}

func parseCodexTokenBreakdown(raw json.RawMessage) (codexTokenBreakdown, error) {
	var wire struct {
		InputTokens           *int64 `json:"inputTokens"`
		CachedInputTokens     *int64 `json:"cachedInputTokens"`
		CacheWriteInputTokens *int64 `json:"cacheWriteInputTokens"`
		OutputTokens          *int64 `json:"outputTokens"`
		ReasoningOutputTokens *int64 `json:"reasoningOutputTokens"`
		TotalTokens           *int64 `json:"totalTokens"`
	}
	if !rawObject(raw) || json.Unmarshal(raw, &wire) != nil || wire.InputTokens == nil || wire.CachedInputTokens == nil || wire.OutputTokens == nil || wire.ReasoningOutputTokens == nil || wire.TotalTokens == nil {
		return codexTokenBreakdown{}, errors.New("malformed token breakdown")
	}
	cacheWrite := int64(0)
	if wire.CacheWriteInputTokens != nil {
		cacheWrite = *wire.CacheWriteInputTokens
	}
	out := codexTokenBreakdown{
		inputTokens:           *wire.InputTokens,
		cachedInputTokens:     *wire.CachedInputTokens,
		cacheWriteInputTokens: cacheWrite,
		outputTokens:          *wire.OutputTokens,
		reasoningOutputTokens: *wire.ReasoningOutputTokens,
		totalTokens:           *wire.TotalTokens,
	}
	values := []int64{out.inputTokens, out.cachedInputTokens, out.cacheWriteInputTokens, out.outputTokens, out.reasoningOutputTokens, out.totalTokens}
	for _, v := range values {
		if v < 0 {
			return codexTokenBreakdown{}, errors.New("negative token usage")
		}
	}
	if out.cacheWriteInputTokens > out.inputTokens || out.cachedInputTokens > out.inputTokens-out.cacheWriteInputTokens {
		return codexTokenBreakdown{}, errors.New("cache token usage exceeded input usage")
	}
	return out, nil
}

// parseCodexTokenUsage validates both halves of the notification. last is only the newest
// response increment and is reused verbatim by rate-limit-only and post-compaction estimate
// refreshes, so it cannot be summed as turn usage. total is thread-cumulative and is the only
// usage counter exposed on the wire; Codex keeps exact per-turn usage server-side but does not
// publish it in this notification. The runner therefore accounts deltas of correlated total
// snapshots. Context-window failure recovery is the one upstream reset of total: it replaces
// every measured component with zero and keeps only totalTokens as the window fill.
func parseCodexTokenUsage(raw json.RawMessage) (codexThreadTokenUsage, error) {
	var u struct {
		Last               json.RawMessage `json:"last"`
		Total              json.RawMessage `json:"total"`
		ModelContextWindow json.RawMessage `json:"modelContextWindow"`
	}
	if json.Unmarshal(raw, &u) != nil || len(bytes.TrimSpace(u.Last)) == 0 || len(bytes.TrimSpace(u.Total)) == 0 {
		return codexThreadTokenUsage{}, errors.New("malformed token usage")
	}
	if _, err := parseCodexTokenBreakdown(u.Last); err != nil {
		return codexThreadTokenUsage{}, err
	}
	total, err := parseCodexTokenBreakdown(u.Total)
	if err != nil {
		return codexThreadTokenUsage{}, err
	}
	if window, present, ok := rawNullableInt64(u.ModelContextWindow); !ok || (present && window < 0) {
		return codexThreadTokenUsage{}, errors.New("malformed token context window")
	}
	return codexThreadTokenUsage{total: total}, nil
}

func codexSyntheticUsageReset(b codexTokenBreakdown) bool {
	return b.inputTokens == 0 && b.cachedInputTokens == 0 && b.cacheWriteInputTokens == 0 &&
		b.outputTokens == 0 && b.reasoningOutputTokens == 0
}

func codexTokenBreakdownDelta(total, previous codexTokenBreakdown) (codexTokenBreakdown, error) {
	if codexSyntheticUsageReset(total) {
		return codexTokenBreakdown{}, nil
	}
	if total.inputTokens < previous.inputTokens || total.cachedInputTokens < previous.cachedInputTokens ||
		total.cacheWriteInputTokens < previous.cacheWriteInputTokens || total.outputTokens < previous.outputTokens ||
		total.reasoningOutputTokens < previous.reasoningOutputTokens || total.totalTokens < previous.totalTokens {
		return codexTokenBreakdown{}, errors.New("token usage regressed")
	}
	delta := codexTokenBreakdown{
		inputTokens:           total.inputTokens - previous.inputTokens,
		cachedInputTokens:     total.cachedInputTokens - previous.cachedInputTokens,
		cacheWriteInputTokens: total.cacheWriteInputTokens - previous.cacheWriteInputTokens,
		outputTokens:          total.outputTokens - previous.outputTokens,
		reasoningOutputTokens: total.reasoningOutputTokens - previous.reasoningOutputTokens,
		totalTokens:           total.totalTokens - previous.totalTokens,
	}
	if delta.cacheWriteInputTokens > delta.inputTokens || delta.cachedInputTokens > delta.inputTokens-delta.cacheWriteInputTokens {
		return codexTokenBreakdown{}, errors.New("token usage cache delta exceeded input")
	}
	return delta, nil
}

func codexUsageForBreakdown(b codexTokenBreakdown) Usage {
	return Usage{
		InputTokens:              b.inputTokens - b.cachedInputTokens - b.cacheWriteInputTokens,
		CacheReadInputTokens:     b.cachedInputTokens,
		CacheCreationInputTokens: b.cacheWriteInputTokens,
		OutputTokens:             b.outputTokens,
	}
}

func addCodexUsage(total *Usage, last Usage) error {
	values := []struct {
		total *int64
		last  int64
	}{
		{&total.InputTokens, last.InputTokens},
		{&total.CacheReadInputTokens, last.CacheReadInputTokens},
		{&total.CacheCreationInputTokens, last.CacheCreationInputTokens},
		{&total.OutputTokens, last.OutputTokens},
	}
	for _, v := range values {
		if v.last > math.MaxInt64-*v.total {
			return errors.New("token usage overflow")
		}
	}
	for _, v := range values {
		*v.total += v.last
	}
	return nil
}

func (r *codexTurnRun) handleHarmlessItemDelta(method string, params json.RawMessage) error {
	var p struct {
		ThreadID     *string `json:"threadId"`
		TurnID       *string `json:"turnId"`
		ItemID       *string `json:"itemId"`
		Delta        *string `json:"delta"`
		ContentIndex *int64  `json:"contentIndex"`
		SummaryIndex *int64  `json:"summaryIndex"`
	}
	if json.Unmarshal(params, &p) != nil || p.ThreadID == nil || p.TurnID == nil || p.ItemID == nil {
		return r.failUnexpected("harmless item delta was malformed")
	}
	if method != "item/reasoning/summaryPartAdded" && p.Delta == nil {
		return r.failUnexpected("harmless item delta was malformed")
	}
	switch method {
	case "item/reasoning/textDelta":
		if p.ContentIndex == nil {
			return r.failUnexpected("harmless item delta was malformed")
		}
	case "item/reasoning/summaryTextDelta", "item/reasoning/summaryPartAdded":
		if p.SummaryIndex == nil {
			return r.failUnexpected("harmless item delta was malformed")
		}
	}
	if p.ContentIndex != nil && *p.ContentIndex < 0 || p.SummaryIndex != nil && *p.SummaryIndex < 0 {
		return r.failUnexpected("harmless item delta had a negative index")
	}
	if err := r.requireTurn(*p.ThreadID, *p.TurnID); err != nil {
		return err
	}
	st := r.items[*p.ItemID]
	want := "reasoning"
	if method == "item/plan/delta" {
		want = "plan"
	}
	if st == nil || st.kind != want || !st.started || st.completed {
		return r.failUnexpected("harmless item delta was out of order")
	}
	return nil
}

func (r *codexTurnRun) handleTurnPlan(params json.RawMessage) error {
	var p struct {
		ThreadID    *string         `json:"threadId"`
		TurnID      *string         `json:"turnId"`
		Explanation json.RawMessage `json:"explanation"`
		Plan        json.RawMessage `json:"plan"`
	}
	if json.Unmarshal(params, &p) != nil || p.ThreadID == nil || p.TurnID == nil || !rawNonNullArray(p.Plan) {
		return r.failUnexpected("turn plan update was malformed")
	}
	if err := r.requireTurn(*p.ThreadID, *p.TurnID); err != nil {
		return err
	}
	if _, _, ok := rawNullableString(p.Explanation); !ok {
		return r.failUnexpected("turn plan update was malformed")
	}
	var steps []struct {
		Status *string `json:"status"`
		Step   *string `json:"step"`
	}
	if json.Unmarshal(p.Plan, &steps) != nil || steps == nil {
		return r.failUnexpected("turn plan update was malformed")
	}
	for _, step := range steps {
		if step.Status == nil || step.Step == nil {
			return r.failUnexpected("turn plan update was malformed")
		}
		switch *step.Status {
		case "pending", "inProgress", "completed":
		default:
			return r.failUnexpected("turn plan update was malformed")
		}
	}
	return nil
}

type codexItemWire struct {
	Type *string `json:"type"`
	ID   *string `json:"id"`

	Text    json.RawMessage `json:"text"`
	Content json.RawMessage `json:"content"`
	Summary json.RawMessage `json:"summary"`

	Server    *string         `json:"server"`
	Tool      *string         `json:"tool"`
	Status    *string         `json:"status"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`

	EnvironmentID     json.RawMessage `json:"environmentId"`
	PluginID          json.RawMessage `json:"pluginId"`
	AppContext        json.RawMessage `json:"appContext"`
	MCPAppResourceURI json.RawMessage `json:"mcpAppResourceUri"`
	MCPAppUI          json.RawMessage `json:"mcpAppUi"`
	DurationMS        json.RawMessage `json:"durationMs"`
	ReadOnlyHint      json.RawMessage `json:"readOnlyHint"`

	Delivery       json.RawMessage `json:"delivery"`
	MemoryCitation json.RawMessage `json:"memoryCitation"`
	Moderation     json.RawMessage `json:"moderation"`
	Phase          json.RawMessage `json:"phase"`
	Questions      json.RawMessage `json:"questions"`
	ClientID       json.RawMessage `json:"clientId"`
	StartedAtMS    json.RawMessage `json:"startedAtMs"`
	CompletedAtMS  json.RawMessage `json:"completedAtMs"`
}

func decodeCodexItem(raw json.RawMessage) (codexItemWire, error) {
	var item codexItemWire
	if !rawObject(raw) || json.Unmarshal(raw, &item) != nil || item.Type == nil || item.ID == nil || *item.ID == "" || len(*item.ID) > codexMaxItemIDBytes {
		return codexItemWire{}, errors.New("malformed item")
	}
	if _, _, ok := rawNullableInt64(item.StartedAtMS); !ok {
		return codexItemWire{}, errors.New("malformed item")
	}
	if _, _, ok := rawNullableInt64(item.CompletedAtMS); !ok {
		return codexItemWire{}, errors.New("malformed item")
	}
	return item, nil
}

func forbiddenCodexItemType(typ string) bool {
	switch typ {
	case "userMessage", "agentMessage", "reasoning", "plan", "contextCompaction", "mcpToolCall":
		return false
	default:
		return true
	}
}

func validateCodexItem(item codexItemWire) (forbidden bool, err error) {
	typ := *item.Type
	if forbiddenCodexItemType(typ) {
		return true, nil
	}
	switch typ {
	case "userMessage":
		return false, validateCodexUserItem(item)
	case "agentMessage":
		return false, validateCodexAgentItem(item)
	case "reasoning":
		if len(bytes.TrimSpace(item.Content)) != 0 && !rawStringArray(item.Content) {
			return false, errors.New("malformed reasoning item")
		}
		if len(bytes.TrimSpace(item.Summary)) != 0 && !rawStringArray(item.Summary) {
			return false, errors.New("malformed reasoning item")
		}
		return false, nil
	case "plan":
		var text string
		if len(bytes.TrimSpace(item.Text)) == 0 || json.Unmarshal(item.Text, &text) != nil {
			return false, errors.New("malformed plan item")
		}
		return false, nil
	case "contextCompaction":
		return false, nil
	case "mcpToolCall":
		return false, validateCodexMCPItem(item)
	}
	return true, nil
}

func validateCodexUserItem(item codexItemWire) error {
	if _, _, ok := rawNullableString(item.ClientID); !ok {
		return errors.New("malformed user item")
	}
	if !rawNonNullArray(item.Content) {
		return errors.New("malformed user item")
	}
	var parts []struct {
		Type         *string         `json:"type"`
		Text         *string         `json:"text"`
		TextElements json.RawMessage `json:"text_elements"`
	}
	if json.Unmarshal(item.Content, &parts) != nil || parts == nil {
		return errors.New("malformed user item")
	}
	for _, part := range parts {
		if part.Type == nil || *part.Type != "text" || part.Text == nil {
			return errors.New("user item carried non-text input")
		}
		if len(bytes.TrimSpace(part.TextElements)) != 0 && !rawNonNullArray(part.TextElements) {
			return errors.New("malformed user item")
		}
	}
	return nil
}

func validateCodexAgentItem(item codexItemWire) error {
	var text string
	if len(bytes.TrimSpace(item.Text)) == 0 || json.Unmarshal(item.Text, &text) != nil {
		return errors.New("malformed assistant item")
	}
	if len(bytes.TrimSpace(item.Delivery)) != 0 && !rawIsNull(item.Delivery) {
		return errors.New("assistant item used unsupported delivery")
	}
	if len(bytes.TrimSpace(item.MemoryCitation)) != 0 && !rawIsNull(item.MemoryCitation) {
		return errors.New("assistant item used disabled memory metadata")
	}
	phases := map[string]bool{"commentary": true, "partial_answer": true, "final_answer": true}
	if !rawNullableEnum(item.Phase, phases) {
		return errors.New("assistant item had malformed phase metadata")
	}
	if len(bytes.TrimSpace(item.Questions)) != 0 && !rawIsNull(item.Questions) && !rawEmptyArray(item.Questions) {
		return errors.New("assistant item requested unsupported input")
	}
	if len(bytes.TrimSpace(item.Moderation)) != 0 && !rawIsNull(item.Moderation) {
		var moderation struct {
			Moderated *bool `json:"moderated"`
		}
		if !rawObject(item.Moderation) || json.Unmarshal(item.Moderation, &moderation) != nil || moderation.Moderated == nil {
			return errors.New("assistant item had malformed moderation metadata")
		}
	}
	return nil
}

func validateCodexMCPItem(item codexItemWire) error {
	if item.Server == nil || item.Tool == nil || item.Status == nil || len(bytes.TrimSpace(item.Arguments)) == 0 {
		return errors.New("malformed MCP tool item")
	}
	switch *item.Status {
	case "inProgress", "completed", "failed":
	default:
		return errors.New("malformed MCP tool item")
	}
	for _, raw := range []json.RawMessage{item.EnvironmentID, item.PluginID, item.AppContext, item.MCPAppResourceURI, item.MCPAppUI} {
		if len(bytes.TrimSpace(raw)) != 0 && !rawIsNull(raw) {
			return errors.New("MCP tool item used an unexpected registration")
		}
	}
	if ms, present, ok := rawNullableInt64(item.DurationMS); !ok || (present && ms < 0) {
		return errors.New("MCP tool item had malformed duration metadata")
	}
	if len(bytes.TrimSpace(item.ReadOnlyHint)) != 0 && !rawIsNull(item.ReadOnlyHint) {
		var hint bool
		if json.Unmarshal(item.ReadOnlyHint, &hint) != nil {
			return errors.New("MCP tool item had malformed hints")
		}
	}
	if len(bytes.TrimSpace(item.Result)) != 0 && !rawIsNull(item.Result) {
		var result struct {
			Content json.RawMessage `json:"content"`
		}
		if !rawObject(item.Result) || json.Unmarshal(item.Result, &result) != nil || !rawNonNullArray(result.Content) {
			return errors.New("MCP tool item had a malformed result")
		}
	}
	if len(bytes.TrimSpace(item.Error)) != 0 && !rawIsNull(item.Error) {
		var toolErr struct {
			Message *string `json:"message"`
		}
		if !rawObject(item.Error) || json.Unmarshal(item.Error, &toolErr) != nil || toolErr.Message == nil {
			return errors.New("MCP tool item had a malformed error")
		}
	}
	return nil
}

func (r *codexTurnRun) validatedItem(raw json.RawMessage) (codexItemWire, error) {
	item, err := decodeCodexItem(raw)
	if err != nil {
		return codexItemWire{}, r.failUnexpected("item was malformed")
	}
	forbidden, err := validateCodexItem(item)
	if forbidden {
		return codexItemWire{}, r.failForbidden()
	}
	if err != nil {
		if *item.Type == "mcpToolCall" {
			return codexItemWire{}, r.failForbidden()
		}
		return codexItemWire{}, r.failUnexpected("item was malformed")
	}
	return item, nil
}

func (r *codexTurnRun) itemStarted(raw json.RawMessage, emit bool) error {
	item, err := r.validatedItem(raw)
	if err != nil {
		return err
	}
	if *item.Type == "userMessage" {
		return nil
	}
	id := *item.ID
	if r.items[id] != nil {
		return r.failUnexpected("item started twice")
	}
	if *item.Type == "mcpToolCall" && *item.Status != "inProgress" {
		return r.failForbidden()
	}
	if *item.Type == "agentMessage" && r.activeAgentMessage() != "" {
		return r.failUnexpected("assistant messages overlapped")
	}
	st, err := r.newItemState(id, *item.Type)
	if err != nil {
		return err
	}
	if *item.Type == "agentMessage" {
		r.rec.messageStart(id)
	}
	if *item.Type == "mcpToolCall" {
		return r.emitToolUse(item, st, emit)
	}
	return nil
}

func (r *codexTurnRun) itemCompleted(raw json.RawMessage, emit bool) error {
	item, err := r.validatedItem(raw)
	if err != nil {
		return err
	}
	if *item.Type == "userMessage" {
		return nil
	}
	id := *item.ID
	st := r.items[id]
	if st == nil || st.kind != *item.Type || !st.started || st.completed {
		return r.failUnexpected("item completed out of order")
	}
	if *item.Type == "mcpToolCall" && *item.Status == "inProgress" {
		return r.failForbidden()
	}
	return r.completeItem(item, st, emit)
}

func (r *codexTurnRun) completeItem(item codexItemWire, st *codexTurnItemState, emit bool) error {
	if *item.Type == "mcpToolCall" {
		if err := r.emitToolUse(item, st, emit); err != nil {
			return err
		}
	}
	if *item.Type == "agentMessage" {
		var text string
		if err := json.Unmarshal(item.Text, &text); err != nil {
			return r.failUnexpected("assistant item was malformed")
		}
		st.finalText = text
		events := r.rec.assistant(*item.ID, text)
		if err := r.accountAssistantEvents(events); err != nil {
			return err
		}
		if emit {
			for _, ev := range events {
				r.emit(ev)
			}
		}
	}
	st.completed = true
	return nil
}

func approvedCodexFazaiTool(server, rawTool string, advertised []string) (string, bool) {
	if server != mcpServerName {
		return "", false
	}
	canonical, ok := canonicalCodexFazaiTool(rawTool)
	if !ok {
		return "", false
	}
	for _, tool := range advertised {
		if tool == canonical {
			return canonical, true
		}
	}
	return "", false
}

func (r *codexTurnRun) emitToolUse(item codexItemWire, st *codexTurnItemState, emit bool) error {
	canonical, verified := approvedCodexFazaiTool(*item.Server, *item.Tool, r.session.init.Tools)
	if !verified {
		return r.failForbidden()
	}
	if st.toolEmitted {
		if st.toolName != canonical {
			return r.failForbidden()
		}
		return nil
	}
	st.toolEmitted = true
	st.toolName = canonical
	if emit {
		r.emit(ToolUse{ID: *item.ID, Name: canonical})
	}
	return nil
}

func (r *codexTurnRun) newItemState(id, kind string) (*codexTurnItemState, error) {
	if len(r.items) >= codexMaxTurnItems {
		return nil, r.failUnexpected("turn carried too many items")
	}
	st := &codexTurnItemState{kind: kind, started: true}
	r.items[id] = st
	return st, nil
}

func (r *codexTurnRun) hasIncompleteEffectItems() bool {
	for _, st := range r.items {
		if (st.kind == "mcpToolCall" || st.kind == "agentMessage") && st.started && !st.completed {
			return true
		}
	}
	return false
}

func (r *codexTurnRun) activeAgentMessage() string {
	for id, st := range r.items {
		if st.kind == "agentMessage" && st.started && !st.completed {
			return id
		}
	}
	return ""
}

func (r *codexTurnRun) observeTurnItems(turn codexTurnWire, terminal bool, emit bool) error {
	// itemsView describes list completeness, not the shape of the objects that are present.
	// Every object actually sent is still validated so a partial view cannot smuggle a tool item.
	for _, raw := range turn.items {
		item, err := r.validatedItem(raw)
		if err != nil {
			return err
		}
		if *item.Type == "userMessage" {
			continue
		}
		id := *item.ID
		st := r.items[id]
		if st == nil {
			if *item.Type == "agentMessage" && r.activeAgentMessage() != "" {
				return r.failUnexpected("assistant messages overlapped")
			}
			var err error
			st, err = r.newItemState(id, *item.Type)
			if err != nil {
				return err
			}
			if *item.Type == "agentMessage" {
				r.rec.messageStart(id)
			}
		} else if st.kind != *item.Type {
			return r.failUnexpected("an item changed type")
		}
		if *item.Type == "mcpToolCall" {
			if terminal && *item.Status == "inProgress" && turn.status == "completed" {
				return r.failForbidden()
			}
			if !terminal && *item.Status != "inProgress" {
				return r.failForbidden()
			}
			if err := r.emitToolUse(item, st, emit); err != nil {
				return err
			}
		}
		if !terminal || st.completed {
			if terminal && st.completed && *item.Type == "agentMessage" {
				var text string
				if json.Unmarshal(item.Text, &text) != nil || text != st.finalText {
					return r.failUnexpected("terminal assistant item disagreed with its completion")
				}
			}
			continue
		}
		if terminal && *item.Type == "mcpToolCall" && *item.Status == "inProgress" {
			continue
		}
		if err := r.completeItem(item, st, emit); err != nil {
			return err
		}
	}
	return nil
}

func (r *codexTurnRun) finish() (Result, error) {
	terminal := r.terminal
	res := Result{
		SessionID: r.session.threadID,
		Duration:  time.Since(r.startedAt),
		Model:     r.session.model,
		Usage:     r.usage,
	}
	if terminal.hasDuration {
		res.Duration = terminal.duration
	}
	res.Usage.Turns = 1
	r.session.lastTurnID = terminal.id
	var err error
	var turnErr *TurnError
	if terminal.status != "completed" {
		turnErr = &TurnError{Subtype: terminal.status, Message: codexTurnFailureMessage(terminal.errorKind), Result: res}
		err = turnErr
		if terminal.modelNotFound {
			err = &ModelUnavailableError{Model: r.session.model, Err: turnErr}
		}
	}
	if r.retireTerminal || terminal.modelNotFound {
		cause := error(errCodexTerminalIncomplete)
		if terminal.modelNotFound && turnErr != nil {
			cause = turnErr
		}
		r.session.proc.fail(cause)
		if cerr := r.session.proc.Close(); cerr != nil {
			if terminal.modelNotFound && turnErr != nil {
				// A retryable model error is only safe while process-group and private-tree cleanup
				// are proven. Once either is unknown, keep the ordinary terminal error and the
				// cleanup cause but strip the retry sentinel from the joined chain.
				err = turnErr
			}
			if err == nil {
				err = cerr
			} else {
				err = errors.Join(err, cerr)
			}
		}
	}
	return res, err
}

func codexTurnFailureMessage(kind string) string {
	switch kind {
	case "modelNotFound":
		return "the selected model isn't available"
	case "rateLimitExceeded":
		return "rate limited"
	case "usageLimitExceeded":
		return "the usage limit was reached"
	case "contextWindowExceeded":
		return "the conversation is too long"
	case "serverOverloaded":
		return "the model is overloaded"
	case "unauthorized":
		return "the Codex login isn't authorized"
	default:
		return ""
	}
}

func (r *codexTurnRun) cancelTurn() (Result, error) {
	r.cancelled = true
	r.emitEvents = false
	deadline := time.Now().Add(r.session.interruptTimeout)

	for !r.startAcked {
		m, err := r.recvBefore(deadline)
		if err != nil {
			return r.cancelKill()
		}
		if err := r.handleMessage(m, false); err != nil {
			if errors.Is(err, errCodexStartRejected) {
				return r.cancelledResult(), nil
			}
			return r.handleFailure(err)
		}
	}
	if err := r.sendInterrupt(deadline); err != nil {
		return r.cancelKill()
	}
	for {
		if r.interruptAcked && r.terminal != nil {
			r.session.lastTurnID = r.terminal.id
			if r.retireTerminal {
				return r.cancelRetire()
			}
			return r.cancelledResult(), nil
		}
		m, err := r.recvBefore(deadline)
		if err != nil {
			return r.cancelKill()
		}
		if err := r.handleMessage(m, false); err != nil {
			if errors.Is(err, errCodexStartRejected) {
				return r.cancelledResult(), nil
			}
			return r.handleFailure(err)
		}
	}
}

func (r *codexTurnRun) cancelledResult() Result {
	res := Result{SessionID: r.session.threadID, Model: r.session.model, Cancelled: true, Duration: time.Since(r.startedAt), Usage: r.usage}
	res.Usage.Turns = 1
	return res
}

func (r *codexTurnRun) cancelRetire() (Result, error) {
	r.session.proc.fail(errCodexTerminalIncomplete)
	res := r.cancelledResult()
	if err := r.session.proc.Close(); err != nil {
		return res, err
	}
	return res, nil
}

func (r *codexTurnRun) cancelKill() (Result, error) {
	r.session.proc.fail(errCodexInterruptTimeout)
	res := r.cancelledResult()
	if err := r.session.proc.Close(); err != nil {
		return res, err
	}
	return res, nil
}

func (r *codexTurnRun) recvBefore(deadline time.Time) (rpcMessage, error) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return rpcMessage{}, errCodexInterruptTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	m, err := r.session.proc.recv(ctx)
	cancel()
	return m, err
}

func (r *codexTurnRun) sendInterrupt(deadline time.Time) error {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return errCodexInterruptTimeout
	}
	id := r.session.nextRequestID()
	params := map[string]any{"threadId": r.session.threadID, "turnId": r.turnID}
	ctx, cancel := context.WithTimeout(context.Background(), remaining)
	err := r.session.proc.send(ctx, codexRPCRequest{ID: id, Method: "turn/interrupt", Params: params})
	cancel()
	if err != nil {
		return err
	}
	r.interruptID = id
	return nil
}
