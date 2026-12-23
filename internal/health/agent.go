package health

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// CaptureExecFunc runs a program and returns its bounded stdout and stderr. A non-zero exit is an
// *ExitStatusError but both streams are still returned; truncated or incomplete output is
// ErrOutputIncomplete. Like ExecFunc it must return only after the program and everything it
// started are reaped. Stderr is captured because `codex login status` writes its answer there;
// callers must never echo either stream into a Result.
type CaptureExecFunc func(ctx context.Context, exe string, args, env []string, dir string) (stdout, stderr []byte, err error)

// AgentProbe checks the selected agent CLI (Settings.Agent). Empty and claude use the existing
// ClaudeProbe, codex and opencode use their own checks. Every kind reports the Claude check ID so
// the daemon's core.Health.Claude field and the Setup page don't need a per-kind contract; the
// Result Label names the selected CLI for doctor.
func AgentProbe(kind core.AgentKind) Probe {
	switch agent.NormalizeKind(kind) {
	case core.AgentClaude:
		return ClaudeProbe(ClaudeOptions{})
	case core.AgentCodex:
		return CodexProbe(CodexOptions{})
	case core.AgentOpenCode:
		if err := agent.OpenCodeUnsupported(); err != nil {
			return unsupportedOpenCodeProbe()
		}
		return OpenCodeProbe(OpenCodeOptions{})
	default:
		return unknownAgentProbe(kind)
	}
}

// unsupportedOpenCodeProbe answers where agent.OpenCodeUnsupported refuses OpenCode: only macOS.
func unsupportedOpenCodeProbe() Probe {
	return Probe{Checks: []Check{Claude}, Run: func(context.Context) []Result {
		return []Result{agentResult("OpenCode", Failed, "OpenCode isn't supported on macOS",
			"Choose Claude Code or Codex in settings.", "it saves screenshots to disk")}
	}}
}

func unknownAgentProbe(kind core.AgentKind) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(context.Context) []Result {
		return []Result{{
			Check: Claude, Label: "Agent", Required: true, Status: Failed,
			Summary: "Unknown agent",
			Fix:     "Choose claude, codex or opencode in settings.",
			Detail:  clean(string(kind)),
		}}
	}}
}

func agentResult(label string, status Status, summary, fix, detail string) Result {
	return Result{Check: Claude, Label: label, Required: true, Status: status, Summary: summary, Fix: fix, Detail: detail}
}

// runCapture is the bounded process runner for agent health checks. It uses the shared reviewed
// runner (tools.RunProcess) with its own process group, cancel kill and reap, bounded output on
// both streams, and exactly the given environment and working directory.
func runCapture(ctx context.Context, exe string, args, env []string, dir string) (stdout, stderr []byte, err error) {
	res, err := tools.RunProcess(ctx, tools.Cmd{
		Argv: append([]string{exe}, args...), Dir: dir, Env: env,
		MaxOutput: maxCapture, Lifetime: tools.ReapGroup,
	})
	if err != nil {
		return res.Stdout, res.Stderr, err
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 || res.StderrDropped > 0 {
		return res.Stdout, res.Stderr, ErrOutputIncomplete
	}
	if res.ExitCode != 0 {
		return res.Stdout, res.Stderr, &ExitStatusError{Code: res.ExitCode}
	}
	return res.Stdout, res.Stderr, nil
}

// envValue returns the value of key, matched as the platform matches environment keys. On Linux
// it is the first match by exact key, as before the Windows port; on Windows the last match
// ignoring case, the one a child sees (envLastWins).
func envValue(env []string, key string) string {
	value := ""
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if ok && envKeyEqual(k, key) {
			if !envLastWins {
				return v
			}
			value = v
		}
	}
	return value
}

// setEnv drops every entry for key (matched as envValue does) from a sorted KEY=VALUE slice and
// appends key=value in sorted order.
func setEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && envKeyEqual(k, key) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, key+"="+value)
	sort.Strings(out)
	return out
}

// agentProgram is a resolved agent CLI: the program to start and the fixed arguments that go
// before the check's own (the script of an npm shim on Windows; none on Linux).
type agentProgram struct {
	exe string
	pre []string
}

// capture binds run to p's fixed arguments, so the checks pass only their own.
func (p agentProgram) capture(run CaptureExecFunc) CaptureExecFunc {
	if len(p.pre) == 0 {
		return run
	}
	return func(ctx context.Context, exe string, args, env []string, dir string) ([]byte, []byte, error) {
		return run(ctx, exe, append(append([]string(nil), p.pre...), args...), env, dir)
	}
}

// stdout binds run to p's fixed arguments like capture.
func (p agentProgram) stdout(run ExecFunc) ExecFunc {
	if len(p.pre) == 0 {
		return run
	}
	return func(ctx context.Context, exe string, args, env []string, dir string) ([]byte, error) {
		return run(ctx, exe, append(append([]string(nil), p.pre...), args...), env, dir)
	}
}

// lookupFailure classifies a failed CLI lookup. Fixes name only the program, never a path.
func lookupFailure(label, app, installFix string, err error) Result {
	switch {
	case permissionDenied(err):
		return agentResult(label, Failed, label+" can't be run", "Check that the "+app+" program is executable by your user.", errDetail(err))
	case unsupportedLauncher(err):
		return agentResult(label, Failed, label+" is installed with a launcher fazai can't start",
			"Reinstall "+label+" as a native program or with npm, then check again.", errDetail(err))
	}
	return agentResult(label, Failed, label+" isn't installed", installFix, errDetail(err))
}

var versionRE = regexp.MustCompile(`^v?(\d+(?:\.\d+)+(?:[-+][0-9A-Za-z.-]+)?)$`)

// parseVersion extracts the version token from a short `--version` answer. Only the matched
// version, made of digits, dots and identifier punctuation, is ever returned; the rest is
// discarded.
func parseVersion(out []byte) (string, bool) {
	line := strings.TrimSpace(string(out))
	if line == "" {
		return "", false
	}
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	if strings.IndexFunc(line, func(r rune) bool {
		return r == '\x1b' || (r < 0x20 && r != '\t')
	}) >= 0 {
		return "", false
	}
	for _, field := range strings.Fields(line) {
		m := versionRE.FindStringSubmatch(field)
		if m != nil && len(m[1]) <= 40 {
			return m[1], true
		}
	}
	return "", false
}

// parseStableVersion parses a clean three-component release version (major.minor.patch).
// Prerelease/build suffixes, missing components and extra components are rejected.
func parseStableVersion(v string) ([3]int, bool) {
	var got [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return got, false
	}
	for i, part := range parts {
		if part == "" {
			return got, false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return got, false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return got, false
		}
		got[i] = n
	}
	return got, true
}

// versionAtLeast reports whether v is a clean stable three-component release at least want.
func versionAtLeast(v string, want [3]int) bool {
	got, ok := parseStableVersion(v)
	if !ok {
		return false
	}
	for i := 0; i < 3; i++ {
		if got[i] != want[i] {
			return got[i] > want[i]
		}
	}
	return true
}

type versionParser func(stdout, stderr []byte) (string, bool)

func parseVersionOutput(stdout, stderr []byte) (string, bool) {
	v, ok := parseVersion(stdout)
	if ok {
		return v, true
	}
	return parseVersion(stderr)
}

// readVersion runs `<app> --version` with the same sanitized environment and private directory as
// the login check. A failure returns a finished Result.
func readVersion(ctx context.Context, label, app, exe string, run CaptureExecFunc, env []string, dir string) (string, *Result) {
	return readVersionParsed(ctx, label, app, exe, run, env, dir, parseVersionOutput)
}

// readVersionParsed is readVersion with a CLI-specific parser, so a backend can reject ambiguous
// version tokens without changing the shared capture, timeout and exit-status handling.
func readVersionParsed(ctx context.Context, label, app, exe string, run CaptureExecFunc, env []string, dir string, parse versionParser) (string, *Result) {
	fail := func(summary, fix, detail string) *Result {
		r := agentResult(label, Failed, summary, fix, detail)
		return &r
	}
	stdout, stderr, runErr := run(ctx, exe, []string{"--version"}, env, dir)
	var killErr *tools.GroupKillError
	if errors.As(runErr, &killErr) {
		return "", fail("Couldn't stop the "+label+" check", "Run "+app+" --version in a terminal to see what it is waiting for.", errDetail(killErr))
	}
	if ctx.Err() != nil {
		return "", fail(label+" didn't answer in time", "Run "+app+" --version in a terminal to see what it is waiting for.", ctx.Err().Error())
	}
	if errors.Is(runErr, ErrOutputIncomplete) {
		return "", fail("Can't confirm the "+label+" version", "Run "+app+" --version in a terminal to see its answer.", "its answer was incomplete")
	}
	var exit *ExitStatusError
	if runErr != nil {
		detail := "could not run"
		if errors.As(runErr, &exit) {
			detail = exit.Error()
		}
		return "", fail(label+" gave an unexpected answer to --version", "Update "+label+", then run "+app+" --version in a terminal.", detail)
	}
	v, ok := parse(stdout, stderr)
	if !ok {
		return "", fail(label+" gave an unexpected answer to --version", "Update "+label+", then run "+app+" --version in a terminal.", "unreadable answer")
	}
	return v, nil
}

func resolveExecutable(path string) (string, error) {
	if path == "" {
		return "", errors.New("empty executable path")
	}
	return filepath.Abs(path)
}

func permissionDenied(err error) bool { return errors.Is(err, fs.ErrPermission) }

// sanitizedNonClaudeEnv applies the shared allowlist and then drops Claude-only credential
// variables (the subscription OAuth token and config dir) so Codex/OpenCode health commands
// never inherit another CLI's secret.
func sanitizedNonClaudeEnv(base []string) []string {
	env := agent.SanitizedEnv(base)
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "CLAUDE_CODE_OAUTH_TOKEN" || k == "CLAUDE_CONFIG_DIR" {
			continue
		}
		out = append(out, kv)
	}
	return out
}
