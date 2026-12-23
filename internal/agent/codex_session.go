package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

const (
	codexStartupTimeout                  = 15 * time.Second
	codexListPageLimit                   = 100
	codexMaxListPages                    = 16
	codexMaxListEntries                  = 512
	codexProviderID                      = "openai"
	codexRemoteControlStatusChanged      = "remoteControl/status/changed"
	codexRemoteControlDisabledRejection  = codexRemoteControlStatusChanged + " did not carry exactly one string status disabled"
	codexMethodDiagnosticMaxBytes        = 128
	codexMethodDiagnosticMaxSegmentBytes = 32
)

// CodexSession is one warm Codex app-server process after its account, model, thread and MCP
// inventory have been verified. The turn runner uses the unexported proc and metadata in this
// package; callers only receive lifecycle and initialization metadata.
type CodexSession struct {
	proc             *rpcProcess
	threadID         string
	cwd              string
	model            string
	effort           string
	fallback         *codexModelFallback
	init             Init
	nextRPCID        int64
	continuity       []Entry
	interruptTimeout time.Duration

	// Held by the turn semaphore.
	turnSem            chan struct{}
	continuityUsed     bool
	initSent           bool
	fallbackSent       bool
	lastTurnID         string
	usageTotal         codexTokenBreakdown
	seenTurnIDs        map[string]struct{}
	maxSeenTurnIDs     int
	assistantTextLimit int64

	// logsBlocked is set where fazai keeps Codex's log database from opening: its one warning
	// about that is then expected.
	logsBlocked bool
}

type codexModelFallback struct {
	asked     string
	effective string
}

// NewCodex starts an isolated Codex app-server and completes its unpaid initialization. The
// startup RPC sequence is bounded; any protocol, account, model, thread or MCP mismatch closes
// the process group and removes the private tree before an error is returned.
func NewCodex(ctx context.Context, opts Options) (*CodexSession, error) {
	return newCodexWithProcessStarter(ctx, opts, startRPCProcess)
}

func newCodexWithProcessStarter(ctx context.Context, opts Options, startProc func(context.Context, rpcLaunch) (*rpcProcess, error)) (*CodexSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	spec, err := prepareCodexLaunch(opts)
	if err != nil {
		return nil, err
	}
	if err := preflightCodexVersion(ctx, spec, tools.RunProcess); err != nil {
		return nil, err
	}
	launch := rpcLaunch{
		exe:     spec.exe,
		args:    append([]string(nil), spec.args...),
		env:     append([]string(nil), spec.env...),
		cwd:     spec.cwd,
		cleanup: spec.cleanup,
	}
	proc, err := startProc(ctx, launch)
	if err != nil {
		return nil, err
	}

	startupCtx, cancel := context.WithTimeout(ctx, codexStartupTimeout)
	defer cancel()
	s, err := runCodexStartup(startupCtx, proc, opts, spec)
	if err != nil {
		if startupCtx.Err() == nil {
			err = codexStartupVisibleError(err)
		}
		// A startup contract violation is untrusted unexpected activity, not a graceful peer:
		// kill the whole group immediately, then use Close for the bounded reap and cleanup.
		proc.fail(err)
		cerr := proc.Close()
		if cerr != nil {
			err = errors.Join(err, fmt.Errorf("stop Codex after initialization failure: %w", cerr))
		}
		return nil, err
	}
	return s, nil
}

// preflightCodexVersion runs the version probe and, when it fails, cleans up the launch: the login
// is handed back and the private tree removed. If the probe's processes were not seen to end
// (Windows only), both are skipped and the error says that private files were kept.
func preflightCodexVersion(ctx context.Context, spec *codexLaunchSpec, run codexVersionProcessFunc) error {
	err := checkCodexVersion(ctx, spec, run)
	if err == nil {
		return nil
	}
	drained := !errors.Is(err, winsys.ErrJobNotDrained)
	if cerr := gatedCleanup(drained, spec.cleanup); cerr != nil {
		err = errors.Join(err, fmt.Errorf("remove Codex private state: %w", cerr))
	}
	return err
}

// Done is closed after the process is reaped, stragglers are killed and the private tree is
// removed. If the processes were not seen to end, the tree is kept instead and Close reports it.
func (s *CodexSession) Done() <-chan struct{} { return s.proc.Done() }

// Spent reports whether the process can no longer be used.
func (s *CodexSession) Spent() bool { return s.proc.Spent() }

// Close stops the process group and removes the private tree. It is idempotent.
func (s *CodexSession) Close() error { return s.proc.Close() }

// ThreadID is the verified ephemeral Codex thread used by the later turn runner.
func (s *CodexSession) ThreadID() string { return s.threadID }

// Model is the effective verified model selected for the thread.
func (s *CodexSession) Model() string { return s.model }

// Effort is the configured effort only when the live model advertised exact support for it.
// Empty means the later turn runner must omit effort rather than retry or substitute one.
func (s *CodexSession) Effort() string { return s.effort }

// Init is the verified initialization metadata passed to OnInit exactly once.
func (s *CodexSession) Init() Init {
	in := s.init
	in.Tools = append([]string(nil), s.init.Tools...)
	in.Capabilities = append([]string(nil), s.init.Capabilities...)
	return in
}

// ModelFallback reports an authoritative live-catalog substitution detected before the first
// paid turn. Asked is empty when no fallback occurred.
func (s *CodexSession) ModelFallback() (asked, effective string, ok bool) {
	if s.fallback == nil {
		return "", "", false
	}
	return s.fallback.asked, s.fallback.effective, true
}

type codexStartup struct {
	proc             *rpcProcess
	nextID           int64
	threadID         string
	notifiedThreadID string
	logsBlocked      bool
}

func runCodexStartup(ctx context.Context, proc *rpcProcess, opts Options, spec *codexLaunchSpec) (*CodexSession, error) {
	c := &codexStartup{proc: proc, nextID: 1, logsBlocked: spec.logDir != ""}

	if err := c.initialize(ctx, spec); err != nil {
		return nil, err
	}
	if err := c.sendInitialized(ctx); err != nil {
		return nil, err
	}
	if err := c.verifyAccount(ctx); err != nil {
		return nil, err
	}
	models, err := c.listModels(ctx)
	if err != nil {
		return nil, err
	}
	selected, fallback, err := selectCodexModel(opts.Model, models)
	if err != nil {
		return nil, err
	}
	thread, err := c.startThread(ctx, opts, spec, selected.model)
	if err != nil {
		return nil, err
	}
	effectiveModel, live := liveCodexModel(models, thread.effectiveModel)
	if !live || !modelHasVision(effectiveModel) {
		return nil, codexInitError("thread start returned a model outside the live vision catalog")
	}
	if thread.effectiveModel != selected.model && (effectiveModel.hidden || !effectiveModel.isDefault) {
		return nil, codexInitError("provider substituted a hidden or non-default model")
	}
	if fallback != nil {
		fallback.effective = thread.effectiveModel
	} else if opts.Model != "" && thread.effectiveModel != opts.Model {
		fallback = &codexModelFallback{asked: opts.Model, effective: thread.effectiveModel}
	}
	effort := supportedCodexEffort(effectiveModel, string(opts.Effort))
	c.threadID = thread.id
	if c.notifiedThreadID != "" && c.notifiedThreadID != thread.id {
		return nil, codexInitError("startup notifications named a different thread")
	}
	tools, err := c.verifyMCP(ctx, thread.id)
	if err != nil {
		return nil, err
	}

	// Codex has opened its databases by now, and hasn't seen a screenshot yet.
	if c.logsBlocked {
		if err := checkCodexLogsBlocked(ctx, proc.cmd.Process.Pid, spec.logDir); err != nil {
			return nil, codexInitError(err.Error())
		}
	}

	in := Init{
		SessionID:      thread.id,
		Model:          thread.effectiveModel,
		Tools:          tools,
		Capabilities:   []string{mcpServerName},
		PermissionMode: "never",
	}
	if opts.OnInit != nil {
		if err := opts.OnInit(in); err != nil {
			return nil, fmt.Errorf("the Codex session was not accepted: %w", err)
		}
	}
	interruptTimeout := opts.InterruptTimeout
	if interruptTimeout <= 0 {
		interruptTimeout = defaultInterruptTimeout
	}
	return &CodexSession{
		proc:               proc,
		threadID:           thread.id,
		cwd:                spec.cwd,
		model:              thread.effectiveModel,
		effort:             effort,
		fallback:           fallback,
		init:               in,
		nextRPCID:          c.nextID,
		continuity:         append([]Entry(nil), opts.Continuity...),
		interruptTimeout:   interruptTimeout,
		turnSem:            make(chan struct{}, 1),
		seenTurnIDs:        make(map[string]struct{}),
		maxSeenTurnIDs:     codexMaxSeenTurnIDs,
		assistantTextLimit: maxLineBytes,
		logsBlocked:        c.logsBlocked,
	}, nil
}

func codexInitError(reason string) error {
	return fmt.Errorf("Codex initialization failed: %s", reason)
}

// codexStartupVisibleError adds the actionable startup-exit hint only when the closed-process
// error proves a genuine child exit or the first write already lost the child's stdin. Protocol,
// oversized-output, stdout-liveness and cancellation failures stay precise instead of being
// mislabeled as an installation problem. errors.Join keeps ErrClosed, context causes,
// exec.ExitError and GroupKillError visible to errors.Is/As.
func codexStartupVisibleError(err error) error {
	if err == nil {
		return nil
	}
	for _, sentinel := range []error{errRPCInvalid, errRPCOversize, errRPCStdoutClosed, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, sentinel) {
			return err
		}
	}
	if isBrokenPipe(err) {
		return errors.Join(errors.New("Codex exited during startup. Run fazai doctor to check the installation."), err)
	}
	var closed *rpcClosedError
	if !errors.As(err, &closed) {
		return err
	}
	if closed.cause != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return err
		}
	}
	return errors.Join(errors.New("Codex exited during startup. Run fazai doctor to check the installation."), err)
}

type codexRPCRequest struct {
	ID     int64  `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params"`
}

type codexInitializeResult struct {
	UserAgent      *string `json:"userAgent"`
	CodexHome      *string `json:"codexHome"`
	PlatformFamily *string `json:"platformFamily"`
	PlatformOS     *string `json:"platformOs"`
}

func (c *codexStartup) initialize(ctx context.Context, spec *codexLaunchSpec) error {
	params := map[string]any{
		"clientInfo": map[string]any{
			"name":    codexClientName,
			"title":   "fazai",
			"version": "dev",
		},
		"capabilities": map[string]any{
			"experimentalApi": true,
		},
	}
	var out codexInitializeResult
	if err := c.call(ctx, "initialize", params, &out); err != nil {
		return err
	}
	if out.UserAgent == nil || *out.UserAgent == "" || out.CodexHome == nil || out.PlatformFamily == nil || out.PlatformOS == nil {
		return codexInitError("incomplete initialize response")
	}
	if version, ok := codexInitializeUserAgentVersion(*out.UserAgent); ok && !CodexVersionSupported(version) {
		return codexUnsupportedVersionError(version)
	}
	wantHome := envValue(spec.env, "CODEX_HOME")
	if filepath.Clean(*out.CodexHome) != filepath.Clean(wantHome) {
		return codexInitError("initialize response used the wrong Codex home")
	}
	if family, system := codexPlatform(runtime.GOOS); *out.PlatformFamily != family || *out.PlatformOS != system {
		return codexInitError("initialize response reported an unsupported platform")
	}
	return nil
}

// codexPlatform is what the app-server must report for the system fazai runs on: Rust's
// std::env::consts::FAMILY and OS. The two are compared because fazai starts a local, native Codex:
// one that runs elsewhere (a Linux build inside WSL, say) would not see the same paths.
func codexPlatform(goos string) (family, system string) {
	switch goos {
	case "windows":
		return "windows", "windows"
	case "darwin":
		return "unix", "macos"
	}
	return "unix", goos
}

func (c *codexStartup) sendInitialized(ctx context.Context) error {
	// The app-server's initialized notification has no params member at all.
	if err := c.proc.send(ctx, map[string]any{"method": "initialized"}); err != nil {
		return fmt.Errorf("send Codex initialized notification: %w", err)
	}
	return nil
}

func (c *codexStartup) call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID
	c.nextID++
	if err := c.proc.send(ctx, codexRPCRequest{ID: id, Method: method, Params: params}); err != nil {
		return fmt.Errorf("send Codex startup request: %w", err)
	}
	for {
		m, err := c.proc.recv(ctx)
		if err != nil {
			return fmt.Errorf("receive Codex startup response: %w", err)
		}
		if m.Method != "" {
			if err := c.notification(m); err != nil {
				return err
			}
			continue
		}
		if !sameCodexRPCID(m.ID, id) {
			return codexInitError("startup response id did not match its request")
		}
		if m.Error != nil {
			// Error message and data are server-controlled payloads and are deliberately
			// never copied into fazai errors or logs.
			return codexInitError(method + " was rejected")
		}
		if len(bytes.TrimSpace(m.Result)) == 0 || bytes.Equal(bytes.TrimSpace(m.Result), []byte("null")) {
			return codexInitError(method + " returned no result")
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(m.Result, out); err != nil {
			return codexInitError(method + " returned an invalid result")
		}
		return nil
	}
}

func sameCodexRPCID(raw json.RawMessage, want int64) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return false
	}
	n, ok := v.(json.Number)
	if !ok {
		return false
	}
	got, err := n.Int64()
	return err == nil && got == want
}

func rawObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{'
}

func rawIsNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func rawNullableString(raw json.RawMessage) (value string, present bool, ok bool) {
	if len(bytes.TrimSpace(raw)) == 0 || rawIsNull(raw) {
		return "", false, true
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false, false
	}
	return value, true, true
}

func rawEmptyArray(raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var items []json.RawMessage
	return json.Unmarshal(raw, &items) == nil && items != nil && len(items) == 0
}

func rawNonNullArray(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '[' && !rawIsNull(raw)
}

func rawStringArray(raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 || rawIsNull(raw) {
		return false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || items == nil {
		return false
	}
	for _, item := range items {
		var s string
		if rawIsNull(item) || json.Unmarshal(item, &s) != nil {
			return false
		}
	}
	return true
}

func rawNullableEnum(raw json.RawMessage, allowed map[string]bool) bool {
	if len(bytes.TrimSpace(raw)) == 0 || rawIsNull(raw) {
		return true
	}
	var value string
	return json.Unmarshal(raw, &value) == nil && allowed[value]
}

var codexAccountPlanTypes = map[string]bool{
	"free": true, "go": true, "plus": true, "pro": true, "prolite": true, "promax": true,
	"team": true, "self_serve_business_prolite": true, "self_serve_business_usage_based": true,
	"business": true, "ent26": true, "hc_consumption": true, "law": true, "finserv": true,
	"enterprise_cbp_automation": true, "enterprise_cbp_usage_based": true, "enterprise": true,
	"edu": true, "edu_plus": true, "edu_pro": true, "sci": true, "sci_plus": true, "unknown": true,
}

var codexAccountUpdateReasons = map[string]bool{
	"workspaceRoutingReady": true,
	"unknown":               true,
}

var codexManagedChatGPTAuthMode = map[string]bool{"chatgpt": true}

// validCodexAccountUpdate verifies advisory account metadata without copying any of its
// server-controlled values. Missing or null metadata is legitimate workspace-routing noise;
// an explicit authentication mode must remain the managed ChatGPT login selected at launch.
func validCodexAccountUpdate(params json.RawMessage) bool {
	var p struct {
		AuthMode json.RawMessage `json:"authMode"`
		PlanType json.RawMessage `json:"planType"`
		Reason   json.RawMessage `json:"reason"`
	}
	return json.Unmarshal(params, &p) == nil &&
		rawNullableEnum(p.AuthMode, codexManagedChatGPTAuthMode) &&
		rawNullableEnum(p.PlanType, codexAccountPlanTypes) &&
		rawNullableEnum(p.Reason, codexAccountUpdateReasons)
}

func validCodexRateLimitsUpdate(params json.RawMessage) bool {
	var p struct {
		RateLimits json.RawMessage `json:"rateLimits"`
	}
	return json.Unmarshal(params, &p) == nil && rawObject(p.RateLimits)
}

func (c *codexStartup) observeThreadID(id string) error {
	if id == "" {
		return codexInitError("startup notification carried an invalid thread id")
	}
	if c.threadID != "" && id != c.threadID {
		return codexInitError("startup notification named a different thread")
	}
	if c.notifiedThreadID == "" {
		c.notifiedThreadID = id
		return nil
	}
	if c.notifiedThreadID != id {
		return codexInitError("startup notifications named different threads")
	}
	return nil
}

// validCodexRemoteControlDisabled admits only the inert remote-control state Codex can emit
// during startup. Every other field is deliberately consumed and discarded: hostnames,
// installation identifiers, environment identifiers and credentials are not startup trust
// signals and must never be retained or copied into diagnostics.
func validCodexRemoteControlDisabled(params json.RawMessage) bool {
	raw := bytes.TrimSpace(params)
	if len(raw) == 0 {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	open, ok := tok.(json.Delim)
	if !ok || open != '{' {
		return false
	}
	statusCount := 0
	status := ""
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyToken.(string)
		if !ok {
			return false
		}
		if key == "status" {
			statusCount++
			if err := dec.Decode(&status); err != nil {
				return false
			}
			continue
		}
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return false
		}
	}
	tok, err = dec.Token()
	if err != nil {
		return false
	}
	closeObject, ok := tok.(json.Delim)
	return ok && closeObject == '}' && dec.InputOffset() == int64(len(raw)) &&
		statusCount == 1 && status == "disabled"
}

// codexMethodDiagnostic returns a server method only when it is a bounded Codex-shaped
// slash-separated or single-segment ASCII identifier. Hosts, UUIDs, whitespace, control
// characters and other arbitrary payloads stay out of errors even when the peer uses them
// as a method string.
func codexMethodDiagnostic(method string) (string, bool) {
	if method == "" || len(method) > codexMethodDiagnosticMaxBytes {
		return "", false
	}
	segments := strings.Split(method, "/")
	for _, segment := range segments {
		if segment == "" || len(segment) > codexMethodDiagnosticMaxSegmentBytes {
			return "", false
		}
		for i := 0; i < len(segment); i++ {
			b := segment[i]
			letter := b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
			digit := b >= '0' && b <= '9'
			if (!letter && !digit) || (i == 0 && digit) {
				return "", false
			}
		}
	}
	return method, true
}

func codexUnexpectedStartupNotificationError(method string) error {
	if token, ok := codexMethodDiagnostic(method); ok {
		return codexInitError("server sent an unexpected startup notification: " + token)
	}
	return codexInitError("server sent an unexpected startup notification")
}

// notification admits only startup notifications known to be harmless metadata for this phase.
// Server requests and every turn, tool, environment, approval or unknown notification fail the
// process closed rather than being silently consumed before the first turn.
func (c *codexStartup) notification(m rpcMessage) error {
	if len(m.ID) != 0 {
		return codexInitError("server sent a request during startup")
	}
	if !rawObject(m.Params) {
		return codexInitError("startup notification was malformed")
	}
	switch m.Method {
	case "thread/started":
		var p struct {
			Thread json.RawMessage `json:"thread"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !rawObject(p.Thread) {
			return codexInitError("thread started notification was malformed")
		}
		var th struct {
			ID *string `json:"id"`
		}
		if json.Unmarshal(p.Thread, &th) != nil || th.ID == nil {
			return codexInitError("thread started notification was malformed")
		}
		return c.observeThreadID(*th.ID)
	case "thread/status/changed":
		var p struct {
			ThreadID *string         `json:"threadId"`
			Status   json.RawMessage `json:"status"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ThreadID == nil || !rawObject(p.Status) {
			return codexInitError("thread status notification was malformed")
		}
		var st struct {
			Type *string `json:"type"`
		}
		if json.Unmarshal(p.Status, &st) != nil || st.Type == nil || *st.Type != "idle" {
			return codexInitError("thread status changed before the first turn")
		}
		return c.observeThreadID(*p.ThreadID)
	case "mcpServer/startupStatus/updated":
		var p struct {
			Name          *string         `json:"name"`
			Status        *string         `json:"status"`
			ThreadID      json.RawMessage `json:"threadId"`
			EnvironmentID json.RawMessage `json:"environmentId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Name == nil || p.Status == nil {
			return codexInitError("MCP startup notification was malformed")
		}
		switch *p.Status {
		case "starting", "ready":
		case "failed", "cancelled":
			return codexInitError("the fazai MCP server did not start")
		default:
			return codexInitError("MCP startup notification was malformed")
		}
		if *p.Name != mcpServerName {
			return codexInitError("an unexpected MCP server started")
		}
		if len(bytes.TrimSpace(p.EnvironmentID)) != 0 && !rawIsNull(p.EnvironmentID) {
			return codexInitError("MCP startup used an environment registration")
		}
		if threadID, present, ok := rawNullableString(p.ThreadID); !ok {
			return codexInitError("MCP startup notification was malformed")
		} else if present {
			return c.observeThreadID(threadID)
		}
		return nil
	case "account/updated":
		// Advisory metadata is never proof of login; account/read remains authoritative.
		if !validCodexAccountUpdate(m.Params) {
			return codexInitError("account update notification was not valid managed ChatGPT metadata")
		}
		return nil
	case "account/rateLimits/updated":
		if !validCodexRateLimitsUpdate(m.Params) {
			return codexInitError("account rate-limit notification was malformed")
		}
		return nil
	case codexRemoteControlStatusChanged:
		if !validCodexRemoteControlDisabled(m.Params) {
			return codexInitError(codexRemoteControlDisabledRejection)
		}
		return nil
	case "warning":
		if c.logsBlocked && isCodexLogsBlockedWarning(m.Params) {
			return nil
		}
		return codexUnexpectedStartupNotificationError(m.Method)
	default:
		return codexUnexpectedStartupNotificationError(m.Method)
	}
}

func (c *codexStartup) verifyAccount(ctx context.Context) error {
	var out struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenAIAuth *bool           `json:"requiresOpenaiAuth"`
	}
	if err := c.call(ctx, "account/read", map[string]any{"refreshToken": false}, &out); err != nil {
		return err
	}
	if out.RequiresOpenAIAuth == nil || !*out.RequiresOpenAIAuth {
		return codexInitError("account response did not verify the OpenAI provider requirement")
	}
	if !rawObject(out.Account) {
		return codexInitError("account response did not verify a ChatGPT login")
	}
	var account struct {
		Type          *string         `json:"type"`
		Email         json.RawMessage `json:"email"`
		PlanType      *string         `json:"planType"`
		WorkspaceName json.RawMessage `json:"workspaceName"`
	}
	if json.Unmarshal(out.Account, &account) != nil || account.Type == nil || *account.Type != "chatgpt" {
		return codexInitError("account is not a ChatGPT subscription login")
	}
	if !rawPresentNullableString(account.Email) || account.PlanType == nil || *account.PlanType == "" {
		return codexInitError("ChatGPT account metadata was malformed")
	}
	if len(bytes.TrimSpace(account.WorkspaceName)) != 0 && !rawPresentNullableString(account.WorkspaceName) {
		return codexInitError("ChatGPT account metadata was malformed")
	}
	return nil
}

func rawPresentNullableString(raw json.RawMessage) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	if rawIsNull(raw) {
		return true
	}
	var s string
	return json.Unmarshal(raw, &s) == nil
}

type codexEffortOption struct {
	ReasoningEffort *string `json:"reasoningEffort"`
	Description     *string `json:"description"`
}

type codexModel struct {
	model            string
	hidden           bool
	isDefault        bool
	inputModalities  []string
	supportedEfforts []string
}

var errCodexModelEntry = errors.New("invalid model entry")

func (m *codexModel) UnmarshalJSON(b []byte) error {
	var raw struct {
		ID                        *string         `json:"id"`
		Model                     *string         `json:"model"`
		DisplayName               *string         `json:"displayName"`
		Description               *string         `json:"description"`
		Hidden                    *bool           `json:"hidden"`
		IsDefault                 *bool           `json:"isDefault"`
		InputModalities           json.RawMessage `json:"inputModalities"`
		SupportedReasoningEfforts json.RawMessage `json:"supportedReasoningEfforts"`
		DefaultReasoningEffort    *string         `json:"defaultReasoningEffort"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return errCodexModelEntry
	}
	if raw.ID == nil || raw.Model == nil || raw.DisplayName == nil || raw.Description == nil || raw.Hidden == nil || raw.IsDefault == nil || raw.DefaultReasoningEffort == nil {
		return errCodexModelEntry
	}
	if *raw.ID == "" || *raw.Model == "" || *raw.DefaultReasoningEffort == "" {
		return errCodexModelEntry
	}
	// The installed 0.177.4 Model schema explicitly defaults a missing inputModalities field
	// to [text, image]. The field itself is non-null, so null is malformed rather than an
	// omitted capability assertion.
	modalities := []string{"text", "image"}
	if len(bytes.TrimSpace(raw.InputModalities)) != 0 {
		if rawIsNull(raw.InputModalities) || json.Unmarshal(raw.InputModalities, &modalities) != nil {
			return errCodexModelEntry
		}
		for _, modality := range modalities {
			switch modality {
			case "text", "image", "audio":
			default:
				return errCodexModelEntry
			}
		}
	}
	var effortOptions []codexEffortOption
	if len(bytes.TrimSpace(raw.SupportedReasoningEfforts)) == 0 || rawIsNull(raw.SupportedReasoningEfforts) || json.Unmarshal(raw.SupportedReasoningEfforts, &effortOptions) != nil {
		return errCodexModelEntry
	}
	efforts := make([]string, 0, len(effortOptions))
	for _, opt := range effortOptions {
		if opt.ReasoningEffort == nil || *opt.ReasoningEffort == "" || opt.Description == nil {
			return errCodexModelEntry
		}
		efforts = append(efforts, *opt.ReasoningEffort)
	}
	*m = codexModel{
		model:            *raw.Model,
		hidden:           *raw.Hidden,
		isDefault:        *raw.IsDefault,
		inputModalities:  append([]string(nil), modalities...),
		supportedEfforts: efforts,
	}
	return nil
}

func (c *codexStartup) listModels(ctx context.Context) ([]codexModel, error) {
	var out []codexModel
	var cursor any
	seenCursors := map[string]bool{}
	for page := 0; page < codexMaxListPages; page++ {
		params := map[string]any{
			"modelProvider": codexProviderID,
			"includeHidden": true,
			"limit":         codexListPageLimit,
			"cursor":        cursor,
		}
		var resp struct {
			Data       json.RawMessage `json:"data"`
			NextCursor *string         `json:"nextCursor"`
		}
		if err := c.call(ctx, "model/list", params, &resp); err != nil {
			return nil, err
		}
		if !rawNonNullArray(resp.Data) {
			return nil, codexInitError("model catalog response was malformed")
		}
		var models []codexModel
		if err := json.Unmarshal(resp.Data, &models); err != nil {
			return nil, codexInitError("model catalog response was malformed")
		}
		if len(models) > codexListPageLimit {
			return nil, codexInitError("model catalog page exceeded its bound")
		}
		out = append(out, models...)
		if len(out) > codexMaxListEntries {
			return nil, codexInitError("model catalog exceeded its bound")
		}
		if resp.NextCursor == nil {
			if len(out) == 0 {
				return nil, codexInitError("model catalog was empty")
			}
			return out, nil
		}
		if *resp.NextCursor == "" || seenCursors[*resp.NextCursor] {
			return nil, codexInitError("model catalog pagination did not advance")
		}
		seenCursors[*resp.NextCursor] = true
		cursor = *resp.NextCursor
	}
	return nil, codexInitError("model catalog pagination exceeded its bound")
}

func modelHasVision(m codexModel) bool {
	for _, modality := range m.inputModalities {
		if modality == "image" {
			return true
		}
	}
	return false
}

func selectCodexModel(asked string, models []codexModel) (codexModel, *codexModelFallback, error) {
	defaults := 0
	seen := map[string]bool{}
	var defaultModel codexModel
	for _, m := range models {
		if m.model == "" || seen[m.model] {
			return codexModel{}, nil, codexInitError("model catalog contained an invalid or duplicate model")
		}
		seen[m.model] = true
		if m.isDefault {
			defaults++
			defaultModel = m
		}
	}
	if defaults > 1 {
		return codexModel{}, nil, codexInitError("model catalog did not contain exactly one default model")
	}

	var selected codexModel
	found := false
	if asked != "" {
		for _, m := range models {
			// Hidden entries are reserved catalog metadata, not user-selectable alternatives. The
			// one exception is the authoritative default itself, whose hidden flag does not make
			// a different model the default.
			if m.model == asked && modelHasVision(m) && (!m.hidden || m.isDefault) {
				selected = m
				found = true
				break
			}
		}
	}
	if found {
		return selected, nil, nil
	}
	if defaults != 1 {
		return codexModel{}, nil, codexInitError("model catalog did not contain exactly one default model")
	}
	if !modelHasVision(defaultModel) {
		return codexModel{}, nil, codexInitError("the default model cannot see images")
	}
	if asked == "" {
		return defaultModel, nil, nil
	}
	return defaultModel, &codexModelFallback{asked: asked, effective: defaultModel.model}, nil
}

func liveCodexModel(models []codexModel, name string) (codexModel, bool) {
	for _, m := range models {
		if m.model == name {
			return m, true
		}
	}
	return codexModel{}, false
}

func supportedCodexEffort(m codexModel, effort string) string {
	if effort == "" {
		return ""
	}
	for _, advertised := range m.supportedEfforts {
		if advertised == effort {
			return effort
		}
	}
	return ""
}

type codexThreadInfo struct {
	id             string
	effectiveModel string
}

type codexThread struct {
	ID            *string         `json:"id"`
	Cwd           *string         `json:"cwd"`
	Ephemeral     *bool           `json:"ephemeral"`
	ModelProvider *string         `json:"modelProvider"`
	Model         json.RawMessage `json:"model"`
	Environments  json.RawMessage `json:"environments"`
	Path          json.RawMessage `json:"path"`
}

func (c *codexStartup) startThread(ctx context.Context, opts Options, spec *codexLaunchSpec, model string) (codexThreadInfo, error) {
	params := map[string]any{
		"model":                      model,
		"modelProvider":              codexProviderID,
		"allowProviderModelFallback": true,
		"cwd":                        spec.cwd,
		"approvalPolicy":             "never",
		"approvalsReviewer":          "user",
		"sandbox":                    "read-only",
		"baseInstructions":           systemPromptWithSuffix(opts.PromptSuffix),
		"ephemeral":                  true,
		"environments":               []any{},
		"dynamicTools":               []any{},
	}
	var out struct {
		Thread                json.RawMessage `json:"thread"`
		Model                 *string         `json:"model"`
		ModelProvider         *string         `json:"modelProvider"`
		Cwd                   *string         `json:"cwd"`
		ApprovalPolicy        json.RawMessage `json:"approvalPolicy"`
		ApprovalsReviewer     json.RawMessage `json:"approvalsReviewer"`
		Sandbox               json.RawMessage `json:"sandbox"`
		InstructionSources    json.RawMessage `json:"instructionSources"`
		RuntimeWorkspaceRoots json.RawMessage `json:"runtimeWorkspaceRoots"`
		DisabledPluginIDs     json.RawMessage `json:"disabledPluginIds"`
	}
	if err := c.call(ctx, "thread/start", params, &out); err != nil {
		return codexThreadInfo{}, err
	}
	if out.Model == nil || *out.Model == "" || out.ModelProvider == nil || out.Cwd == nil || !rawObject(out.Thread) {
		return codexThreadInfo{}, codexInitError("thread start response was incomplete")
	}
	if *out.ModelProvider != codexProviderID {
		return codexThreadInfo{}, codexInitError("thread used the wrong model provider")
	}
	if filepath.Clean(*out.Cwd) != filepath.Clean(spec.cwd) {
		return codexThreadInfo{}, codexInitError("thread used the wrong working directory")
	}
	if !bytes.Equal(bytes.TrimSpace(out.ApprovalPolicy), []byte(`"never"`)) {
		return codexThreadInfo{}, codexInitError("thread approvals were not disabled")
	}
	if reviewer, present, ok := rawNullableString(out.ApprovalsReviewer); !ok || !present || reviewer != "user" {
		return codexThreadInfo{}, codexInitError("thread approval reviewer was not the user")
	}
	var sandbox struct {
		Type          *string `json:"type"`
		NetworkAccess bool    `json:"networkAccess"`
	}
	if !rawObject(out.Sandbox) || json.Unmarshal(out.Sandbox, &sandbox) != nil || sandbox.Type == nil || *sandbox.Type != "readOnly" || sandbox.NetworkAccess {
		return codexThreadInfo{}, codexInitError("thread sandbox was not read-only without network")
	}
	if len(bytes.TrimSpace(out.InstructionSources)) != 0 && !rawEmptyArray(out.InstructionSources) {
		return codexThreadInfo{}, codexInitError("thread loaded instruction sources")
	}
	if len(bytes.TrimSpace(out.RuntimeWorkspaceRoots)) != 0 && !rawEmptyArray(out.RuntimeWorkspaceRoots) {
		return codexThreadInfo{}, codexInitError("thread exposed workspace roots")
	}
	if len(bytes.TrimSpace(out.DisabledPluginIDs)) != 0 && !rawStringArray(out.DisabledPluginIDs) {
		return codexThreadInfo{}, codexInitError("thread response had malformed disabled plugin metadata")
	}

	var th codexThread
	if json.Unmarshal(out.Thread, &th) != nil || th.ID == nil || th.Cwd == nil || th.Ephemeral == nil || th.ModelProvider == nil {
		return codexThreadInfo{}, codexInitError("thread object was incomplete")
	}
	if *th.ID == "" {
		return codexThreadInfo{}, codexInitError("thread id was invalid")
	}
	if !*th.Ephemeral {
		return codexThreadInfo{}, codexInitError("thread was not ephemeral")
	}
	if len(bytes.TrimSpace(th.Environments)) == 0 || !rawEmptyArray(th.Environments) {
		return codexThreadInfo{}, codexInitError("thread environments were not an explicit empty list")
	}
	if len(bytes.TrimSpace(th.Path)) != 0 && !rawIsNull(th.Path) {
		return codexThreadInfo{}, codexInitError("ephemeral thread was materialized on disk")
	}
	if filepath.Clean(*th.Cwd) != filepath.Clean(spec.cwd) {
		return codexThreadInfo{}, codexInitError("thread object used the wrong working directory")
	}
	if *th.ModelProvider != codexProviderID {
		return codexThreadInfo{}, codexInitError("thread object used the wrong model provider")
	}
	if threadModel, present, ok := rawNullableString(th.Model); !ok {
		return codexThreadInfo{}, codexInitError("thread object model was malformed")
	} else if present && threadModel != *out.Model {
		return codexThreadInfo{}, codexInitError("thread object model disagreed with thread start")
	}
	return codexThreadInfo{id: *th.ID, effectiveModel: *out.Model}, nil
}

type codexMCPTool struct {
	Name        *string         `json:"name"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func (c *codexStartup) verifyMCP(ctx context.Context, threadID string) ([]string, error) {
	var statuses []json.RawMessage
	var cursor any
	seenCursors := map[string]bool{}
	pagesDone := false
	for page := 0; page < codexMaxListPages; page++ {
		params := map[string]any{
			"threadId": threadID,
			"detail":   "full",
			"limit":    codexListPageLimit,
			"cursor":   cursor,
		}
		var resp struct {
			Data       json.RawMessage `json:"data"`
			NextCursor *string         `json:"nextCursor"`
		}
		if err := c.call(ctx, "mcpServerStatus/list", params, &resp); err != nil {
			return nil, err
		}
		if !rawNonNullArray(resp.Data) {
			return nil, codexInitError("MCP status response was malformed")
		}
		var page []json.RawMessage
		if err := json.Unmarshal(resp.Data, &page); err != nil {
			return nil, codexInitError("MCP status response was malformed")
		}
		if len(page) > codexListPageLimit {
			return nil, codexInitError("MCP status page exceeded its bound")
		}
		statuses = append(statuses, page...)
		if len(statuses) > codexMaxListEntries {
			return nil, codexInitError("MCP status response exceeded its bound")
		}
		if resp.NextCursor == nil {
			pagesDone = true
			break
		}
		if *resp.NextCursor == "" || seenCursors[*resp.NextCursor] {
			return nil, codexInitError("MCP status pagination did not advance")
		}
		seenCursors[*resp.NextCursor] = true
		cursor = *resp.NextCursor
	}
	if !pagesDone {
		return nil, codexInitError("MCP status pagination exceeded its bound")
	}
	if len(statuses) != 1 {
		return nil, codexInitError("MCP inventory did not contain exactly one server")
	}
	return verifyCodexFazaiMCP(statuses[0])
}

func verifyCodexFazaiMCP(raw json.RawMessage) ([]string, error) {
	var st struct {
		Name              *string         `json:"name"`
		AuthStatus        *string         `json:"authStatus"`
		EnvironmentID     json.RawMessage `json:"environmentId"`
		PluginID          json.RawMessage `json:"pluginId"`
		HTTPOrigin        json.RawMessage `json:"httpOrigin"`
		HTTPURL           json.RawMessage `json:"httpUrl"`
		RuntimeStatus     json.RawMessage `json:"runtimeStatus"`
		ServerInfo        json.RawMessage `json:"serverInfo"`
		Tools             json.RawMessage `json:"tools"`
		ToolsError        json.RawMessage `json:"toolsError"`
		Resources         json.RawMessage `json:"resources"`
		ResourceTemplates json.RawMessage `json:"resourceTemplates"`
	}
	if !rawObject(raw) || json.Unmarshal(raw, &st) != nil || st.Name == nil || st.AuthStatus == nil {
		return nil, codexInitError("MCP server status was malformed")
	}
	if *st.Name != mcpServerName {
		return nil, codexInitError("MCP inventory contained an unexpected server")
	}
	switch *st.AuthStatus {
	case "unknown", "unsupported":
	default:
		return nil, codexInitError("fazai MCP server reported an unexpected authentication state")
	}
	for _, registration := range []json.RawMessage{st.EnvironmentID, st.PluginID, st.HTTPOrigin, st.HTTPURL} {
		if len(bytes.TrimSpace(registration)) != 0 && !rawIsNull(registration) {
			return nil, codexInitError("MCP server used an unexpected registration")
		}
	}
	runtimeStatus, present, ok := rawNullableString(st.RuntimeStatus)
	if !ok || !present || runtimeStatus != "connected" {
		return nil, codexInitError("the fazai MCP server is not connected")
	}
	if len(bytes.TrimSpace(st.ToolsError)) != 0 && !rawIsNull(st.ToolsError) {
		return nil, codexInitError("fazai MCP tool discovery failed")
	}
	if !rawNonNullArray(st.Resources) || !rawEmptyArray(st.Resources) || !rawNonNullArray(st.ResourceTemplates) || !rawEmptyArray(st.ResourceTemplates) {
		return nil, codexInitError("fazai MCP server exposed unexpected resources")
	}
	if !rawObject(st.ServerInfo) {
		return nil, codexInitError("fazai MCP server identity was unavailable")
	}
	var info struct {
		Name *string `json:"name"`
	}
	if json.Unmarshal(st.ServerInfo, &info) != nil || info.Name == nil || *info.Name != mcpServerName {
		return nil, codexInitError("fazai MCP server identity was invalid")
	}
	if !rawObject(st.Tools) {
		return nil, codexInitError("fazai MCP tools were malformed")
	}
	var tools map[string]codexMCPTool
	if err := json.Unmarshal(st.Tools, &tools); err != nil {
		return nil, codexInitError("fazai MCP tools were malformed")
	}
	if len(tools) == 0 {
		return nil, codexInitError("fazai MCP server advertised no tools")
	}
	canonical := make(map[string]bool, len(tools))
	for key, tool := range tools {
		// Upstream inventory keys the map by the raw MCP tool name (for example open_widget)
		// and carries the raw descriptor name too. Accept either raw or already-qualified
		// spellings on either side, but only when both normalize to the same canonical name.
		keyName, keyOK := canonicalCodexFazaiTool(key)
		if tool.Name == nil {
			return nil, codexInitError("fazai MCP advertised an invalid tool")
		}
		descriptorName, descriptorOK := canonicalCodexFazaiTool(*tool.Name)
		if !keyOK || !descriptorOK || keyName != descriptorName || !rawObject(tool.InputSchema) {
			return nil, codexInitError("fazai MCP advertised an invalid tool")
		}
		if canonical[keyName] {
			return nil, codexInitError("fazai MCP advertised duplicate tools")
		}
		canonical[keyName] = true
	}
	out := make([]string, 0, len(canonical))
	for name := range canonical {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func canonicalCodexFazaiTool(raw string) (string, bool) {
	name := raw
	if strings.HasPrefix(name, toolPrefix) {
		name = strings.TrimPrefix(name, toolPrefix)
	} else if strings.HasPrefix(name, "mcp__") {
		return "", false
	}
	if !validMCPToolName(name) {
		return "", false
	}
	return toolPrefix + name, true
}

func validMCPToolName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}
