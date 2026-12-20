package main

// The M1 vertical slice with real processes: the daemon core, the real agent session and the real
// `fazai mcp` child (runMCP over stdio and the IPC socket), with only `claude` itself faked by a
// helper mode of this test binary. The fake speaks Claude Code's stream-json on stdin/stdout and
// MCP to the child named in its --mcp-config, exactly as Claude would. It never touches the real
// desktop, Hex, the network or a Claude account, and it keeps images in memory only.
//
// The helper modes are selected by wrapper scripts written to a private temp dir (exec replacement,
// so the wrapper's PID is the helper's); nothing outside that dir is touched.

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
)

func TestMain(m *testing.M) {
	switch os.Getenv("FAZAI_TEST_HELPER") {
	case "claude":
		os.Exit(runFakeClaude())
	case "mcp":
		args := os.Args[1:]
		if len(args) > 0 && args[0] == "mcp" {
			args = args[1:]
		}
		if err := runMCP(args); err != nil {
			fmt.Fprintln(os.Stderr, "fazai mcp:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// ---- fake claude process ----

func runFakeClaude() int {
	fc, err := startFakeClaude(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	defer fc.close()
	return fc.serve()
}

type fakeClaudeProc struct {
	child  *exec.Cmd
	in     io.WriteCloser
	out    *bufio.Reader
	nextID int
	stdin  *bufio.Reader
	enc    *json.Encoder
	signal string // dir the test drops signal files in
	tools  []string
	inited bool
}

// mcpConfigArg returns the --mcp-config value (inline JSON or a file path).
func mcpConfigArg(args []string) (string, error) {
	for i, a := range args {
		v := ""
		switch {
		case a == "--mcp-config" && i+1 < len(args):
			v = args[i+1]
		case strings.HasPrefix(a, "--mcp-config="):
			v = strings.TrimPrefix(a, "--mcp-config=")
		default:
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(v), "{") {
			return v, nil
		}
		b, err := os.ReadFile(v)
		return string(b), err
	}
	return "", errors.New("no --mcp-config")
}

func startFakeClaude(args []string) (*fakeClaudeProc, error) {
	raw, err := mcpConfigArg(args)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, fmt.Errorf("mcp config: %w", err)
	}
	spec, ok := cfg.MCPServers["fazai"]
	if !ok || spec.Command == "" {
		return nil, errors.New("mcp config has no fazai server")
	}
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Env = os.Environ()
	for k, v := range spec.Env {
		if k == "FAZAI_MCP_SESSION" && os.Getenv("FAZAI_FAKE_SCENARIO") == "wrongcap" {
			v += "x" // a client that guessed the capability wrong
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	recordPIDs(os.Getpid(), cmd.Process.Pid)
	fc := &fakeClaudeProc{
		child: cmd, in: in, out: bufio.NewReaderSize(out, 1<<22),
		stdin: bufio.NewReaderSize(os.Stdin, 1<<20), enc: json.NewEncoder(os.Stdout),
		signal: os.Getenv("FAZAI_FAKE_SIGNALS"),
	}
	return fc, nil
}

// recordPIDs lets the test prove nothing outlives shutdown.
func recordPIDs(claude, mcpChild int) {
	path := os.Getenv("FAZAI_FAKE_PIDS")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	// The start time identifies the process, so a reused pid is never mistaken for it later.
	for _, p := range []struct {
		kind string
		pid  int
	}{{"claude", claude}, {"mcp", mcpChild}} {
		start, _ := procStart(p.pid)
		fmt.Fprintf(f, "%s %d %s\n", p.kind, p.pid, start)
	}
}

// procStat returns the process's start time in clock ticks since boot (field 22 of
// /proc/<pid>/stat) and whether it is a zombie. ok is false when the process is gone.
func procStat(pid int) (start string, zombie, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return "", false, false
	}
	f := strings.Fields(s[i+2:]) // state is field 3, so starttime (22) is index 19
	if len(f) < 20 {
		return "", false, false
	}
	return f[19], f[0] == "Z" || f[0] == "X", true
}

func procStart(pid int) (string, bool) {
	start, _, ok := procStat(pid)
	return start, ok
}

func (fc *fakeClaudeProc) close() {
	_ = fc.in.Close()
	done := make(chan struct{})
	go func() { _ = fc.child.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = fc.child.Process.Kill()
		<-done
	}
}

func (fc *fakeClaudeProc) emit(v any) { _ = fc.enc.Encode(v) }

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (fc *fakeClaudeProc) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fc.in.Write(append(b, '\n'))
	return err
}

func (fc *fakeClaudeProc) request(method string, params any) (int, error) {
	fc.nextID++
	return fc.nextID, fc.send(map[string]any{"jsonrpc": "2.0", "id": fc.nextID, "method": method, "params": params})
}

func (fc *fakeClaudeProc) await(id int) (rpcReply, error) {
	want := strconv.Itoa(id)
	for {
		line, err := fc.out.ReadBytes('\n')
		if err != nil {
			return rpcReply{}, fmt.Errorf("mcp child closed: %w", err)
		}
		var r rpcReply
		if json.Unmarshal(line, &r) != nil || string(r.ID) != want {
			continue // a notification or another reply
		}
		return r, nil
	}
}

func (fc *fakeClaudeProc) call(method string, params any) (rpcReply, error) {
	id, err := fc.request(method, params)
	if err != nil {
		return rpcReply{}, err
	}
	return fc.await(id)
}

// handshake runs MCP initialization and returns the tool names.
func (fc *fakeClaudeProc) handshake() ([]string, error) {
	r, err := fc.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "claude-code", "version": "fake"},
	})
	if err != nil {
		return nil, err
	}
	if r.Error != nil {
		return nil, fmt.Errorf("initialize: %s", r.Error.Message)
	}
	if err := fc.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		return nil, err
	}
	r, err = fc.call("tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	if r.Error != nil {
		return nil, fmt.Errorf("tools/list: %s", r.Error.Message)
	}
	var res struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		return nil, err
	}
	var names []string
	for _, t := range res.Tools {
		names = append(names, t.Name)
	}
	return names, nil
}

type toolOutcome struct {
	isError bool
	text    string
	mime    string
	width   int
	height  int
}

func (o toolOutcome) String() string {
	if o.isError {
		return "failed: " + o.text
	}
	if o.mime != "" {
		return fmt.Sprintf("saw %s %dx%d", o.mime, o.width, o.height)
	}
	return "ok: " + o.text
}

// decodeCall folds a tools/call reply into an outcome, decoding any image in memory only.
func decodeCall(r rpcReply) toolOutcome {
	if r.Error != nil {
		return toolOutcome{isError: true, text: r.Error.Message}
	}
	var res struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		} `json:"content"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		return toolOutcome{isError: true, text: "bad result: " + err.Error()}
	}
	o := toolOutcome{isError: res.IsError}
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			o.text += c.Text
		case "image":
			raw, err := base64.StdEncoding.DecodeString(c.Data)
			if err != nil {
				return toolOutcome{isError: true, text: "image is not base64"}
			}
			m, format, err := image.Decode(bytes.NewReader(raw))
			if err != nil || format != "png" {
				return toolOutcome{isError: true, text: "image is not a decodable png"}
			}
			o.mime, o.width, o.height = c.MimeType, m.Bounds().Dx(), m.Bounds().Dy()
		}
	}
	return o
}

// callTool calls a tool. The daemon authorizes a session when it has processed init, which can
// trail the fake's own init line by a moment, so an authorization refusal is retried briefly.
func (fc *fakeClaudeProc) callTool(name string, args any) toolOutcome {
	var o toolOutcome
	for try := 0; try < 20; try++ {
		r, err := fc.call("tools/call", map[string]any{"name": name, "arguments": args})
		if err != nil {
			return toolOutcome{isError: true, text: err.Error()}
		}
		o = decodeCall(r)
		if !(o.isError && strings.Contains(o.text, "not authorized")) {
			return o
		}
		time.Sleep(50 * time.Millisecond)
	}
	return o
}

func (fc *fakeClaudeProc) waitSignal(name string) bool {
	if fc.signal == "" {
		return false
	}
	path := filepath.Join(fc.signal, name)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

const fakeSessionID = "fake-session"

func (fc *fakeClaudeProc) serve() int {
	names, err := fc.handshake()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	for _, n := range names {
		fc.tools = append(fc.tools, "mcp__fazai__"+n)
	}
	for {
		line, err := fc.stdin.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			fc.handle(line)
		}
		if err != nil {
			return 0
		}
	}
}

// ensureInit emits the system init message. Claude Code only does so once it has its first user
// message, and the agent writes that message before waiting for init.
func (fc *fakeClaudeProc) ensureInit() {
	if fc.inited {
		return
	}
	fc.inited = true
	fc.emit(map[string]any{
		"type": "system", "subtype": "init", "session_id": fakeSessionID, "model": "fake-model",
		"tools": fc.tools, "mcp_servers": []map[string]string{{"name": "fazai", "status": "connected"}},
		"permissionMode": "default", "apiKeySource": "none",
	})
}

func userText(line []byte) (string, bool) {
	var m struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "user" {
		return "", false
	}
	var s string
	if json.Unmarshal(m.Message.Content, &s) == nil {
		return s, true
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			s += b.Text
		}
		return s, true
	}
	return "", false
}

func (fc *fakeClaudeProc) handle(line []byte) {
	var ctl struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(line, &ctl)
	if ctl.Type == "control_request" {
		fc.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": ctl.RequestID}})
		return
	}
	text, ok := userText(line)
	if !ok {
		return
	}
	fc.ensureInit()
	reply := "no scenario for: " + text
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "m2-tour"):
		reply = fc.m2Tour() // daemon_core_m2_test.go
	case strings.Contains(lower, "click-cancel"):
		reply = fc.clickCancel()
	case strings.Contains(lower, "screenshot"):
		fc.emitToolUse("toolu_1", "screenshot", map[string]any{})
		reply = fc.callTool("screenshot", map[string]any{}).String()
	}
	fc.streamReply(reply)
}

func (fc *fakeClaudeProc) emitToolUse(id, name string, input any) {
	fc.emit(map[string]any{"type": "assistant", "session_id": fakeSessionID, "message": map[string]any{
		"id": "msg_" + id, "role": "assistant", "model": "fake-model",
		"content": []any{map[string]any{"type": "tool_use", "id": id, "name": "mcp__fazai__" + name, "input": input}},
	}})
}

// clickCancel grounds with a screenshot, starts a click that waits for approval, then withdraws it
// with notifications/cancelled once the test says the approval is showing, and finishes the turn
// only after the test saw the daemon deny it (so a cancel that did nothing hangs, and fails).
func (fc *fakeClaudeProc) clickCancel() string {
	if o := fc.callTool("screenshot", map[string]any{}); o.isError {
		return "screenshot " + o.String()
	}
	fc.emitToolUse("toolu_2", "click", map[string]any{"x": 300, "y": 200})
	id, err := fc.request("tools/call", map[string]any{"name": "click", "arguments": map[string]any{"x": 300, "y": 200}})
	if err != nil {
		return "click not sent: " + err.Error()
	}
	if !fc.waitSignal("approval-shown") {
		return "click-cancel: never told the approval was showing"
	}
	_ = fc.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id, "reason": "user"}})
	if !fc.waitSignal("approval-denied") {
		return "click-cancel: the daemon never denied the approval"
	}
	return "click cancelled"
}

// streamReply emits the reply the way Claude Code does: partial deltas, then the whole message,
// then the terminal result.
func (fc *fakeClaudeProc) streamReply(text string) {
	ev := func(e map[string]any) {
		fc.emit(map[string]any{"type": "stream_event", "session_id": fakeSessionID, "event": e})
	}
	ev(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_r", "role": "assistant", "content": []any{}}})
	ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	half := len(text) / 2
	for _, part := range []string{text[:half], text[half:]} {
		ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": part}})
	}
	ev(map[string]any{"type": "content_block_stop", "index": 0})
	fc.emit(map[string]any{"type": "assistant", "session_id": fakeSessionID, "message": map[string]any{
		"id": "msg_r", "role": "assistant", "model": "fake-model",
		"content": []any{map[string]any{"type": "text", "text": text}},
	}})
	ev(map[string]any{"type": "message_stop"})
	fc.emit(map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "duration_ms": 5, "duration_api_ms": 3,
		"num_turns": 1, "result": text, "session_id": fakeSessionID, "total_cost_usd": 0,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1},
	})
}

// ---- test side ----

// fakeEnv is the private directory holding the wrapper scripts, pid log and signal files.
type fakeEnv struct {
	dir, claude, mcp, pids, signals string
}

func newFakeEnv(t *testing.T, scenario string) fakeEnv {
	t.Helper()
	dir, err := os.MkdirTemp("", "fzfake")
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-in first-out: the harness (registered after this) closes first, then the
	// processes are checked, then the directory goes. This also holds when a test fails early.
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := fakeEnv{dir: dir, claude: filepath.Join(dir, "claude"), mcp: filepath.Join(dir, "fazai"),
		pids: filepath.Join(dir, "pids"), signals: filepath.Join(dir, "signals")}
	if err := os.Mkdir(e.signals, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, helper string) {
		script := fmt.Sprintf("#!/bin/sh\nFAZAI_TEST_HELPER=%s FAZAI_FAKE_SCENARIO=%s FAZAI_FAKE_PIDS=%s FAZAI_FAKE_SIGNALS=%s exec %s \"$@\"\n",
			shellQuote(helper), shellQuote(scenario), shellQuote(e.pids), shellQuote(e.signals), shellQuote(self))
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(e.claude, "claude")
	write(e.mcp, "mcp")
	t.Cleanup(func() { e.wantGone(t) })
	return e
}

// shellQuote single-quotes s for /bin/sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (e fakeEnv) signal(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.signals, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// recProc is a process the fakes recorded: its pid and the start time that identifies it.
type recProc struct {
	pid   int
	start string
}

func (e fakeEnv) recorded(t *testing.T) (claude, mcp []recProc) {
	t.Helper()
	b, err := os.ReadFile(e.pids)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 {
			continue
		}
		pid, err := strconv.Atoi(f[1])
		if err != nil {
			continue
		}
		p := recProc{pid: pid, start: f[2]}
		if f[0] == "claude" {
			claude = append(claude, p)
		} else {
			mcp = append(mcp, p)
		}
	}
	return claude, mcp
}

// alive is true only for the very process that was recorded: a gone or zombie process, or a pid
// since reused by another process (different start time), is not alive.
func (p recProc) alive() bool {
	start, zombie, ok := procStat(p.pid)
	return ok && !zombie && start == p.start
}

// wantGone fails the test if any recorded process is still running after a bounded wait. It only
// observes: stopping children is the agent's job, and killing by a logged pid could hit a reused one.
func (e fakeEnv) wantGone(t *testing.T) {
	t.Helper()
	cl, mc := e.recorded(t)
	for _, p := range append(cl, mc...) {
		deadline := time.Now().Add(waitFor)
		for p.alive() {
			if time.Now().After(deadline) {
				t.Errorf("process %d outlived shutdown", p.pid)
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// processHarness wires the real agent session to the fake claude wrapper.
func processHarness(t *testing.T, e fakeEnv, settings *core.Settings) *harness {
	t.Helper()
	return newHarness(t, harnessOpts{settings: settings, mod: func(d *coreDeps, sock string) {
		d.NewAgent = orchestrator.Claude
		d.Agent = agent.Options{
			Executable: e.claude, MCPExecutable: e.mcp, Socket: sock,
			InterruptTimeout: 2 * time.Second, ShutdownTimeout: 2 * time.Second,
		}
	}})
}

func (c *collector) reply() string {
	for i := len(c.seen) - 1; i >= 0; i-- {
		if c.seen[i].Kind == core.EvAssistantMessage {
			return c.seen[i].Text
		}
	}
	return ""
}

func TestVerticalTypedAskWithFakeClaude(t *testing.T) {
	posixOnly(t)
	e := newFakeEnv(t, "")
	h := processHarness(t, e, nil)
	c := h.subscribe()

	h.ask("take a screenshot")
	c.untilState(core.StateDone)
	if got := c.reply(); got != "saw image/png 1280x800" {
		t.Errorf("reply = %q, want the decoded image the fake saw", got)
	}
	// Streamed deltas must add up to the final message exactly once.
	if streamed := c.streamed(); streamed == "" || streamed != c.reply() {
		t.Errorf("deltas %q do not add up to the message %q", streamed, c.reply())
	}
	c.wantOrder(
		ofKind(core.EvUserMessage),
		func(ev core.Event) bool {
			return ev.Kind == core.EvStepStarted && ev.Step != nil && ev.Step.Tool == "screenshot"
		},
		func(ev core.Event) bool {
			return ev.Kind == core.EvStepFinished && ev.Step != nil && ev.Step.Status == core.StepOK
		},
		ofKind(core.EvAssistantMessage), ofKind(core.EvTurnDone), inState(core.StateDone),
	)
	if h.screen.Shots != 1 {
		t.Errorf("screen captured %d times, want 1", h.screen.Shots)
	}

	// A follow-up reuses the warm process: still one fake claude.
	c2 := h.subscribe()
	h.ask("take another screenshot")
	c2.untilState(core.StateDone)
	if got := c2.reply(); got != "saw image/png 1280x800" {
		t.Errorf("second reply = %q", got)
	}
	if streamed := c2.streamed(); streamed == "" || streamed != c2.reply() {
		t.Errorf("second turn: deltas %q do not add up to the message %q", streamed, c2.reply())
	}
	if cl, mc := e.recorded(t); len(cl) != 1 || len(mc) != 1 {
		t.Errorf("started %d claude and %d mcp processes, want 1 and 1 (warm session)", len(cl), len(mc))
	}

	h.closeNow()
	e.wantGone(t)
}

func TestVerticalVoiceWithFakeClaude(t *testing.T) {
	posixOnly(t)
	e := newFakeEnv(t, "")
	h := processHarness(t, e, nil)
	h.voice.text = "take a screenshot please"
	c := h.subscribe()

	h.mustCall("ctl.talk", map[string]string{"Action": "start"}, nil)
	c.untilState(core.StateListening)
	h.waitFor("dictation start", func() bool { return h.voice.last() != nil })
	d := h.voice.last()
	select {
	case d.partials <- hexapi.Partial{Stable: "take a", Tentative: "screen"}:
	case <-time.After(waitFor):
		t.Fatal("partials were not consumed")
	}
	if p := c.untilKind(core.EvPartial); p.Text != "take a" || p.Tentative != "screen" {
		t.Errorf("partial = %q + %q", p.Text, p.Tentative)
	}
	h.mustCall("ctl.talk", map[string]string{"Action": "stop"}, nil)
	c.untilState(core.StateDone)
	if um := userMessage(c); um != "take a screenshot please" {
		t.Errorf("user message = %q", um)
	}
	if got := c.reply(); got != "saw image/png 1280x800" {
		t.Errorf("reply = %q", got)
	}
	h.closeNow()
	e.wantGone(t)
}

// streamed joins every delta seen so far.
func (c *collector) streamed() string {
	var b strings.Builder
	for _, ev := range c.seen {
		if ev.Kind == core.EvAssistantDelta {
			b.WriteString(ev.Text)
		}
	}
	return b.String()
}

func userMessage(c *collector) string {
	for _, ev := range c.seen {
		if ev.Kind == core.EvUserMessage {
			return ev.Text
		}
	}
	return ""
}

func TestVerticalWrongCapabilityNeverReachesTools(t *testing.T) {
	posixOnly(t)
	e := newFakeEnv(t, "wrongcap")
	h := processHarness(t, e, nil)
	c := h.subscribe()
	h.ask("take a screenshot")
	c.untilState(core.StateDone)
	got := c.reply()
	if !strings.HasPrefix(got, "failed:") || !strings.Contains(got, "authorized") {
		t.Errorf("reply = %q, want the capability refusal", got)
	}
	if h.screen.Shots != 0 {
		t.Errorf("a call with a wrong capability captured the screen %d time(s)", h.screen.Shots)
	}
	for _, ev := range c.seen {
		if ev.Kind == core.EvStepStarted {
			t.Errorf("a step started for an unauthorized call: %+v", ev.Step)
		}
	}
	h.closeNow()
	e.wantGone(t)
}

func TestVerticalTargetedCancelThroughMCPChild(t *testing.T) {
	posixOnly(t)
	e := newFakeEnv(t, "")
	settings := core.DefaultSettings()
	settings.Approvals = core.ApproveEverything
	h := processHarness(t, e, &settings)
	c := h.subscribe()
	h.ask("take a screenshot and then click-cancel")

	c.untilKind(core.EvApprovalRequested)
	if h.ctl.Status().Pending == nil {
		t.Fatal("approval requested but not pending")
	}
	e.signal(t, "approval-shown") // the fake now withdraws the click with notifications/cancelled
	res := c.until("approval resolved", func(ev core.Event) bool { return ev.Kind == core.EvApprovalResolved })
	if res.Approval == nil || res.Approval.Allowed == nil || *res.Approval.Allowed || res.Approval.Expired {
		t.Errorf("approval resolution = %+v, want denied (not expired)", res.Approval)
	}
	// Resolved while the turn is still running: the cancel did it, not the end of the turn.
	if st := h.ctl.Status(); st.Pending != nil || !st.State.Busy() {
		t.Errorf("after the cancel: pending=%v state=%s, want no approval and a live turn", st.Pending, st.State)
	}
	e.signal(t, "approval-denied")
	c.untilState(core.StateDone)
	if got := c.reply(); got != "click cancelled" {
		t.Errorf("reply = %q", got)
	}
	if hasLine(h.input.Lines(), "click") {
		t.Errorf("a cancelled, unapproved click was injected: %v", h.input.Lines())
	}
	h.closeNow()
	e.wantGone(t)
}

// Shutting down mid-turn kills and reaps the fake claude and its MCP child.
func TestVerticalShutdownReapsProcesses(t *testing.T) {
	posixOnly(t)
	e := newFakeEnv(t, "")
	settings := core.DefaultSettings()
	settings.Approvals = core.ApproveEverything
	h := processHarness(t, e, &settings)
	c := h.subscribe()
	h.ask("take a screenshot and then click-cancel")
	c.untilKind(core.EvApprovalRequested) // the turn is blocked on approval, the fake on a signal

	start := time.Now()
	h.closeNow()
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("shutdown took %v", d)
	}
	e.wantGone(t)
	if cl, mc := e.recorded(t); len(cl) != 1 || len(mc) != 1 {
		t.Errorf("recorded %d claude and %d mcp processes", len(cl), len(mc))
	}
}
