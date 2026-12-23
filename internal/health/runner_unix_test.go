//go:build !windows

package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// POSIX-only tests: the shared runner against shell stand-ins. The Windows counterparts live in *_windows_test.go.

func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// The real runner (tools.RunProcess) against stand-in scripts. Process-group supervision itself is
// covered by the tools tests; these check what health relies on: bounded stdout, dropped stderr,
// exactly the given directory and environment, exit status mapping and a bounded stop on cancel.
func TestRunProgramBoundsStdoutAndDropsStderr(t *testing.T) {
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
	script := writeScript(t, `echo '{"loggedIn": true}'`)
	out, err := runProgram(context.Background(), script, nil, []string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if err != nil || strings.TrimSpace(string(out)) != `{"loggedIn": true}` {
		t.Fatalf("out=%q err=%v", out, err)
	}
}

func TestRunProgramReportsExitStatusWithStdout(t *testing.T) {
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

func writeNamedScript(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// runCapture is the shared runner for Codex/OpenCode: both streams are captured, both are
// bounded, stderr is not discarded, exit status is reported with output, and output past the cap
// is never trusted.
func TestRunCaptureStreamsAndExitStatus(t *testing.T) {
	script := writeNamedScript(t, "agent", `echo "out=$FAZAI_TEST_ONLY"; echo "err-secret" >&2; exit 3`)
	dir := t.TempDir()
	out, errOut, err := runCapture(context.Background(), script, nil,
		[]string{"FAZAI_TEST_ONLY=1", "PATH=/usr/bin:/bin"}, dir)
	var ee *ExitStatusError
	if !errors.As(err, &ee) || ee.Code != 3 {
		t.Fatalf("err %v", err)
	}
	if strings.TrimSpace(string(out)) != "out=1" || strings.TrimSpace(string(errOut)) != "err-secret" {
		t.Fatalf("out=%q errOut=%q", out, errOut)
	}
}

func TestRunCaptureBoundsStderr(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(fixture, []byte(strings.Repeat("y", 3*maxCapture)), 0o600); err != nil {
		t.Fatal(err)
	}
	script := writeNamedScript(t, "agent", `echo ok; cat `+fixture+` >&2`)
	out, errOut, err := runCapture(context.Background(), script, nil,
		[]string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if !errors.Is(err, ErrOutputIncomplete) {
		t.Fatalf("err %v, want ErrOutputIncomplete", err)
	}
	if len(errOut) != maxCapture || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("out=%q errOut len=%d", out, len(errOut))
	}
}

func TestRunCaptureStopsAtDeadline(t *testing.T) {
	script := writeNamedScript(t, "agent", `exec sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := runCapture(ctx, script, nil, []string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}

// privateTestDir is a folder a test may inject as a private tree: any temporary folder on Linux.
func privateTestDir(t *testing.T) string { return t.TempDir() }

// testMkdirTemp is the MkdirTemp seam for fakes that have no *testing.T: os.MkdirTemp on Linux.
var testMkdirTemp = os.MkdirTemp

// On Linux envValue keeps its first-match, exact-key behavior.
func TestEnvValueFirstMatchExactKey(t *testing.T) {
	env := []string{"home=/lower", "HOME=/first", "HOME=/last"}
	if got := envValue(env, "HOME"); got != "/first" {
		t.Fatalf("envValue %q, want the first exact match", got)
	}
	if got := envValue(env, "Home"); got != "" {
		t.Fatalf("envValue matched a different case: %q", got)
	}
}
