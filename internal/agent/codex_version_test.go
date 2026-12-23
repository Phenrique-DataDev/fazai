package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

func TestCodexVersionSupported(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{CodexMinimumVersion, true},
		{"0.177.5", true},
		{"0.178.0", true},
		{"1.0.0", CodexNewestVersion() == ""},
		{"0.177.3", false},
		{"0.167.1", false},
		{"0.177.4-beta.1", false},
		{"0.177.4+build", false},
		{"0.177.4.1", false},
		{"0.177", false},
		{"v0.177.4", false},
		{"", false},
		{"bogus", false},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			if got := CodexVersionSupported(tc.version); got != tc.want {
				t.Fatalf("CodexVersionSupported(%q) = %v, want %v", tc.version, got, tc.want)
			}
		})
	}
}

func TestParseCodexVersion(t *testing.T) {
	longVersion := "0." + strings.Repeat("1", 45) + ".0"
	cases := []struct {
		name   string
		stdout []byte
		stderr []byte
		want   string
		ok     bool
	}{
		{"codex output", []byte("codex-cli 0.177.4\n"), nil, "0.177.4", true},
		{"bare output is not branded", []byte("0.177.4\n"), nil, "", false},
		{"unbranded mise shim version", []byte("mise 0.177.4\n"), nil, "", false},
		{"unbranded node shim version", []byte("node v0.177.4\n"), nil, "", false},
		{"v prefix is not exact output", []byte("codex-cli v0.177.4\n"), nil, "", false},
		{"stderr fallback", nil, []byte("codex-cli 0.177.4\n"), "0.177.4", true},
		{"prerelease token", []byte("codex-cli 0.177.4-beta.1\n"), nil, "0.177.4-beta.1", true},
		{"unbranded repeated token ignored", []byte("codex-cli 0.177.4\nversion 0.177.4\n"), nil, "0.177.4", true},
		{"unbranded stderr warning ignored", []byte("codex-cli 0.177.4\n"), []byte("mise 0.167.1\n"), "0.177.4", true},
		{"conflicting branded streams", []byte("codex-cli 0.177.4\n"), []byte("codex-cli 0.167.1\n"), "", false},
		{"conflicting branded stdout lines", []byte("codex-cli 0.177.4\ncodex-cli 0.178.0\n"), nil, "", false},
		{"same branded line repeated", []byte("codex-cli 0.177.4\ncodex-cli 0.177.4\n"), nil, "0.177.4", true},
		{"branded line with extra text", []byte("codex-cli 0.177.4 extra\n"), nil, "", false},
		{"branded line with leading space", []byte(" codex-cli 0.177.4\n"), nil, "", false},
		{"branded line with repeated space", []byte("codex-cli  0.177.4\n"), nil, "", false},
		{"branded line with trailing space", []byte("codex-cli 0.177.4 \n"), nil, "", false},
		{"version substring is not exact line", []byte("using codex-cli 0.177.4\n"), nil, "", false},
		{"no version", []byte("not a version\n"), nil, "", false},
		{"ansi hidden", []byte("\x1b[31mcodex-cli 0.177.4\x1b[0m\n"), nil, "", false},
		{"long token", []byte("codex-cli " + longVersion + "\n"), nil, "", false},
		{"empty", nil, nil, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseCodexVersion(tc.stdout, tc.stderr)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("ParseCodexVersion(%q, %q) = %q, %v; want %q, %v", tc.stdout, tc.stderr, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestCodexInitializeUserAgentVersion(t *testing.T) {
	cases := []struct {
		name      string
		userAgent string
		want      string
		ok        bool
	}{
		{"exact runtime shape", "fazai/0.177.4 (Linux 6.0; x86_64) fake-terminal (fazai; dev)", "0.177.4", true},
		{"older runtime shape", "fazai/0.167.1 (Linux 6.0; x86_64) fake-terminal (fazai; dev)", "0.167.1", true},
		{"wrong originator", "codex/0.167.1 (Linux 6.0; x86_64) fake-terminal", "", false},
		{"missing product token", "fazai (Linux 6.0; x86_64) fake-terminal", "", false},
		{"missing runtime details", "fazai/0.167.1", "", false},
		{"suffix version is not runtime", "fazai/dev (Linux 6.0; x86_64) fake-terminal (fazai; 0.167.1)", "", false},
		{"control characters", "fazai/0.167.1\x1b (Linux 6.0; x86_64) fake-terminal", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := codexInitializeUserAgentVersion(tc.userAgent)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("codexInitializeUserAgentVersion(%q) = %q, %v; want %q, %v", tc.userAgent, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func codexVersionTestSpec(t *testing.T) *codexLaunchSpec {
	t.Helper()
	return &codexLaunchSpec{
		exe: filepath.Join(t.TempDir(), "codex"),
		env: []string{"PATH=/usr/bin:/bin", "HOME=/private/home"},
		cwd: t.TempDir(),
	}
}

// A resolved Windows npm shim runs as node.exe plus its script: the version probe must keep the
// script before --version, exactly as the app-server launch does.
func TestCheckCodexVersionKeepsShimLeadArguments(t *testing.T) {
	spec := codexVersionTestSpec(t)
	spec.lead = []string{filepath.Join(t.TempDir(), "codex.js")}
	var got []string
	run := func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
		got = append([]string(nil), c.Argv...)
		return tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n")}, nil
	}
	if err := checkCodexVersion(context.Background(), spec, run); err != nil {
		t.Fatalf("checkCodexVersion: %v", err)
	}
	want := []string{spec.exe, spec.lead[0], "--version"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
}

func TestCheckCodexVersionDiscardsOutputAfterParsing(t *testing.T) {
	spec := codexVersionTestSpec(t)
	stdout := []byte("codex-cli 0.177.4\n")
	stderr := []byte("stderr-secret-should-be-discarded")
	run := func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
		wantArgv := []string{spec.exe, "--version"}
		if !reflect.DeepEqual(c.Argv, wantArgv) {
			t.Fatalf("argv = %v, want %v", c.Argv, wantArgv)
		}
		if !reflect.DeepEqual(c.Env, spec.env) || c.Dir != spec.cwd || c.Lifetime != tools.ReapGroup || c.MaxOutput <= 0 {
			t.Fatalf("command does not use the exact isolated launch: %+v", c)
		}
		return tools.CmdResult{Stdout: stdout, Stderr: stderr}, nil
	}
	if err := checkCodexVersion(context.Background(), spec, run); err != nil {
		t.Fatalf("checkCodexVersion: %v", err)
	}
	for i, b := range stdout {
		if b != 0 {
			t.Fatalf("stdout byte %d was not discarded", i)
		}
	}
	for i, b := range stderr {
		if b != 0 {
			t.Fatalf("stderr byte %d was not discarded", i)
		}
	}
}

// A cold or loaded machine takes seconds just to start the CLI, so by default the probe may take
// as long as the app-server's startup.
func TestCheckCodexVersionDefaultLimit(t *testing.T) {
	const want = 15 * time.Second
	var left time.Duration
	run := func(ctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		return tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n")}, nil
	}
	if err := checkCodexVersion(context.Background(), codexVersionTestSpec(t), run); err != nil {
		t.Fatal(err)
	}
	if left <= want-5*time.Second || left > want {
		t.Fatalf("the probe had %v left, want about %v", left, want)
	}
}

func TestCheckCodexVersionMalformedOutputIsGenericAndRedacted(t *testing.T) {
	secret := "version-stderr-secret-should-never-leak"
	for _, tc := range []struct {
		name string
		res  tools.CmdResult
	}{
		{"unreadable", tools.CmdResult{Stdout: []byte("not a version\n"), Stderr: []byte(secret)}},
		{"ambiguous", tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n"), Stderr: []byte("codex-cli 0.167.1\n" + secret)}},
		{"unbranded shim", tools.CmdResult{Stdout: []byte("mise 0.177.4\n"), Stderr: []byte(secret)}},
		{"nonzero", tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n"), Stderr: []byte(secret), ExitCode: 7}},
		{"incomplete", tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n"), Stderr: []byte(secret), OutputIncomplete: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(context.Context, tools.Cmd) (tools.CmdResult, error) { return tc.res, nil }
			err := checkCodexVersion(context.Background(), codexVersionTestSpec(t), run)
			want := "agent: Codex version isn't supported. Run fazai doctor to check the installation."
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want exactly %q", err, want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("stderr leaked in error %q", err.Error())
			}
		})
	}
}

func TestCheckCodexVersionPreservesContextAndGroupKillIdentity(t *testing.T) {
	killErr := &tools.GroupKillError{Err: errors.New("operation not permitted")}
	runnerSecret := errors.New("runner detail with version-secret-should-never-leak")
	run := func(context.Context, tools.Cmd) (tools.CmdResult, error) {
		return tools.CmdResult{Stderr: []byte("version-secret-should-never-leak")}, errors.Join(context.Canceled, killErr, runnerSecret)
	}
	err := checkCodexVersion(context.Background(), codexVersionTestSpec(t), run)
	if err == nil {
		t.Fatal("runner failure accepted")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error does not preserve context.Canceled: %v", err)
	}
	var gotKill *tools.GroupKillError
	if !errors.As(err, &gotKill) {
		t.Fatalf("error does not preserve GroupKillError identity: %v", err)
	}
	if gotKill != killErr {
		t.Fatalf("GroupKillError = %#v, want the original typed error", gotKill)
	}
	if !strings.Contains(err.Error(), "Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want fazai doctor hint", err.Error())
	}
	if strings.Contains(err.Error(), "version-secret") || strings.Contains(err.Error(), runnerSecret.Error()) {
		t.Fatalf("runner or stderr detail leaked in error %q", err.Error())
	}
}

// codexTestDeadline must still be ahead when the check starts, also on a busy CI machine: one that
// has passed ends it before the probe runs, with another error.
const codexTestDeadline = 250 * time.Millisecond

func TestCheckCodexVersionRejectsLateSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), codexTestDeadline)
	defer cancel()
	run := func(ctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
		<-ctx.Done()
		return tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n")}, nil
	}
	err := checkCodexVersion(ctx, codexVersionTestSpec(t), run)
	if err == nil {
		t.Fatal("success returned after the probe deadline was accepted")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline identity", err)
	}
	if !strings.Contains(err.Error(), "Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want fazai doctor hint", err.Error())
	}
}

func TestCheckCodexVersionContextDeadlineIsPreserved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), codexTestDeadline)
	defer cancel()
	run := func(ctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
		<-ctx.Done()
		return tools.CmdResult{}, ctx.Err()
	}
	started := time.Now()
	err := checkCodexVersion(ctx, codexVersionTestSpec(t), run)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline", err)
	}
	if !strings.Contains(err.Error(), "Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want fazai doctor hint", err.Error())
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("version cancellation took %v", elapsed)
	}
}

// A CLI that never answers --version is stopped at the probe's own limit, with a real process:
// the error says it timed out and the child is gone.
func TestCheckCodexVersionTimeoutStopsTheProcess(t *testing.T) {
	exe, rec := newFakeCodex(t, "versionhang")
	// Long enough for a loaded machine to start the fake and let it record its PID.
	const limit = 3 * time.Second
	spec := &codexLaunchSpec{exe: exe, env: os.Environ(), cwd: t.TempDir(), probeTimeout: limit}
	// What the child did, kept for the failure message before the probe discards it.
	var child string
	probe := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		res, err := tools.RunProcess(ctx, c)
		child = fmt.Sprintf("exit %d, err %v, stdout %q, stderr %q", res.ExitCode, err, res.Stdout, res.Stderr)
		return res, err
	}
	start := time.Now()
	err := checkCodexVersion(context.Background(), spec, probe)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "version probe timed out") {
		t.Fatalf("error = %v, want a probe timeout; child: %s", err, child)
	}
	if elapsed < limit || elapsed >= codexVersionProbeTimeout {
		t.Fatalf("took %v, want the %v limit then a prompt stop", elapsed, limit)
	}
	data, err := os.ReadFile(rec)
	if err != nil {
		t.Fatalf("the sleeping child never ran: %v", err)
	}
	var run struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(data, &run); err != nil || run.PID <= 0 {
		t.Fatalf("version record %q: %v", data, err)
	}
	waitGone(t, run.PID)
}

// The launch's cleanup hands the login back and removes the private tree. It must not run while
// the probe's processes may still be alive, and must run once after every other failure.
func TestPreflightCodexVersionCleanup(t *testing.T) {
	notDrained := &tools.GroupKillError{Err: fmt.Errorf("end the processes: %w", winsys.ErrJobNotDrained)}
	killFailed := &tools.GroupKillError{Err: errors.New("operation not permitted")}
	cleanErr := errors.New("cleanup failed")
	good := "codex-cli " + CodexMinimumVersion + "\n"
	for _, tc := range []struct {
		name     string
		stdout   string
		runErr   error
		cleanErr error
		cleanups int
		want     []error // identities the error must keep; none means success
		refused  bool
	}{
		{name: "not drained", stdout: good, runErr: notDrained, want: []error{notDrained, winsys.ErrJobNotDrained}, refused: true},
		{name: "not drained after a cancel", runErr: errors.Join(context.Canceled, notDrained),
			want: []error{context.Canceled, notDrained, winsys.ErrJobNotDrained}, refused: true},
		{name: "other kill failure", runErr: killFailed, cleanups: 1, want: []error{killFailed}},
		{name: "cleanup failure is reported", runErr: killFailed, cleanErr: cleanErr, cleanups: 1, want: []error{killFailed, cleanErr}},
		{name: "success keeps the launch", stdout: good},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := codexVersionTestSpec(t)
			cleanups := 0
			spec.cleanup = func() error { cleanups++; return tc.cleanErr }
			err := preflightCodexVersion(context.Background(), spec, func(context.Context, tools.Cmd) (tools.CmdResult, error) {
				// Fresh bytes every time: checkCodexVersion zeroes the output it was given.
				return tools.CmdResult{Stdout: []byte(tc.stdout)}, tc.runErr
			})
			if cleanups != tc.cleanups {
				t.Errorf("cleanup ran %d times, want %d", cleanups, tc.cleanups)
			}
			if (err == nil) != (len(tc.want) == 0) {
				t.Fatalf("err = %v, want identities %v", err, tc.want)
			}
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Errorf("err = %v, want it to keep %v", err, want)
				}
			}
			if got := errors.Is(err, errCleanupRefused); got != tc.refused {
				t.Errorf("kept-files warning = %v, want %v: %v", got, tc.refused, err)
			}
			if err != nil && strings.Contains(err.Error(), spec.cwd) {
				t.Errorf("error names the private folder: %v", err)
			}
		})
	}
}
