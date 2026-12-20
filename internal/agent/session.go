package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultInterruptTimeout = 5 * time.Second
	defaultShutdownTimeout  = 2 * time.Second
	writeTimeout            = 10 * time.Second
	// drainTimeout bounds how long a naturally exited process's remaining output is read.
	drainTimeout = 5 * time.Second
	// reapTimeout bounds waiting for a killed process to be reaped.
	reapTimeout = 5 * time.Second
	// inboundBuffer is deliberately small: each queued message can be as large as a stream line,
	// so memory stays bounded by (buffer + in flight) x maxLineBytes.
	inboundBuffer = 4
)

var (
	errInterruptTimeout = errors.New("Claude did not stop when asked and was ended")
	errUnexpectedExit   = errors.New("Claude exited unexpectedly")
	errSendCancelled    = errors.New("the message was cancelled while it was being sent")
	errNotReaped        = errors.New("Claude did not exit after being killed")
)

// inbound is one decoded stream message handed from the reader to the running Turn, tagged with
// the generation of the turn that was active when it was read.
type inbound struct {
	gen       uint64
	stream    *streamMsg
	assistant *assistantMsg
	result    *resultMsg
}

type controlReply struct {
	ok  bool
	msg string
}

// Session is one warm Claude Code process serving sequential turns of a conversation. Turn,
// Close, Done and Spent are safe to call from different goroutines; only one Turn runs at a time.
type Session struct {
	opts    Options
	cmd     *exec.Cmd
	dir     string
	diag    *diagBuf
	secrets []string

	stdin *os.File
	wmu   sync.Mutex // serializes stdin writes

	turnSem chan struct{}
	inbound chan inbound

	stop       chan struct{} // closed when the session is unusable (kill/exit)
	done       chan struct{} // closed after the process is reaped and its directory removed
	readerDone chan struct{}
	stopOnce   sync.Once
	reqSeq     uint64 // guarded by mu

	// killMu orders group signals against the reap: after reapStarted the leader's pid may be
	// reused, so nothing may be signalled any more.
	killMu      sync.Mutex
	reapStarted bool

	mu         sync.Mutex
	failErr    error
	closing    bool
	activeGen  uint64
	nextGen    uint64
	initOK     bool
	initInfo   Init
	waiters    map[string]chan controlReply
	exitErr    error
	cleanupErr error
	forced     bool // the process was killed by fazai, so its exit status means nothing

	// Reader-goroutine only.
	toolSet map[string]bool

	// Held by the turn semaphore.
	initSent       bool
	continuityUsed bool
}

// closedError is returned once the process is gone; it matches ErrClosed.
type closedError struct {
	cause error
	diag  string
}

func (e *closedError) Error() string {
	s := ErrClosed.Error()
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	if e.diag != "" {
		s += " (" + e.diag + ")"
	}
	return s
}

func (e *closedError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrClosed}
	}
	return []error{ErrClosed, e.cause}
}

// New starts a process without waiting for initialization or sending a paid model request. ctx
// bounds the life of the process: cancelling it kills the session (Turn takes its own context
// for per-turn cancellation, which keeps the process warm).
func New(ctx context.Context, opts Options) (*Session, error) {
	return newSession(ctx, opts)
}

func newSession(ctx context.Context, opts Options) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if opts.InterruptTimeout <= 0 {
		opts.InterruptTimeout = defaultInterruptTimeout
	}
	if opts.ShutdownTimeout <= 0 {
		opts.ShutdownTimeout = defaultShutdownTimeout
	}
	// Resolve both executables now: the working directory changes below.
	claudeExe, err := resolveExecutable(opts.Executable, "claude")
	if err != nil {
		return nil, err
	}
	self := ""
	if opts.MCPExecutable == "" {
		if self, err = os.Executable(); err != nil {
			return nil, fmt.Errorf("find the fazai executable: %w", err)
		}
	}
	mcpExe, err := resolveExecutable(opts.MCPExecutable, self)
	if err != nil {
		return nil, err
	}
	mcpJSON, err := mcpConfig(mcpExe, opts.Socket, opts.SessionCapability)
	if err != nil {
		return nil, err
	}
	baseEnv := opts.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	childEnv := sanitizedEnv(baseEnv)
	dir, err := makePrivateDir(baseEnv)
	if err != nil {
		return nil, err
	}

	s := &Session{
		opts:       opts,
		dir:        dir,
		diag:       &diagBuf{},
		secrets:    append([]string{opts.SessionCapability}, secretValues(childEnv)...),
		turnSem:    make(chan struct{}, 1),
		inbound:    make(chan inbound, inboundBuffer),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
		readerDone: make(chan struct{}),
		waiters:    map[string]chan controlReply{},
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		os.RemoveAll(dir)
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}

	cmd := exec.Command(claudeExe, buildArgs(opts, mcpJSON)...)
	cmd.Dir = dir
	cmd.Env = childEnv
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = s.diag
	cmd.WaitDelay = time.Second
	// Own process group so a kill also takes the MCP child.
	setProcGroup(cmd)
	if err := cmd.Start(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		os.RemoveAll(dir)
		return nil, fmt.Errorf("start Claude: %w", err)
	}
	joinGroup(cmd)
	// The child holds its ends; closing ours makes EOF/EPIPE reflect the child's life.
	inR.Close()
	outW.Close()

	s.cmd = cmd
	s.stdin = inW

	go s.readLoop(outR)
	go s.waitLoop(outR)
	go func() {
		select {
		case <-ctx.Done():
			s.fail(ctx.Err())
		case <-s.done:
		}
	}()
	return s, nil
}

// makePrivateDir creates an empty 0700 working directory, preferring the tmpfs runtime dir (when
// it is an absolute path to an existing directory) so nothing Claude Code might write there
// reaches disk.
func makePrivateDir(env []string) (string, error) {
	base := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "XDG_RUNTIME_DIR="); ok && filepath.IsAbs(v) {
			if st, err := os.Stat(v); err == nil && st.IsDir() {
				base = v
			}
		}
	}
	dir, err := os.MkdirTemp(base, "fazai-claude-")
	if err != nil {
		return "", fmt.Errorf("create private working directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("secure private working directory: %w", err)
	}
	return dir, nil
}

// Done is closed when the process is gone and reaped (closed, killed or exited). A spent Session
// must be replaced by a new one built with the conversation's text-only Continuity.
func (s *Session) Done() <-chan struct{} { return s.done }

// Spent reports whether the Session can no longer run turns.
func (s *Session) Spent() bool {
	select {
	case <-s.stop:
		return true
	default:
		return false
	}
}

// signalGroup kills the process group unless the leader is already being reaped, when its pid
// (the group id) could belong to someone else.
func (s *Session) signalGroup() {
	s.killMu.Lock()
	defer s.killMu.Unlock()
	if !s.reapStarted {
		killGroup(s.cmd.Process.Pid)
	}
}

// closeStop marks the session unusable without signalling anything.
func (s *Session) closeStop() { s.stopOnce.Do(func() { close(s.stop) }) }

// kill ends the whole process group and closes stdin to wake any blocked write; idempotent.
func (s *Session) kill() {
	s.mu.Lock()
	s.forced = true
	s.mu.Unlock()
	s.closeStop()
	s.signalGroup()
	s.stdin.Close()
}

// fail records the first cause and kills the process.
func (s *Session) fail(err error) {
	s.mu.Lock()
	if s.failErr == nil {
		s.failErr = err
	}
	s.mu.Unlock()
	s.kill()
}

// waitReaped waits for the reaper, bounded.
func (s *Session) waitReaped() error {
	t := time.NewTimer(reapTimeout)
	defer t.Stop()
	select {
	case <-s.done:
		return nil
	case <-t.C:
		return errNotReaped
	}
}

func (s *Session) closedErr() error {
	// Let the reaper finish so the stderr tail is complete; bounded in case a straggler holds it.
	t := time.NewTimer(time.Second)
	select {
	case <-s.done:
	case <-t.C:
	}
	t.Stop()
	s.mu.Lock()
	cause := s.failErr
	closing := s.closing
	exitErr := s.exitErr
	s.mu.Unlock()
	if closing {
		cause = nil
	}
	if cause == errUnexpectedExit && exitErr != nil {
		cause = fmt.Errorf("%w (%v)", errUnexpectedExit, exitErr)
	}
	return &closedError{cause: cause, diag: s.diag.Text(s.secrets...)}
}

// waitLoop reaps the process, kills stragglers of its group, lets the reader drain what the
// process wrote before it exited, and releases resources.
func (s *Session) waitLoop(outR *os.File) {
	pid := s.cmd.Process.Pid
	werr := waitExit(pid)
	s.killMu.Lock()
	if werr == nil {
		// The leader is a zombie or gone but not yet reaped: its pid is still ours.
		// Grandchildren (the MCP proxy) must not outlive Claude or hold the stream open.
		killGroup(pid)
	}
	// From here on the pid may be reused: never signal the group again.
	s.reapStarted = true
	s.killMu.Unlock()
	releaseGroup(pid)
	if werr != nil {
		// Ownership of the group is unproven (ECHILD or worse), so only the process we still
		// hold a handle on is killed, never the group id.
		if !isNoChild(werr) {
			_ = s.cmd.Process.Kill()
		}
		s.fail(fmt.Errorf("wait for Claude to exit: %w", werr))
	}
	exitErr := s.cmd.Wait()

	// A valid terminal result written just before a natural exit is still in the pipe: the
	// reader finishes it (and signals stop itself) before anyone is told the session ended.
	t := time.NewTimer(drainTimeout)
	select {
	case <-s.readerDone:
	case <-t.C:
		s.kill()
		outR.Close()
		<-s.readerDone
	}
	t.Stop()
	s.closeStop()
	s.stdin.Close()
	outR.Close()
	rerr := os.RemoveAll(s.dir)
	s.mu.Lock()
	s.exitErr = exitErr
	if werr != nil {
		s.exitErr = errors.Join(exitErr, werr)
	}
	if rerr != nil {
		s.cleanupErr = fmt.Errorf("remove private working directory: %w", rerr)
	}
	s.mu.Unlock()
	close(s.done)
}

// Close stops the process: stdin EOF first, then a kill after ShutdownTimeout. It is idempotent
// and returns once the process is reaped (bounded). It reports a failure to reap, a private
// directory that could not be removed and, when the process ended on its own, a failing exit.
func (s *Session) Close() error {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.stdin.Close()
	t := time.NewTimer(s.opts.ShutdownTimeout)
	select {
	case <-s.done:
	case <-t.C:
		s.kill()
	}
	t.Stop()
	if err := s.waitReaped(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	if s.cleanupErr != nil {
		errs = append(errs, s.cleanupErr)
	}
	if !s.forced && s.exitErr != nil {
		errs = append(errs, fmt.Errorf("Claude exited with an error: %w", s.exitErr))
	}
	return errors.Join(errs...)
}

// writeLine writes one JSON line to Claude's stdin, bounded by writeTimeout.
func (s *Session) writeLine(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.stdin.SetWriteDeadline(time.Now().Add(writeTimeout))
	b = append(b[:len(b):len(b)], '\n')
	if _, err := s.stdin.Write(b); err != nil {
		return fmt.Errorf("write to Claude: %w", err)
	}
	return nil
}

func (s *Session) writeJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	return s.writeLine(b)
}

func userMessage(text string) map[string]any {
	return map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": text}},
		},
		"parent_tool_use_id": nil,
		"session_id":         "",
	}
}

// ---- reader ----

// readLoop decodes the stream, enforcing the init gate, and hands turn messages to Turn. It
// never logs or stores raw lines. When the stream ends it signals stop itself, after every
// decoded message has been queued, so a result written just before exit is not lost.
func (s *Session) readLoop(outR io.Reader) {
	defer close(s.readerDone)
	lr := newLineReader(outR, maxLineBytes)
	var cause error
	for {
		line, err := lr.next()
		if err != nil {
			if err != io.EOF {
				cause = err
			}
			break
		}
		if err := s.handleLine(line); err != nil {
			cause = err
			break
		}
	}
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	switch {
	case cause != nil && !closing:
		s.fail(cause)
	case !closing:
		s.fail(errUnexpectedExit)
	default:
		// An orderly close: the process is ending by itself, nothing is forced.
		s.closeStop()
		s.stdin.Close()
	}
}

func (s *Session) handleLine(line []byte) error {
	var h header
	if err := json.Unmarshal(line, &h); err != nil {
		return errors.New("Claude sent output fazai could not read")
	}
	switch h.Type {
	case "system":
		if h.Subtype == "init" {
			return s.handleInit(line)
		}
	case "control_response":
		return s.handleControlResponse(line)
	case "control_request":
		return s.handleControlRequest(line)
	case "stream_event", "assistant", "result":
		return s.handleTurnMessage(line, h.Type)
	}
	// user (tool results, images), rate limits, keep-alives and the rest are not needed.
	return nil
}

func (s *Session) isInitOK() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initOK
}

func (s *Session) handleInit(line []byte) error {
	var m initMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return errors.New("Claude sent an unreadable init message")
	}
	in, err := verifyInit(m)
	if err != nil {
		return err
	}
	if s.isInitOK() {
		// A repeated init must describe the same allowlist.
		s.mu.Lock()
		same := strings.Join(s.initInfo.Tools, "\x00") == strings.Join(in.Tools, "\x00")
		s.mu.Unlock()
		if !same {
			return errors.New("Claude changed its tool list after init")
		}
		return nil
	}
	set := make(map[string]bool, len(in.Tools))
	for _, t := range in.Tools {
		set[t] = true
	}
	s.toolSet = set
	// Synchronous: the controller authorizes the capability before any later message (and so
	// any tool call) is read. OnInit must not call back into the Session.
	if s.opts.OnInit != nil {
		if err := s.opts.OnInit(in); err != nil {
			return fmt.Errorf("the session was not accepted: %w", err)
		}
	}
	s.mu.Lock()
	s.initInfo = in
	s.initOK = true
	s.mu.Unlock()
	return nil
}

func (s *Session) handleTurnMessage(line []byte, typ string) error {
	if !s.isInitOK() {
		return errors.New("Claude sent output before it was verified")
	}
	var msg inbound
	switch typ {
	case "stream_event":
		var m streamMsg
		if err := json.Unmarshal(line, &m); err != nil {
			return errors.New("Claude sent an unreadable stream event")
		}
		if isNested(m.ParentToolUseID) {
			return errors.New("Claude started nested agent activity")
		}
		if cb := m.Event.ContentBlock; m.Event.Type == "content_block_start" && isToolBlock(cb.Type) && !s.toolSet[cb.Name] {
			return fmt.Errorf("Claude tried to use a tool outside the allowlist: %q", clip(cb.Name, 60))
		}
		msg.stream = &m
	case "assistant":
		var m assistantMsg
		if err := json.Unmarshal(line, &m); err != nil {
			return errors.New("Claude sent an unreadable message")
		}
		if isNested(m.ParentToolUseID) {
			return errors.New("Claude started nested agent activity")
		}
		for _, b := range m.Message.Content {
			if isToolBlock(b.Type) && !s.toolSet[b.Name] {
				return fmt.Errorf("Claude tried to use a tool outside the allowlist: %q", clip(b.Name, 60))
			}
		}
		msg.assistant = &m
	case "result":
		var m resultMsg
		if err := json.Unmarshal(line, &m); err != nil {
			return errors.New("Claude sent an unreadable result")
		}
		if err := m.validate(); err != nil {
			return err
		}
		msg.result = &m
	}
	s.mu.Lock()
	msg.gen = s.activeGen
	s.mu.Unlock()
	if msg.gen == 0 {
		return nil // no turn is waiting for it
	}
	select {
	case s.inbound <- msg:
	case <-s.stop:
	}
	return nil
}

func (s *Session) handleControlResponse(line []byte) error {
	var m controlResponseMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return errors.New("Claude sent an unreadable control response")
	}
	s.mu.Lock()
	ch := s.waiters[m.Response.RequestID]
	delete(s.waiters, m.Response.RequestID)
	s.mu.Unlock()
	if ch != nil {
		ch <- controlReply{ok: m.Response.Subtype == "success", msg: m.Response.Error}
	}
	return nil
}

// handleControlRequest answers Claude's own requests. Only calls to known fazai tools are
// granted; everything else is refused. A reply that cannot be written fails the session: Claude
// would otherwise wait on it forever.
func (s *Session) handleControlRequest(line []byte) error {
	var m controlRequestMsg
	if err := json.Unmarshal(line, &m); err != nil {
		return errors.New("Claude sent an unreadable control request")
	}
	resp := map[string]any{"subtype": "error", "request_id": m.RequestID, "error": "unsupported request"}
	if m.Request.Subtype == "can_use_tool" {
		if s.isInitOK() && s.toolSet[m.Request.ToolName] {
			input := m.Request.Input
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			resp = map[string]any{
				"subtype":    "success",
				"request_id": m.RequestID,
				"response":   map[string]any{"behavior": "allow", "updatedInput": input},
			}
		} else {
			resp = map[string]any{
				"subtype":    "success",
				"request_id": m.RequestID,
				"response":   map[string]any{"behavior": "deny", "message": "Only fazai tools are available."},
			}
		}
	}
	if err := s.writeJSON(map[string]any{"type": "control_response", "response": resp}); err != nil {
		return fmt.Errorf("answer Claude's request: %w", err)
	}
	return nil
}

// ---- turn ----

func (s *Session) beginTurn() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextGen++
	s.activeGen = s.nextGen
	return s.activeGen
}

func (s *Session) endTurn() {
	s.mu.Lock()
	s.activeGen = 0
	s.waiters = map[string]chan controlReply{}
	s.mu.Unlock()
	s.drainInbound()
}

func (s *Session) drainInbound() {
	for {
		select {
		case <-s.inbound:
		default:
			return
		}
	}
}

// Turn sends one user message and streams typed events to fn on the calling goroutine until the
// terminal result. Cancelling ctx interrupts Claude: that is not an error (Result.Cancelled), no
// further events are delivered, and the Session stays warm unless Claude fails to stop within
// InterruptTimeout (counted from the cancellation), in which case it is killed, reaped and
// Spent. A failure result is returned as *TurnError.
func (s *Session) Turn(ctx context.Context, text string, fn func(Event)) (Result, error) {
	if fn == nil {
		fn = func(Event) {}
	}
	if strings.TrimSpace(text) == "" {
		return Result{}, errors.New("Claude needs a non-empty message")
	}
	select {
	case s.turnSem <- struct{}{}:
	default:
		return Result{}, ErrBusy
	}
	defer func() { <-s.turnSem }()

	select {
	case <-s.stop:
		return Result{}, s.closedErr()
	default:
	}
	if ctx.Err() != nil {
		return Result{Cancelled: true}, nil
	}

	s.drainInbound()
	gen := s.beginTurn()
	defer s.endTurn()

	msg := text
	if !s.continuityUsed {
		msg = withContinuity(s.opts.Continuity, text)
	}
	// The first user message is written before waiting for init: Claude only emits init once it
	// has input, so waiting first would deadlock.
	b, err := json.Marshal(userMessage(msg))
	if err != nil {
		return Result{}, fmt.Errorf("encode message: %w", err)
	}
	werr := make(chan error, 1)
	go func() { werr <- s.writeLine(b) }()
	select {
	case err := <-werr:
		if err != nil {
			s.fail(err)
			return Result{}, s.closedErr()
		}
	case <-ctx.Done():
		// The message may be half written; only a new process is safe. Killing closes stdin,
		// which also unblocks the writer.
		s.fail(errSendCancelled)
		<-werr
		if err := s.waitReaped(); err != nil {
			return Result{Cancelled: true}, err
		}
		return Result{Cancelled: true}, nil
	}
	s.continuityUsed = true

	return s.runTurn(ctx, gen, fn)
}

func (s *Session) runTurn(ctx context.Context, gen uint64, fn func(Event)) (Result, error) {
	start := time.Now()
	var (
		rec       reconciler
		toolsSeen = map[string]bool{}
		uuidSeen  = map[string]bool{}
		cancelled bool
		acked     bool
		sawText   bool
		gotResult *resultMsg
		ackCh     chan controlReply
		sendErr   <-chan error
		timer     *time.Timer
		timeout   <-chan time.Time
		ctxDone   = ctx.Done()
		stopCh    = s.stop
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	// startCancel begins cancellation: the whole InterruptTimeout counts from here, and the
	// interrupt request is written off the turn goroutine so a stuck pipe cannot stall it. The
	// goroutine owns its own result channel; the loop only reads it.
	startCancel := func() {
		cancelled = true
		s.mu.Lock()
		s.reqSeq++
		id := fmt.Sprintf("fazai-interrupt-%d", s.reqSeq)
		ack := make(chan controlReply, 1)
		s.waiters[id] = ack
		s.mu.Unlock()
		ackCh = ack
		timer = time.NewTimer(s.opts.InterruptTimeout)
		timeout = timer.C
		se := make(chan error, 1)
		sendErr = se
		go func() {
			se <- s.writeJSON(map[string]any{
				"type":       "control_request",
				"request_id": id,
				"request":    map[string]any{"subtype": "interrupt"},
			})
		}()
	}
	// checkCancel gives cancellation priority over everything still queued; it reports whether
	// the turn is cancelled.
	checkCancel := func() bool {
		if !cancelled && ctx.Err() != nil {
			startCancel()
		}
		return cancelled
	}
	// Every callback re-checks the context first so no event follows a cancellation.
	emit := func(ev Event) {
		if checkCancel() {
			return
		}
		fn(ev)
	}
	ensureInit := func() {
		if s.initSent || checkCancel() {
			return
		}
		s.mu.Lock()
		ok, in := s.initOK, s.initInfo
		s.mu.Unlock()
		if ok {
			s.initSent = true
			fn(in)
		}
	}
	// complete re-checks cancellation, then reports whether the turn may end: a result is in
	// and, if cancelled, the interrupt was acknowledged too (only then is the process still
	// in a known state to keep warm).
	complete := func() bool {
		checkCancel()
		return gotResult != nil && (!cancelled || acked)
	}
	finish := func() (Result, error) {
		s.mu.Lock()
		model := s.initInfo.Model
		s.mu.Unlock()
		res := gotResult.toResult(model)
		if res.Duration == 0 {
			res.Duration = time.Since(start)
		}
		res.Cancelled = cancelled
		if !cancelled && (gotResult.IsError || gotResult.Subtype != "success") {
			return res, &TurnError{Subtype: gotResult.Subtype, Message: sanitizeDiag(gotResult.Result, s.secrets...), Result: res}
		}
		return res, nil
	}
	killed := func() (Result, error) {
		if err := s.waitReaped(); err != nil {
			return Result{Cancelled: cancelled}, &closedError{cause: err, diag: s.diag.Text(s.secrets...)}
		}
		if cancelled {
			return Result{Cancelled: true, Duration: time.Since(start)}, nil
		}
		return Result{}, s.closedErr()
	}
	handle := func(m inbound) {
		switch {
		case m.stream != nil:
			ensureInit()
			ev := m.stream.Event
			switch ev.Type {
			case "message_start":
				rec.messageStart(ev.Message.ID)
			case "content_block_delta":
				if ev.Delta.Type == "text_delta" && ev.Delta.Text != "" {
					sawText = true
					emit(rec.delta(ev.Delta.Text))
				}
			}
		case m.assistant != nil:
			ensureInit()
			u := m.assistant.UUID
			if u != "" && uuidSeen[u] {
				break // a repeated event
			}
			uuidSeen[u] = true
			var sb strings.Builder
			for _, b := range m.assistant.Message.Content {
				if b.Type == "text" {
					sb.WriteString(b.Text)
				}
			}
			for _, ev := range rec.assistant(m.assistant.Message.ID, sb.String()) {
				sawText = true
				emit(ev)
			}
			for _, b := range m.assistant.Message.Content {
				if isToolBlock(b.Type) && !toolsSeen[b.ID] {
					toolsSeen[b.ID] = true
					emit(ToolUse{ID: b.ID, Name: b.Name, Input: b.Input})
				}
			}
		case m.result != nil:
			ensureInit()
			r := m.result
			// A success with text but no assistant message or delta still has its answer.
			if !sawText && !r.IsError && r.Subtype == "success" && r.Result != "" {
				emit(Delta{Text: r.Result})
				emit(AssistantText{ID: "result", Text: r.Result})
			}
			gotResult = r
		}
	}

	for {
		checkCancel()
		select {
		case m := <-s.inbound:
			if m.gen != gen {
				continue // left over from another turn
			}
			handle(m)
			if complete() {
				return finish()
			}
		case <-ctxDone:
			ctxDone = nil // checkCancel acts on it at the top of the loop
		case err := <-sendErr:
			sendErr = nil
			if err != nil {
				s.fail(err)
				return killed()
			}
		case rep := <-ackCh:
			ackCh = nil
			if !rep.ok {
				s.fail(errInterruptTimeout)
				return killed()
			}
			acked = true
			if complete() {
				return finish()
			}
		case <-timeout:
			s.fail(errInterruptTimeout)
			return killed()
		case <-stopCh:
			stopCh = nil
			// Messages queued before the process ended still count.
			for {
				select {
				case m := <-s.inbound:
					if m.gen != gen {
						continue
					}
					handle(m)
					if complete() {
						return finish()
					}
					continue
				default:
				}
				break
			}
			return killed()
		}
	}
}
