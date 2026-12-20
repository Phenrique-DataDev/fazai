package health

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// Fabricated; mirrors the shape of `claude auth status`, including fields that name the account.
const loggedInJSON = `{
  "loggedIn": true,
  "authMethod": "claude.ai",
  "apiProvider": "firstParty",
  "email": "someone@example.invalid",
  "orgId": "00000000-0000-0000-0000-000000000000",
  "orgName": "Example Org",
  "configDirectory": "/home/someone/.claude",
  "subscriptionType": "max"
}`

var accountStrings = []string{"someone@example.invalid", "Example Org", "00000000-0000-0000-0000-000000000000", "/home/someone", "provider-xyz", "plan-xyz"}

func noLeak(t *testing.T, r Result) {
	t.Helper()
	all := r.Summary + "|" + r.Fix + "|" + r.Detail
	for _, s := range accountStrings {
		if strings.Contains(all, s) {
			t.Fatalf("result leaks %q: %+v", s, r)
		}
	}
}

type fakeClaude struct {
	stdout  string
	err     error
	gotExe  string
	gotArgs []string
	gotEnv  []string
	gotDir  string
	dirSeen bool
	empty   bool
	block   bool
}

func (f *fakeClaude) opts() ClaudeOptions {
	return ClaudeOptions{
		LookPath: func(name string) (string, error) { return "/fake/bin/" + name, nil },
		Exec: func(ctx context.Context, exe string, args, env []string, dir string) ([]byte, error) {
			f.gotExe, f.gotArgs, f.gotEnv, f.gotDir = exe, args, env, dir
			if ents, err := os.ReadDir(dir); err == nil {
				f.dirSeen, f.empty = true, len(ents) == 0
			}
			if f.block {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []byte(f.stdout), f.err
		},
	}
}

func TestClaudeLoggedInUsesAuthStatusOnly(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-should-never-reach-claude")
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	f := &fakeClaude{stdout: loggedInJSON}
	r := checkClaude(context.Background(), f.opts())
	if r.Status != OK || !r.Required || r.Check != Claude {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Summary, "subscription") || !strings.Contains(r.Summary, "max") {
		t.Fatalf("summary %q", r.Summary)
	}
	noLeak(t, r)
	if f.gotExe != "/fake/bin/claude" || !slices.Equal(f.gotArgs, []string{"auth", "status"}) {
		t.Fatalf("ran %s %v; only `auth status` (no model call) is allowed", f.gotExe, f.gotArgs)
	}
	for _, kv := range f.gotEnv {
		if strings.HasPrefix(kv, "ANTHROPIC_") || strings.HasPrefix(kv, "CLAUDE_CODE_USE_") {
			t.Fatalf("env leaks %q", kv)
		}
	}
	if !f.dirSeen || !f.empty {
		t.Fatalf("working dir must exist and be empty (seen=%v empty=%v)", f.dirSeen, f.empty)
	}
	if _, err := os.Stat(f.gotDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("working dir %s was not removed: %v", f.gotDir, err)
	}
}

func TestClaudeNotInstalled(t *testing.T) {
	o := ClaudeOptions{LookPath: func(string) (string, error) { return "", &exec.Error{Name: "claude", Err: exec.ErrNotFound} }}
	r := checkClaude(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't installed") || !strings.Contains(r.Fix, "claude auth login") {
		t.Fatalf("%+v", r)
	}
}

func TestClaudeNotExecutable(t *testing.T) {
	o := ClaudeOptions{LookPath: func(string) (string, error) {
		return "", &fs.PathError{Op: "stat", Path: "/x/claude", Err: fs.ErrPermission}
	}}
	r := checkClaude(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "can't be run") {
		t.Fatalf("%+v", r)
	}
}

func TestClaudeLoggedOutExitsNonZeroWithAnswer(t *testing.T) {
	f := &fakeClaude{stdout: `{"loggedIn": false}`, err: &ExitStatusError{Code: 1}}
	r := checkClaude(context.Background(), f.opts())
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't logged in") || !strings.Contains(r.Fix, "claude auth login") {
		t.Fatalf("%+v", r)
	}
}

func TestClaudeOtherProviderAndAPIKeyAreNotASubscription(t *testing.T) {
	for _, js := range []string{
		`{"loggedIn": true, "authMethod": "claude.ai", "apiProvider": "provider-xyz"}`,
		`{"loggedIn": true, "authMethod": "api_key", "apiProvider": "firstParty", "email": "someone@example.invalid"}`,
	} {
		f := &fakeClaude{stdout: js}
		r := checkClaude(context.Background(), f.opts())
		if r.Status != Failed || !strings.Contains(r.Summary, "not a Claude subscription") && !strings.Contains(r.Summary, "API key") {
			t.Fatalf("%s: %+v", js, r)
		}
		noLeak(t, r)
	}
}

func TestClaudeUnreadableAnswerNeverQuotesOutput(t *testing.T) {
	f := &fakeClaude{stdout: "Error for someone@example.invalid (Example Org): something broke", err: errors.New("exit status 2")}
	r := checkClaude(context.Background(), f.opts())
	if r.Status != Failed || !strings.Contains(r.Summary, "unexpected answer") {
		t.Fatalf("%+v", r)
	}
	noLeak(t, r)
	// Valid JSON without the field is just as unusable.
	f = &fakeClaude{stdout: `{"email": "someone@example.invalid"}`}
	r = checkClaude(context.Background(), f.opts())
	if r.Status != Failed {
		t.Fatalf("%+v", r)
	}
	noLeak(t, r)
}

func TestClaudeTimeoutIsReported(t *testing.T) {
	f := &fakeClaude{block: true}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	r := checkClaude(ctx, f.opts())
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't answer in time") {
		t.Fatalf("%+v", r)
	}
}

func TestClaudeUnknownPlanIsNotEchoed(t *testing.T) {
	f := &fakeClaude{stdout: `{"loggedIn": true, "authMethod": "claude.ai", "apiProvider": "firstParty", "subscriptionType": "someone@example.invalid"}`}
	r := checkClaude(context.Background(), f.opts())
	if r.Status != OK {
		t.Fatalf("%+v", r)
	}
	noLeak(t, r)
}

func TestClaudeFailsClosedWhenSubscriptionIsNotConfirmed(t *testing.T) {
	cases := []struct {
		name   string
		stdout string
		err    error
	}{
		{"no auth method", `{"loggedIn": true, "apiProvider": "firstParty"}`, nil},
		{"unknown auth method", `{"loggedIn": true, "authMethod": "plan-xyz", "apiProvider": "firstParty"}`, nil},
		{"no provider", `{"loggedIn": true, "authMethod": "claude.ai"}`, nil},
		{"non-zero exit", loggedInJSON, &ExitStatusError{Code: 1}},
		{"failed to run", loggedInJSON, errors.New("fork failed")},
	}
	for _, c := range cases {
		f := &fakeClaude{stdout: c.stdout, err: c.err}
		r := checkClaude(context.Background(), f.opts())
		if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || strings.Contains(r.Summary, "Logged in with") {
			t.Errorf("%s: %+v", c.name, r)
		}
		noLeak(t, r)
	}
}

func TestClaudeOnlyKnownPlansAreShown(t *testing.T) {
	f := &fakeClaude{stdout: `{"loggedIn": true, "authMethod": "claude.ai", "apiProvider": "firstParty", "subscriptionType": "Max"}`}
	if r := checkClaude(context.Background(), f.opts()); r.Status != OK || !strings.Contains(r.Summary, "(max)") {
		t.Fatalf("%+v", r)
	}
	f = &fakeClaude{stdout: `{"loggedIn": true, "authMethod": "claude.ai", "apiProvider": "firstParty", "subscriptionType": "plan-xyz"}`}
	r := checkClaude(context.Background(), f.opts())
	if r.Status != OK || strings.Contains(r.Summary, "(") {
		t.Fatalf("%+v", r)
	}
	noLeak(t, r)
}

func TestClaudeSanitizesInjectedEnv(t *testing.T) {
	f := &fakeClaude{stdout: loggedInJSON}
	o := f.opts()
	o.Env = []string{"PATH=/p", "HOME=/h", "ANTHROPIC_API_KEY=sk-ant-injected", "ANTHROPIC_BASE_URL=http://x", "AWS_SECRET_ACCESS_KEY=zzz", "SECRET_TOKEN=abc"}
	if r := checkClaude(context.Background(), o); r.Status != OK {
		t.Fatalf("%+v", r)
	}
	got := strings.Join(f.gotEnv, "\n")
	for _, bad := range []string{"ANTHROPIC_", "AWS_", "SECRET_TOKEN", "sk-ant-injected"} {
		if strings.Contains(got, bad) {
			t.Fatalf("injected env reached Claude: %q in\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "PATH=/p") {
		t.Fatalf("allowed variables must pass:\n%s", got)
	}
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// Truncated or incomplete output is never trusted as an answer.
func TestClaudeIncompleteOutputFailsClosed(t *testing.T) {
	f := &fakeClaude{stdout: loggedInJSON, err: ErrOutputIncomplete}
	r := checkClaude(context.Background(), f.opts())
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || strings.Contains(r.Summary, "Logged in with") {
		t.Fatalf("%+v", r)
	}
	// The generic failed-run branch would also fail closed, with Detail "could not run" and the
	// login fix; only the incomplete-output branch says its answer was cut short.
	if r.Detail != "its answer was incomplete" || !strings.Contains(r.Fix, "see its answer") {
		t.Fatalf("not the incomplete-output diagnostic: detail %q fix %q", r.Detail, r.Fix)
	}
	// The (valid-looking) truncated answer itself is never echoed.
	if all := r.Summary + r.Fix + r.Detail; strings.Contains(all, "loggedIn") || strings.Contains(all, "claude.ai") || strings.Contains(all, "firstParty") {
		t.Fatalf("output echoed: %+v", r)
	}
	noLeak(t, r)
}

func TestClaudeFailedGroupKillIsReported(t *testing.T) {
	f := &fakeClaude{err: errors.Join(context.DeadlineExceeded, &tools.GroupKillError{Err: errors.New("operation not permitted")})}
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	r := checkClaude(ctx, f.opts())
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't stop") {
		t.Fatalf("a command that may still run must not read as a plain timeout: %+v", r)
	}
}

// The real runner (tools.RunProcess) against stand-in scripts. Process-group supervision itself is
// covered by the tools tests; these check what health relies on: bounded stdout, dropped stderr,
// exactly the given directory and environment, exit status mapping and a bounded stop on cancel.
func TestRunProgramBoundsStdoutAndDropsStderr(t *testing.T) {
	posixOnly(t)
	fixture := filepath.Join(t.TempDir(), "big.txt") // finite, larger than the cap
	if err := os.WriteFile(fixture, []byte(strings.Repeat("x", 3*maxCapture)), 0o600); err != nil {
		t.Fatal(err)
	}
	script := writeScript(t, `echo "secret on stderr" >&2; echo "only=$FAZAI_TEST_ONLY home=${HOME:-unset} pwd=$PWD"; cat `+fixture)
	dir := t.TempDir()
	out, err := runProgram(context.Background(), script, nil, []string{"FAZAI_TEST_ONLY=1", "PATH=/usr/bin:/bin"}, dir)
	if !errors.Is(err, ErrOutputIncomplete) {
		t.Fatalf("err %v, want ErrOutputIncomplete for output past the cap", err)
	}
	if len(out) != maxCapture {
		t.Fatalf("kept %d bytes, want the cap %d", len(out), maxCapture)
	}
	if !strings.HasPrefix(string(out), "only=1 home=unset pwd=") || strings.Contains(string(out), "secret on stderr") {
		t.Fatalf("unexpected output start: %q", out[:80])
	}
}

func TestRunProgramReturnsCompleteOutput(t *testing.T) {
	posixOnly(t)
	script := writeScript(t, `echo '{"loggedIn": true}'`)
	out, err := runProgram(context.Background(), script, nil, []string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if err != nil || strings.TrimSpace(string(out)) != `{"loggedIn": true}` {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestRunProgramReportsExitStatusWithStdout(t *testing.T) {
	posixOnly(t)
	script := writeScript(t, `echo '{"loggedIn": false}'; exit 3`)
	out, err := runProgram(context.Background(), script, nil, []string{"PATH=/usr/bin:/bin"}, t.TempDir())
	var ee *ExitStatusError
	if !errors.As(err, &ee) || ee.Code != 3 || !strings.Contains(string(out), "loggedIn") {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

// A program that never answers is stopped when its context ends (exec so the stand-in is the
// sleeping process itself).
func TestRunProgramStopsAtDeadline(t *testing.T) {
	posixOnly(t)
	script := writeScript(t, `exec sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runProgram(ctx, script, nil, []string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v to stop", d)
	}
}
