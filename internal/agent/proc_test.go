//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Process tests drive a real child: the fake claude (see fake_test.go). They start processes, so
// they run on Boat or CI, not on the developer laptop.

const (
	testCap    = "cap-secret-123"
	testSocket = "/run/user/1000/fazai-test.sock"
	testMCPExe = "/opt/fazai/bin/fazai"
)

// newFake writes a shell wrapper that re-executes the test binary as the fake claude.
func newFake(t *testing.T, scenario string) (exe, rec string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rec = filepath.Join(dir, "record.json")
	exe = filepath.Join(dir, "claude")
	script := fmt.Sprintf("#!/bin/sh\n%s=%s %s=%s exec '%s' \"$@\"\n", fakeScenarioEnv, scenario, fakeRecordEnv, rec, self)
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, rec
}

// hostileEnv is the daemon's environment: unrelated secrets, API keys and provider overrides
// that must never reach Claude.
func hostileEnv(run string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=/home/fake", "XDG_RUNTIME_DIR=" + run, "LANG=C",
		"ANTHROPIC_API_KEY=sk-ant-secretkey", "ANTHROPIC_AUTH_TOKEN=tok", "ANTHROPIC_BASE_URL=https://evil.example",
		"OPENAI_API_KEY=k", "CLAUDE_CODE_USE_BEDROCK=1", "AWS_SECRET_ACCESS_KEY=aws", "GITHUB_TOKEN=gh",
		"FAZAI_SOCKET=/leak", "FAZAI_MCP_SESSION=leak",
	}
}

func startSession(t *testing.T, scenario string, mod func(*Options)) (*Session, string) {
	t.Helper()
	exe, rec := newFake(t, scenario)
	run := t.TempDir()
	o := Options{
		Executable: exe, MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
		InterruptTimeout: 300 * time.Millisecond, ShutdownTimeout: 500 * time.Millisecond,
		Env: hostileEnv(run),
	}
	if mod != nil {
		mod(&o)
	}
	s, err := New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, rec
}

func doTurn(t *testing.T, s *Session, text string) ([]Event, Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var evs []Event
	res, err := s.Turn(ctx, text, func(e Event) { evs = append(evs, e) })
	return evs, res, err
}

// readRecord waits for the fake's startup record (it is written as the process starts).
func readRecord(t *testing.T, rec string) fakeRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var r fakeRecord
		if b, err := os.ReadFile(rec); err == nil && json.Unmarshal(b, &r) == nil {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake never recorded its start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitDone(t *testing.T, s *Session) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("session never finished")
	}
}

func waitGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d still running", pid)
}

func argAfter(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func kinds(evs []Event) string {
	var out []string
	for _, e := range evs {
		out = append(out, fmt.Sprintf("%T", e))
	}
	return strings.Join(out, ",")
}

func TestProcInvocationCwdAndEnv(t *testing.T) {
	s, rec := startSession(t, "basic", func(o *Options) { o.Model = "opus"; o.Effort = "high" })
	if _, _, err := doTurn(t, s, "hi"); err != nil {
		t.Fatal(err)
	}
	r := readRecord(t, rec)

	for flag, want := range map[string]string{
		"--input-format": "stream-json", "--output-format": "stream-json", "--tools": "",
		"--allowedTools": "mcp__fazai__*", "--permission-mode": "default",
		"--append-system-prompt": systemPrompt, "--model": "opus", "--effort": "high",
	} {
		got, ok := argAfter(r.Args, flag)
		if !ok || got != want {
			t.Errorf("%s = %q (found %v), want %q", flag, got, ok, want)
		}
	}
	for _, flag := range []string{"-p", "--verbose", "--include-partial-messages", "--strict-mcp-config", "--no-session-persistence"} {
		found := false
		for _, a := range r.Args {
			found = found || a == flag
		}
		if !found {
			t.Errorf("flag %s missing from %q", flag, r.Args)
		}
	}
	cfg, _ := argAfter(r.Args, "--mcp-config")
	if !strings.Contains(cfg, `"command":"`+testMCPExe+`"`) || !strings.Contains(cfg, testSocket) {
		t.Errorf("mcp config = %s", cfg)
	}

	// Private, empty, short-lived working directory.
	if len(r.DirList) != 0 {
		t.Errorf("cwd not empty: %v", r.DirList)
	}
	cwd, _ := filepath.EvalSymlinks(r.Cwd)
	run := ""
	for _, kv := range s.opts.Env {
		if v, ok := strings.CutPrefix(kv, "XDG_RUNTIME_DIR="); ok {
			run, _ = filepath.EvalSymlinks(v)
		}
	}
	if filepath.Dir(cwd) != run {
		t.Errorf("cwd %q is not under the runtime dir %q", cwd, run)
	}
	if st, err := os.Stat(r.Cwd); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("cwd stat = %v, %v", st, err)
	}

	// Sanitized environment.
	env := map[string]string{}
	for _, kv := range r.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
		if strings.Contains(v, testCap) || strings.Contains(v, "secretkey") {
			t.Errorf("secret leaked in env %s", k)
		}
	}
	for _, k := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY",
		"CLAUDE_CODE_USE_BEDROCK", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN", "FAZAI_SOCKET", "FAZAI_MCP_SESSION",
	} {
		if _, ok := env[k]; ok {
			t.Errorf("%s reached Claude", k)
		}
	}
	if env["MCP_TOOL_TIMEOUT"] != "600000" || env["HOME"] != "/home/fake" {
		t.Errorf("env = %v", env)
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.Cwd); !os.IsNotExist(err) {
		t.Errorf("private dir survived Close: %v", err)
	}
	waitGone(t, r.PID)
}

func TestProcTwoTurnsSameProcess(t *testing.T) {
	var inits atomic.Int32
	s, _ := startSession(t, "basic", func(o *Options) {
		o.OnInit = func(Init) error { inits.Add(1); return nil }
	})
	evs1, res1, err := doTurn(t, s, "first")
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(evs1); got != "agent.Init,agent.Delta,agent.Delta,agent.Delta,agent.AssistantText" {
		t.Fatalf("events = %s", got)
	}
	in := evs1[0].(Init)
	if in.Model != "fake-model" || len(in.Tools) != 2 || in.PermissionMode != "default" {
		t.Fatalf("init = %+v", in)
	}
	if got := deltaText(evs1); got != "Hello world!" {
		t.Fatalf("deltas = %q", got)
	}
	if at := evs1[len(evs1)-1].(AssistantText); at.Text != "Hello world!" || at.Replace {
		t.Fatalf("assistant text = %+v", at)
	}
	if res1.Cancelled || res1.Model != "fake-model" || res1.CostUSD != 0.01 || res1.Duration != 12*time.Millisecond ||
		res1.Usage != (Usage{1, 2, 3, 4, 1}) || !strings.HasPrefix(res1.SessionID, "sess-") {
		t.Fatalf("result = %+v", res1)
	}

	evs2, res2, err := doTurn(t, s, "second")
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(evs2); got != "agent.Delta,agent.Delta,agent.Delta,agent.AssistantText" {
		t.Fatalf("second turn events = %s", got)
	}
	if res2.SessionID != res1.SessionID {
		t.Fatalf("a new process served the second turn: %s vs %s", res1.SessionID, res2.SessionID)
	}
	if inits.Load() != 1 {
		t.Fatalf("OnInit ran %d times", inits.Load())
	}
	if s.Spent() {
		t.Fatal("session spent after normal turns")
	}
}

func TestProcContinuityOnlyInFirstMessage(t *testing.T) {
	s, _ := startSession(t, "echo", func(o *Options) {
		o.Continuity = []Entry{{RoleUser, "earlier request"}, {RoleAssistant, "earlier answer"}}
	})
	evs, _, err := doTurn(t, s, "hi")
	if err != nil {
		t.Fatal(err)
	}
	first := deltaText(evs)
	for _, want := range []string{"<earlier_conversation>", "User: earlier request", "Assistant: earlier answer"} {
		if !strings.Contains(first, want) {
			t.Errorf("first message lacks %q: %q", want, first)
		}
	}
	if !strings.HasSuffix(first, "hi") {
		t.Errorf("first message = %q", first)
	}
	evs, _, err = doTurn(t, s, "again")
	if err != nil {
		t.Fatal(err)
	}
	if got := deltaText(evs); got != "again" {
		t.Fatalf("second message = %q", got)
	}
}

func TestProcInitGateFailsClosed(t *testing.T) {
	for _, scenario := range []string{"builtin", "notools", "othermcp", "noserver", "twofazai", "pending", "apikey", "nomode"} {
		t.Run(scenario, func(t *testing.T) {
			var inits atomic.Int32
			s, _ := startSession(t, scenario, func(o *Options) {
				o.OnInit = func(Init) error { inits.Add(1); return nil }
			})
			evs, _, err := doTurn(t, s, "hi")
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("err = %v", err)
			}
			for _, e := range evs {
				switch e.(type) {
				case ToolUse, Delta, AssistantText:
					t.Fatalf("event %T admitted", e)
				}
			}
			if inits.Load() != 0 {
				t.Fatal("OnInit ran for an unverified init")
			}
			waitDone(t, s)
			if !s.Spent() {
				t.Fatal("not spent")
			}
			if _, _, err := doTurn(t, s, "again"); !errors.Is(err, ErrClosed) {
				t.Fatalf("later turn err = %v", err)
			}
		})
	}
}

func TestProcUnexpectedActivityKills(t *testing.T) {
	for scenario, want := range map[string]string{
		"badtool":    "outside the allowlist", // final assistant message
		"streamtool": "outside the allowlist", // content_block_start in the partial stream
		"nested":     "nested agent",
	} {
		t.Run(scenario, func(t *testing.T) {
			s, _ := startSession(t, scenario, nil)
			evs, _, err := doTurn(t, s, "hi")
			if !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want %q", err, want)
			}
			for _, e := range evs {
				switch e.(type) {
				case ToolUse, AssistantText:
					t.Fatalf("%T delivered", e)
				}
			}
			waitDone(t, s)
		})
	}
}

func TestProcOnInitBeforeToolUse(t *testing.T) {
	var authorized atomic.Bool
	s, _ := startSession(t, "tool", func(o *Options) {
		o.OnInit = func(in Init) error {
			time.Sleep(50 * time.Millisecond) // the stream is already waiting behind init
			authorized.Store(true)
			return nil
		}
	})
	var tools []ToolUse
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var order []string
	_, err := s.Turn(ctx, "hi", func(e Event) {
		order = append(order, fmt.Sprintf("%T", e))
		if tu, ok := e.(ToolUse); ok {
			if !authorized.Load() {
				t.Error("tool admitted before OnInit finished")
			}
			tools = append(tools, tu)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "mcp__fazai__screenshot" || tools[0].ID != "toolu_1" || string(tools[0].Input) != `{"x":1}` {
		t.Fatalf("tools = %+v (order %v)", tools, order)
	}
	if order[0] != "agent.Init" {
		t.Fatalf("order = %v", order)
	}
}

func TestProcOnInitErrorKillsSession(t *testing.T) {
	s, _ := startSession(t, "basic", func(o *Options) {
		o.OnInit = func(Init) error { return errors.New("capability revoked") }
	})
	evs, _, err := doTurn(t, s, "hi")
	if !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), "capability revoked") {
		t.Fatalf("err = %v", err)
	}
	if len(evs) != 0 {
		t.Fatalf("events = %v", evs)
	}
	waitDone(t, s)
}

func TestProcInterruptKeepsProcessWarm(t *testing.T) {
	s, _ := startSession(t, "hangonce", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var after int
	var cancelled bool
	start := time.Now()
	res, err := s.Turn(ctx, "do it", func(e Event) {
		if cancelled {
			after++
		}
		if d, ok := e.(Delta); ok && d.Text == "Working" {
			cancelled = true
			cancel()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Cancelled {
		t.Fatalf("result = %+v", res)
	}
	if after != 0 {
		t.Fatalf("%d events after cancel", after)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancel was slow")
	}
	if s.Spent() {
		t.Fatal("interrupt killed the warm process")
	}
	_, res2, err := doTurn(t, s, "next")
	if err != nil {
		t.Fatal(err)
	}
	if res2.SessionID != res.SessionID {
		t.Fatalf("process changed: %s vs %s", res.SessionID, res2.SessionID)
	}
}

func TestProcInterruptTimeoutKillsAndReaps(t *testing.T) {
	s, rec := startSession(t, "deaf", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := s.Turn(ctx, "do it", func(e Event) {
		if d, ok := e.(Delta); ok && d.Text == "Working" {
			cancel()
		}
	})
	if err != nil {
		t.Fatalf("a killed cancel is not an error: %v", err)
	}
	if !res.Cancelled {
		t.Fatalf("result = %+v", res)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("Turn returned before the process was reaped")
	}
	if !s.Spent() {
		t.Fatal("not spent after kill fallback")
	}
	waitGone(t, readRecord(t, rec).PID)
	if _, _, err := doTurn(t, s, "again"); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
}

func TestProcCancelBeforeTurnDoesNotSend(t *testing.T) {
	s, _ := startSession(t, "echo", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := s.Turn(ctx, "never sent", func(Event) { t.Error("event for a cancelled turn") })
	if err != nil || !res.Cancelled {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if s.Spent() {
		t.Fatal("spent")
	}
}

func TestProcUnexpectedExitSanitizesDiagnostics(t *testing.T) {
	s, _ := startSession(t, "exit", nil)
	_, _, err := doTurn(t, s, "hi")
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "boom") {
		t.Errorf("no diagnostic in %q", msg)
	}
	if !strings.Contains(msg, "exit status 3") {
		t.Errorf("exit status missing from %q", msg)
	}
	for _, bad := range []string{"sk-ant-abc123", "xyz", testCap} {
		if strings.Contains(msg, bad) {
			t.Errorf("%q leaked in %q", bad, msg)
		}
	}
	waitDone(t, s)
}

func TestProcLargeMessage(t *testing.T) {
	s, _ := startSession(t, "large", nil)
	evs, _, err := doTurn(t, s, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if got := deltaText(evs); len(got) != 3<<20 {
		t.Fatalf("delta bytes = %d", len(got))
	}
	if at := evs[len(evs)-1].(AssistantText); len(at.Text) != 3<<20 {
		t.Fatalf("final bytes = %d", len(at.Text))
	}
}

func TestProcControlRequestsGrantOnlyFazaiTools(t *testing.T) {
	s, _ := startSession(t, "canuse", nil)
	evs, _, err := doTurn(t, s, "hi")
	if err != nil {
		t.Fatal(err)
	}
	got := deltaText(evs)
	if got != "req-0:deny:<nil>|req-1:allow:map[a:1]" {
		t.Fatalf("answers = %q", got)
	}
}

func TestProcStderrFloodDoesNotStall(t *testing.T) {
	s, _ := startSession(t, "flood", nil)
	if _, _, err := doTurn(t, s, "hi"); err != nil {
		t.Fatal(err)
	}
}

func TestProcFailureResultIsTurnError(t *testing.T) {
	s, _ := startSession(t, "error", nil)
	_, res, err := doTurn(t, s, "hi")
	var te *TurnError
	if !errors.As(err, &te) || !strings.Contains(te.Message, "Invalid API key") || te.Result.Usage.Turns != 1 {
		t.Fatalf("err = %v", err)
	}
	if res.Cancelled || s.Spent() {
		t.Fatal("a failed result must not spend the session")
	}
}

func TestProcSecondTurnWhileRunningIsBusy(t *testing.T) {
	s, _ := startSession(t, "hang", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	var once sync.Once
	done := make(chan Result, 1)
	go func() {
		res, _ := s.Turn(ctx, "long", func(e Event) {
			if _, ok := e.(Delta); ok {
				once.Do(func() { close(started) })
			}
		})
		done <- res
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("turn never started")
	}
	if _, err := s.Turn(context.Background(), "second", nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
	cancel()
	select {
	case res := <-done:
		if !res.Cancelled {
			t.Fatalf("result = %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled turn never returned")
	}
}

func TestProcCloseIsIdempotentAndCleansUp(t *testing.T) {
	s, rec := startSession(t, "basic", nil)
	if _, _, err := doTurn(t, s, "hi"); err != nil {
		t.Fatal(err)
	}
	r := readRecord(t, rec)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	waitDone(t, s)
	waitGone(t, r.PID)
	if _, err := os.Stat(r.Cwd); !os.IsNotExist(err) {
		t.Fatalf("dir survived: %v", err)
	}
	_, _, err := doTurn(t, s, "hi")
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
}

func TestProcCloseDuringTurnKills(t *testing.T) {
	s, rec := startSession(t, "hang", nil)
	started := make(chan struct{})
	var once sync.Once
	errc := make(chan error, 1)
	go func() {
		_, err := s.Turn(context.Background(), "long", func(e Event) {
			if _, ok := e.(Delta); ok {
				once.Do(func() { close(started) })
			}
		})
		errc <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("turn never started")
	}
	s.Close()
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Turn hung after Close")
	}
	waitGone(t, readRecord(t, rec).PID)
}

func TestProcContextCancelKillsSession(t *testing.T) {
	exe, _ := newFake(t, "basic")
	ctx, cancel := context.WithCancel(context.Background())
	s, err := New(ctx, Options{Executable: exe, MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap, Env: hostileEnv(t.TempDir())})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	waitDone(t, s)
	if !s.Spent() {
		t.Fatal("not spent")
	}
}

func TestProcNewFailures(t *testing.T) {
	if _, err := New(context.Background(), Options{Executable: "/nonexistent/claude-for-test", MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap}); err == nil {
		t.Fatal("missing executable started")
	}
	if _, err := New(context.Background(), Options{Executable: "/bin/true", MCPExecutable: testMCPExe}); err == nil {
		t.Fatal("missing socket accepted")
	}
	s, _ := startSession(t, "basic", nil)
	if _, _, err := doTurn(t, s, "   "); err == nil || errors.Is(err, ErrClosed) {
		t.Fatalf("blank message err = %v", err)
	}
}

func TestProcResultThenExitIsNotLost(t *testing.T) {
	// The fake writes 14 tiny deltas (more than the inbound queue holds, far less than a pipe), its terminal result and exits at once. The first delta
	// callback is held until the leader has been reaped, so by then the reader is still blocked
	// on a full queue behind a result nobody has read: a reaper that signals "stopped" at exit
	// instead of letting the reader drain loses the result.
	s, rec := startSession(t, "resultexit", nil)
	pid := readRecord(t, rec).PID
	reaped := make(chan struct{})
	go func() {
		defer close(reaped)
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var evs []Event
	held := false
	res, err := s.Turn(ctx, "hi", func(e Event) {
		if _, ok := e.(Delta); ok && !held {
			held = true
			<-reaped
			if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				t.Error("the leader was never reaped while the callback was held")
			}
		}
		evs = append(evs, e)
	})
	if err != nil {
		t.Fatalf("the result written before exit was lost: %v", err)
	}
	if got := deltaText(evs); got != strings.Repeat("d", 14) || res.Usage.Turns != 1 {
		t.Fatalf("text %d bytes, result %+v", len(deltaText(evs)), res)
	}
	waitDone(t, s)
	if !s.Spent() {
		t.Fatal("not spent after the process exited")
	}
	if _, _, err := doTurn(t, s, "again"); !errors.Is(err, ErrClosed) {
		t.Fatalf("later turn err = %v", err)
	}
}

func TestProcResultOnlyTextFallback(t *testing.T) {
	s, _ := startSession(t, "resultonly", nil)
	evs, _, err := doTurn(t, s, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if got := deltaText(evs); got != "only the result text" {
		t.Fatalf("deltas = %q (%s)", got, kinds(evs))
	}
	if at := evs[len(evs)-1].(AssistantText); at.Text != "only the result text" {
		t.Fatalf("final = %+v", at)
	}
}

func TestProcRepeatedAssistantEventIsIgnored(t *testing.T) {
	s, _ := startSession(t, "dupe", nil)
	evs, _, err := doTurn(t, s, "hi")
	if err != nil {
		t.Fatal(err)
	}
	if got := deltaText(evs); got != "once" {
		t.Fatalf("deltas = %q", got)
	}
}

func TestProcCancelRacingTerminalResult(t *testing.T) {
	// The whole answer is already queued when the first delta cancels the turn: nothing more may
	// be delivered, the cancel wins, and the warm process serves the next turn cleanly.
	s, _ := startSession(t, "basic", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen, afterCancel int
	var cancelledAt bool
	res, err := s.Turn(ctx, "go", func(e Event) {
		if cancelledAt {
			afterCancel++
		}
		if _, ok := e.(Delta); ok && !cancelledAt {
			seen++
			cancelledAt = true
			cancel()
		}
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if seen != 1 || afterCancel != 0 {
		t.Fatalf("deltas before cancel %d, events after cancel %d", seen, afterCancel)
	}
	if s.Spent() {
		t.Fatal("the warm process was spent by a cancel that raced a result")
	}
	evs, res2, err := doTurn(t, s, "next")
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(evs); got != "agent.Delta,agent.Delta,agent.Delta,agent.AssistantText" {
		t.Fatalf("next turn events = %s (stale messages leaked?)", got)
	}
	if res2.Cancelled || res2.SessionID != res.SessionID {
		t.Fatalf("res2 = %+v", res2)
	}
}

func TestProcNonReadingChildIsCancelledAndReaped(t *testing.T) {
	t.Run("blocked send", func(t *testing.T) {
		// 2 MiB cannot fit in the pipe and nobody reads it: the write blocks.
		s, rec := startSession(t, "sleeper", nil)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		res, err := s.Turn(ctx, strings.Repeat("x", 2<<20), nil)
		if err != nil || !res.Cancelled {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("took %v", d)
		}
		select {
		case <-s.Done():
		default:
			t.Fatal("Turn returned before the process was reaped")
		}
		waitGone(t, readRecord(t, rec).PID)
	})
	t.Run("unanswered interrupt", func(t *testing.T) {
		// The message fits the pipe, but the child never answers the interrupt: the whole
		// InterruptTimeout (300 ms here) counts from the cancel.
		s, rec := startSession(t, "sleeper", nil)
		ctx, cancel := context.WithCancel(context.Background())
		var cancelAt atomic.Int64
		go func() {
			time.Sleep(200 * time.Millisecond)
			cancelAt.Store(time.Now().UnixNano())
			cancel()
		}()
		res, err := s.Turn(ctx, "hello", nil)
		if err != nil || !res.Cancelled {
			t.Fatalf("res = %+v, err = %v", res, err)
		}
		if d := time.Since(time.Unix(0, cancelAt.Load())); d > 3*time.Second {
			t.Fatalf("took %v after the cancel", d)
		}
		if !s.Spent() {
			t.Fatal("not spent")
		}
		waitGone(t, readRecord(t, rec).PID)
	})
	t.Run("close", func(t *testing.T) {
		s, rec := startSession(t, "sleeper", nil)
		start := time.Now()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Fatalf("Close took %v", d)
		}
		waitGone(t, readRecord(t, rec).PID)
	})
}

func TestProcMalformedResultFailsSession(t *testing.T) {
	s, _ := startSession(t, "badresult", nil)
	_, _, err := doTurn(t, s, "hi")
	if !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), "invalid cost") {
		t.Fatalf("err = %v", err)
	}
	waitDone(t, s)
}

func TestProcCloseSurfacesExitFailure(t *testing.T) {
	s, _ := startSession(t, "exitcode", nil)
	if _, _, err := doTurn(t, s, "hi"); err != nil {
		t.Fatal(err)
	}
	err := s.Close()
	if err == nil || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("Close err = %v", err)
	}
}

func TestProcCloseAfterKillDoesNotReportExitStatus(t *testing.T) {
	// A process fazai had to kill exits with a signal: that is not a failure to report.
	s, _ := startSession(t, "sleeper", nil)
	if err := s.Close(); err != nil {
		t.Fatalf("Close err = %v", err)
	}
}

func TestProcCancelOnDeltaSuppressesRemainingEventsOfSameHandler(t *testing.T) {
	// A result-only answer is delivered as Delta then AssistantText by one handler. Cancelling
	// inside the Delta callback must stop the AssistantText too, and the interrupt that follows
	// an already finished turn must still be acknowledged so the process stays warm.
	s, _ := startSession(t, "resultonly", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var after int
	cancelledAt := false
	res, err := s.Turn(ctx, "go", func(e Event) {
		if cancelledAt {
			after++
		}
		if _, ok := e.(Delta); ok && !cancelledAt {
			cancelledAt = true
			cancel()
		}
	})
	if err != nil || !res.Cancelled {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if !cancelledAt {
		t.Fatal("the turn never delivered a delta")
	}
	if after != 0 {
		t.Fatalf("%d callbacks after the cancel", after)
	}
	if s.Spent() {
		t.Fatal("a cancel after a finished turn spent the session")
	}
	evs, res2, err := doTurn(t, s, "again")
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(evs); got != "agent.Delta,agent.AssistantText" {
		t.Fatalf("next turn events = %s", got)
	}
	if res2.Cancelled {
		t.Fatalf("res2 = %+v", res2)
	}
}

func TestProcBlockedInterruptWriteIsBoundedByInterruptTimeout(t *testing.T) {
	// The reader is answering a 256 KiB can_use_tool into a stdin nobody reads, so its write
	// holds the write lock; the interrupt cannot even be written. Cancelling must still kill
	// and reap within InterruptTimeout (300 ms), far below the 10 s write timeout.
	s, rec := startSession(t, "blockwrite", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	var once sync.Once
	type outcome struct {
		res Result
		err error
		at  time.Time
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := s.Turn(ctx, "go", func(e Event) {
			if _, ok := e.(Delta); ok {
				once.Do(func() { close(started) })
			}
		})
		done <- outcome{res, err, time.Now()}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("turn never started")
	}
	// Wait (bounded) until the reply write is stuck holding the lock.
	locked := false
	for i := 0; i < 500 && !locked; i++ {
		if s.wmu.TryLock() {
			s.wmu.Unlock()
			time.Sleep(10 * time.Millisecond)
			continue
		}
		locked = true
	}
	if !locked {
		t.Fatal("the reply write never blocked: the fixture does not reach the path")
	}
	cancelAt := time.Now()
	cancel()
	select {
	case o := <-done:
		if o.err != nil || !o.res.Cancelled {
			t.Fatalf("res = %+v, err = %v", o.res, o.err)
		}
		if d := o.at.Sub(cancelAt); d > 3*time.Second {
			t.Fatalf("took %v after the cancel (interrupt timeout is 300ms)", d)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the cancel was not bounded by the interrupt timeout")
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("Turn returned before the process was reaped")
	}
	if !s.Spent() {
		t.Fatal("not spent")
	}
	waitGone(t, readRecord(t, rec).PID)
}
