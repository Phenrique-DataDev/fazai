package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/mcp"
)

// fakeRunner records every command and answers from res/err or fn. Nothing is ever executed.
type fakeRunner struct {
	mu    sync.Mutex
	calls []Cmd
	res   CmdResult
	err   error
	fn    func(ctx context.Context, c Cmd) (CmdResult, error)
}

func (f *fakeRunner) Run(ctx context.Context, c Cmd) (CmdResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	fn, res, err := f.fn, f.res, f.err
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, c)
	}
	return res, err
}

func (f *fakeRunner) Calls() []Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Cmd(nil), f.calls...)
}

// convDeps is a registry whose processes go to a fakeRunner and whose overlay records annotations.
type convDeps struct {
	*deps
	cmds    *fakeRunner
	ann     *annOverlay
	overlay bool
	environ []string
}

func newConvDeps(t *testing.T) *convDeps {
	t.Helper()
	base := newDeps(t)
	c := &convDeps{deps: base, cmds: &fakeRunner{}, ann: &annOverlay{}, overlay: true}
	reg, err := New(Dependencies{
		Screen:      ordScreen{base.scr, base.r},
		Input:       ordInput{base.in, base.r},
		Windows:     base.win,
		Overlay:     c.ann,
		ShowOverlay: func() bool { return c.overlay },
		Exec:        Exec{Runner: c.cmds, Environ: func() []string { return c.environ }, Dir: "/work"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	c.deps.reg = reg
	return c
}

// prepareErr prepares a call that must be refused and checks nothing was executed.
func (c *convDeps) prepareErr(t *testing.T, name, args string) error {
	t.Helper()
	_, err := c.reg.Prepare(context.Background(), name, json.RawMessage(args))
	if err == nil {
		t.Fatalf("Prepare %s %s: want an error", name, args)
	}
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("Prepare %s %s: %d commands ran", name, args, n)
	}
	return err
}

func resText(t *testing.T, res mcp.CallResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("empty result")
	}
	return res.Content[0].Text
}

func wantArgv(t *testing.T, c Cmd, want ...string) {
	t.Helper()
	if strings.Join(c.Argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %q, want %q", c.Argv, want)
	}
}

func jsonArgs(t *testing.T, m map[string]any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunCommandPrepareDoesNotExecute(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	p := c.prepare(t, "run_command", `{"command":"echo hi"}`)
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("Prepare ran %d commands", n)
	}
	if !p.Mutates || !p.RequiresTakeover || !p.MandatoryApproval || p.Consequential {
		t.Fatalf("flags %+v", p)
	}
	if p.Step.Tool != "run_command" || p.Step.Title != "Running a command" {
		t.Fatalf("step %+v", p.Step)
	}
}

func TestRunCommandAlwaysNeedsApproval(t *testing.T) {
	posixOnly(t)
	// The registry knows nothing of Settings.Approvals: MandatoryApproval must hold for every
	// argument shape, so ApproveNothing cannot skip the question.
	for _, a := range []string{
		`{"command":"ls"}`,
		`{"command":"ls","consequential":false}`,
		`{"command":"rm -rf x","consequential":true,"detail":"deletes x"}`,
		`{"command":"ls","timeout_seconds":5,"label":"list"}`,
	} {
		c := newConvDeps(t)
		p := c.prepare(t, "run_command", a)
		if !p.MandatoryApproval {
			t.Fatalf("%s: MandatoryApproval false", a)
		}
		if n := len(c.cmds.Calls()); n != 0 {
			t.Fatalf("%s: Prepare ran a command", a)
		}
	}
}

func TestRunCommandDetailShowsExactCommandAndDir(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	cmd := `rm -rf "$HOME/x" # ünï`
	p := c.prepare(t, "run_command", jsonArgs(t, map[string]any{"command": cmd, "timeout_seconds": 7}))
	want := cmd + "\n(in /work, stops after 7s)"
	if p.Step.Detail != want {
		t.Fatalf("detail %q, want %q", p.Step.Detail, want)
	}
	p = c.prepare(t, "run_command", jsonArgs(t, map[string]any{"command": "ls", "consequential": true, "detail": "lists"}))
	if p.Step.Detail != "ls\n(in /work, stops after 30s) — lists" {
		t.Fatalf("detail %q", p.Step.Detail)
	}
}

func TestRunCommandExactArgvAndEnv(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.environ = []string{"PATH=/bin", "HOME=/home/u", "ANTHROPIC_API_KEY=sk"}
	c.cmds.res = CmdResult{Stdout: []byte("hi\n")}
	cmd := "echo $HOME; echo 'a b' | tr a b"
	res := c.run(t, "run_command", jsonArgs(t, map[string]any{"command": cmd}))
	calls := c.cmds.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	wantArgv(t, calls[0], "/bin/sh", "-c", cmd)
	if calls[0].Dir != "/work" || calls[0].MaxOutput != 32<<10 || !calls[0].ReapGroup || calls[0].Detached || calls[0].Stdin != nil {
		t.Fatalf("cmd %+v", calls[0])
	}
	if strings.Join(calls[0].Env, ",") != "PATH=/bin,HOME=/home/u" {
		t.Fatalf("env %q", calls[0].Env)
	}
	if res.IsError || !strings.HasPrefix(resText(t, res), "Exit code 0.\n--- stdout ---\nhi\n") {
		t.Fatalf("result %+v", res)
	}
}

func TestRunCommandEnvSanitized(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.environ = []string{
		"PATH=/bin", "HOME=/home/u", "LC_ALL=C", "LANG=C",
		"ANTHROPIC_API_KEY=sk", "FAZAI_SESSION_CAPABILITY=cap", "FAZAI_SOCKET=/s", "CLAUDECODE=1",
		"GITHUB_TOKEN=t", "AWS_SECRET_ACCESS_KEY=s", "SSH_AUTH_SOCK=/ssh", "MY_PASSWORD=p",
		"XDG_RUNTIME_DIR=/run/user/1", "XDG_WHATEVER=x", "XDG_SESSION_TOKEN=tok",
		"WAYLAND_DISPLAY=wayland-1", "DBUS_SESSION_BUS_ADDRESS=unix:path=/b", "MALFORMED",
	}
	c.run(t, "run_command", `{"command":"env"}`)
	got := strings.Join(c.cmds.Calls()[0].Env, ",")
	want := "PATH=/bin,HOME=/home/u,LC_ALL=C,LANG=C,XDG_RUNTIME_DIR=/run/user/1,WAYLAND_DISPLAY=wayland-1,DBUS_SESSION_BUS_ADDRESS=unix:path=/b"
	if got != want {
		t.Fatalf("env\n got %s\nwant %s", got, want)
	}
}

func TestSanitizeEnvAddsPath(t *testing.T) {
	got := sanitizeEnv([]string{"HOME=/h"})
	if strings.Join(got, ",") != "HOME=/h,PATH="+defaultPath {
		t.Fatalf("env %q", got)
	}
	if got := sanitizeEnv(nil); len(got) != 1 || got[0] != "PATH="+defaultPath {
		t.Fatalf("env %q", got)
	}
}

func TestRunCommandNonZeroExit(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.res = CmdResult{Stdout: []byte("out"), Stderr: []byte("bad\n"), ExitCode: 3}
	res := c.run(t, "run_command", `{"command":"false"}`)
	txt := resText(t, res)
	if !res.IsError || !strings.HasPrefix(txt, "Exit code 3.\n") ||
		!strings.Contains(txt, "--- stdout ---\nout\n") || !strings.Contains(txt, "--- stderr ---\nbad\n") {
		t.Fatalf("result %q (error=%v)", txt, res.IsError)
	}
}

func TestRunCommandSignalAndNoOutput(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.res = CmdResult{ExitCode: -1}
	res := c.run(t, "run_command", `{"command":"x"}`)
	if !res.IsError || resText(t, res) != "Terminated by a signal.\n(no output)\n" {
		t.Fatalf("result %q", resText(t, res))
	}
	c.cmds.res = CmdResult{}
	res = c.run(t, "run_command", `{"command":"true"}`)
	if res.IsError || resText(t, res) != "Exit code 0.\n(no output)\n" {
		t.Fatalf("result %q", resText(t, res))
	}
}

func TestRunCommandTruncationAndIncomplete(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.res = CmdResult{
		Stdout: []byte("abc"), StdoutDropped: 500,
		Stderr: []byte("e\xffe"), StderrDropped: 7,
		OutputIncomplete: true,
	}
	txt := resText(t, c.run(t, "run_command", `{"command":"x"}`))
	for _, want := range []string{
		"--- stdout ---\nabc\n[500 more bytes truncated]\n",
		"--- stderr ---\ne\uFFFDe\n[7 more bytes truncated]\n",
		"output may be incomplete",
	} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing %q in %q", want, txt)
		}
	}
}

func TestRunCommandIncompleteOutputIsAnError(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.res = CmdResult{Stdout: []byte("part"), OutputIncomplete: true}
	res := c.run(t, "run_command", `{"command":"x"}`)
	txt := resText(t, res)
	if !res.IsError || !strings.HasPrefix(txt, "Exit code 0.\n") || !strings.Contains(txt, "output may be incomplete") {
		t.Fatalf("result %q (error=%v)", txt, res.IsError)
	}
}

func TestRunCommandDeadlineCountsEvenIfRunnerReturnsNil(t *testing.T) {
	posixOnly(t)
	// A runner that ignores the deadline and returns a normal result afterwards is still a timeout.
	c := newConvDeps(t)
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		<-ctx.Done()
		return CmdResult{Stdout: []byte("late")}, nil
	}
	res := c.run(t, "run_command", `{"command":"sleep 100","timeout_seconds":1}`)
	if !res.IsError || !strings.HasPrefix(resText(t, res), "Timed out after 1s and was killed.\n") {
		t.Fatalf("result %q", resText(t, res))
	}
}

func TestRunCommandFailedGroupKillIsNeverReportedAsStopped(t *testing.T) {
	posixOnly(t)
	kill := &GroupKillError{Err: errors.New("signal process group 42: operation not permitted")}

	// Timeout joined with a failed kill: an error, not "Timed out ... and was killed".
	c := newConvDeps(t)
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		return CmdResult{ExitCode: -1}, errors.Join(context.DeadlineExceeded, kill)
	}
	p := c.prepare(t, "run_command", `{"command":"sleep 100","timeout_seconds":1}`)
	res, err := p.Run(context.Background())
	var ke *GroupKillError
	if err == nil || !errors.As(err, &ke) || !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "tools: run_command:") || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("err %v result %+v", err, res)
	}
	if len(res.Content) != 0 {
		t.Fatalf("a result claims success: %+v", res)
	}

	// Cancel joined with a failed kill: the kill failure is not swallowed by the bare ctx error.
	started := make(chan struct{})
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		close(started)
		<-ctx.Done()
		return CmdResult{ExitCode: -1}, errors.Join(ctx.Err(), kill)
	}
	p = c.prepare(t, "run_command", `{"command":"sleep 100"}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx)
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.As(err, &ke) || !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v, want the kill failure joined with Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}

	// The same rule holds for helpers.
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		return CmdResult{}, errors.Join(context.DeadlineExceeded, kill)
	}
	hp := c.prepare(t, "open_url", `{"url":"https://example.com"}`)
	if _, err := hp.Run(context.Background()); err == nil || !errors.As(err, &ke) {
		t.Fatalf("helper err %v", err)
	}
}

func TestRunCommandTimeout(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Error("the runner got no deadline")
		} else if rem := time.Until(dl); rem <= 0 || rem > time.Second {
			t.Errorf("deadline in %s, want within 1s", rem)
		}
		return CmdResult{Stdout: []byte("partial"), ExitCode: -1}, context.DeadlineExceeded
	}
	res := c.run(t, "run_command", `{"command":"sleep 100","timeout_seconds":1}`)
	txt := resText(t, res)
	if !res.IsError || !strings.HasPrefix(txt, "Timed out after 1s and was killed.\n") || !strings.Contains(txt, "partial") {
		t.Fatalf("result %q", txt)
	}
}

func TestRunCommandDefaultTimeout(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		dl, _ := ctx.Deadline()
		if rem := time.Until(dl); rem < 29*time.Second || rem > 30*time.Second {
			t.Errorf("default deadline in %s, want ~30s", rem)
		}
		return CmdResult{}, nil
	}
	c.run(t, "run_command", `{"command":"true"}`)
}

func TestRunCommandCancel(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	started := make(chan struct{})
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		close(started)
		<-ctx.Done()
		return CmdResult{ExitCode: -1}, ctx.Err()
	}
	p := c.prepare(t, "run_command", `{"command":"sleep 100"}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx)
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestRunCommandPreCanceled(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	p := c.prepare(t, "run_command", `{"command":"echo hi"}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("%d commands ran", n)
	}
}

func TestRunCommandResetBeforeRun(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	p := c.prepare(t, "run_command", `{"command":"echo hi"}`)
	c.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("err %v, want a reset error", err)
	}
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("%d commands ran after a reset", n)
	}
}

func TestRunCommandRunnerError(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.cmds.err = errors.New("start /bin/sh: boom")
	p := c.prepare(t, "run_command", `{"command":"x"}`)
	_, err := p.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "tools: run_command: start /bin/sh: boom") {
		t.Fatalf("err %v", err)
	}
}

func TestRunCommandInvalid(t *testing.T) {
	c := newConvDeps(t)
	long := strings.Repeat("a", maxCommandLen+1)
	for _, a := range []string{
		`{"command":""}`,
		`{"command":"  \n\t"}`,
		`{"command":"a\u0000b"}`,
		jsonArgs(t, map[string]any{"command": long}),
		`{"command":"ls","timeout_seconds":0}`,
		`{"command":"ls","timeout_seconds":301}`,
		`{"command":"ls","timeout_seconds":-1}`,
		`{"command":"ls","timeout_seconds":1.5}`,
		`{"command":5}`,
		`{"command":"ls","bogus":1}`,
		`{"command":"ls","consequential":true}`,
		`{}`,
		`not json`,
	} {
		c.prepareErr(t, "run_command", a)
	}
}

func TestRunCommandMaxLengthAccepted(t *testing.T) {
	posixOnly(t)
	c := newConvDeps(t)
	c.prepare(t, "run_command", jsonArgs(t, map[string]any{"command": strings.Repeat("a", maxCommandLen)}))
	c.prepare(t, "run_command", `{"command":"ls","timeout_seconds":300}`)
	c.prepare(t, "run_command", `{"command":"ls","timeout_seconds":1}`)
}

func TestCommandDirResolution(t *testing.T) {
	posixOnly(t)
	newReg := func(e Exec) *Registry {
		r, err := New(Dependencies{Exec: e})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	prep := func(r *Registry) (Prepared, error) {
		return r.Prepare(context.Background(), "run_command", json.RawMessage(`{"command":"ls"}`))
	}

	// Home resolved: shown in the approval detail and used as the directory.
	fr := &fakeRunner{}
	r := newReg(Exec{Runner: fr, HomeDir: func() (string, error) { return "/home/u", nil }})
	p, err := prep(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Step.Detail, "(in /home/u, ") {
		t.Fatalf("detail %q", p.Step.Detail)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fr.Calls()[0].Dir; got != "/home/u" {
		t.Fatalf("dir %q", got)
	}

	// Home unresolved: a clear error, never a silent "/".
	fr = &fakeRunner{}
	r = newReg(Exec{Runner: fr, HomeDir: func() (string, error) { return "", errors.New("$HOME is not defined") }})
	if _, err := prep(r); err == nil || !strings.Contains(err.Error(), "home directory") {
		t.Fatalf("err %v", err)
	}
	// An injected directory must be absolute.
	r = newReg(Exec{Runner: fr, Dir: "relative/dir"})
	if _, err := prep(r); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("err %v", err)
	}
	// Helpers share the rule: no process starts without a resolved directory.
	r = newReg(Exec{Runner: fr, HomeDir: func() (string, error) { return "", errors.New("no home") }})
	p, err = r.Prepare(context.Background(), "open_url", json.RawMessage(`{"url":"https://example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want an error without a home directory")
	}
	if n := len(fr.Calls()); n != 0 {
		t.Fatalf("%d commands ran without a directory", n)
	}
}

func TestLimitBuffer(t *testing.T) {
	l := &limitBuffer{max: 5}
	for _, chunk := range []string{"ab", "cdefg", "hi"} {
		if n, err := l.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", chunk, n, err)
		}
	}
	if l.buf.String() != "abcde" || l.dropped != 4 {
		t.Fatalf("buf %q dropped %d", l.buf.String(), l.dropped)
	}
	z := &limitBuffer{}
	if n, _ := z.Write([]byte("xyz")); n != 3 || z.buf.Len() != 0 || z.dropped != 3 {
		t.Fatalf("zero-limit buffer: len %d dropped %d", z.buf.Len(), z.dropped)
	}
}
