//go:build windows

package tools

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A timeout ends the whole Job: cmd.exe and the ping it started both die, so RunProcess returns
// at the deadline instead of when ping would have finished 30 s later.
func TestWindowsJobStopsTheTreeAtTheDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := RunProcess(ctx, Cmd{Argv: shellArgv("ping -n 30 127.0.0.1 >nul"), Env: os.Environ(), MaxOutput: 1 << 10, ReapGroup: true})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v (exit %d, stderr %q), want the deadline", err, res.ExitCode, res.Stderr)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v to stop", d)
	}
}

func TestWindowsRunProcessOutputAndExitCode(t *testing.T) {
	res, err := RunProcess(context.Background(), Cmd{Argv: shellArgv(`echo hi& exit /b 3`), MaxOutput: 1 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || strings.TrimSpace(string(res.Stdout)) != "hi" {
		t.Fatalf("exit %d stdout %q", res.ExitCode, res.Stdout)
	}
}

func TestWindowsLookPathUsesPATHEXT(t *testing.T) {
	p, err := lookPath("cmd", []string{`Path=C:\Windows\System32`, "PATHEXT=.COM;.EXE;.BAT"})
	if err != nil || !strings.EqualFold(p, `C:\Windows\System32\cmd.exe`) {
		t.Fatalf("lookPath = %q, %v", p, err)
	}
}
