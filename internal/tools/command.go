package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	defaultCommandTimeout = 30 * time.Second
	maxCommandTimeoutSecs = 300
	maxCommandLen         = 8 << 10  // bytes of the command line
	maxOutputPerStream    = 32 << 10 // bytes kept of each of stdout and stderr
	helperTimeout         = 15 * time.Second
)

// Lifetime is what happens to the processes a command started once the command itself exits. A
// timeout or a cancel ends the command's process group whatever the value, except with
// Cmd.KeepRunning.
type Lifetime uint8

const (
	// KeepGroup leaves them alone on Linux; on Windows the command's job still ends them.
	KeepGroup Lifetime = iota
	// ReapGroup kills the command's process group, so background processes it started in that
	// group do not outlive it (one that left the group with setsid does).
	ReapGroup
	// Detached marks a helper that hands its work to a long-lived process (gtk-launch, xdg-open,
	// wl-copy): nothing is killed when it exits, and stdout/stderr are /dev/null so the survivor
	// never holds a pipe of ours. Only the exit code is reported.
	Detached
)

// Cmd is one process to run. Argv[0] is looked up in PATH; nothing here ever goes through a
// shell unless the caller itself puts one in Argv (only run_command does).
type Cmd struct {
	Argv  []string
	Dir   string
	Env   []string // the complete environment: nothing is inherited
	Stdin []byte   // nil means /dev/null
	// MaxOutput bounds the bytes kept of each of stdout and stderr; the rest is counted and dropped.
	MaxOutput int
	// Lifetime says what happens to processes the command leaves behind when it exits.
	Lifetime Lifetime
	// KeepRunning, with Detached, makes ctx bound only the wait: the process is left alone when it
	// ends. For a helper that may itself become the app it opens. POSIX only.
	KeepRunning bool
}

// CmdResult is what a finished process produced.
type CmdResult struct {
	Stdout, Stderr               []byte
	StdoutDropped, StderrDropped int64 // bytes past MaxOutput
	ExitCode                     int   // -1 when killed by a signal
	// OutputIncomplete: the process exited but a process outside its group kept the output pipes
	// open past the drain delay, so the captured output may be cut short.
	OutputIncomplete bool
}

// Runner starts a process and waits for it. A non-zero exit is not an error: it is reported in
// CmdResult. The error is non-nil only when the process could not start or ctx ended; on ctx end
// the runner kills the process group, reaps it and returns the partial output with ctx.Err(); a
// failed kill is joined to that error as a *GroupKillError. With Cmd.KeepRunning nothing is killed.
type Runner interface {
	Run(ctx context.Context, c Cmd) (CmdResult, error)
}

// GroupKillError reports that signalling a command's process group failed for a reason other than
// the group being gone already. A command may then still be running, so callers must not claim
// it was stopped, whatever else (a timeout, a cancel) the error is joined with.
type GroupKillError struct{ Err error }

func (e *GroupKillError) Error() string {
	return "could not stop the command's process group: " + e.Err.Error()
}

func (e *GroupKillError) Unwrap() error { return e.Err }

// failure picks the error for a failed execute: a failed group kill is always reported (it keeps
// the cause it was joined with), otherwise a canceled ctx is returned bare.
func failure(ctx context.Context, tool string, err error) error {
	var ke *GroupKillError
	if !errors.As(err, &ke) {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
	}
	return fmt.Errorf("tools: %s: %w", tool, err)
}

// Exec configures how tools start processes. The zero value runs real processes in the user's
// home directory with the daemon's environment filtered by an allowlist.
type Exec struct {
	Runner  Runner                 // nil: real os/exec
	Environ func() []string        // nil: os.Environ; the result is still filtered
	Dir     string                 // working directory; "" means the user's home
	HomeDir func() (string, error) // nil: os.UserHomeDir; only used when Dir is empty
}

func (r *Registry) runner() Runner {
	if r.deps.Exec.Runner != nil {
		return r.deps.Exec.Runner
	}
	return execRunner{}
}

func (r *Registry) cmdEnv() []string {
	environ := os.Environ
	if f := r.deps.Exec.Environ; f != nil {
		environ = f
	}
	return sanitizeEnv(environ())
}

// cmdDir resolves the working directory of spawned processes: the injected Dir, else the user's
// home. It never falls back to "/": an unresolved home is an error the model and user can see.
func (r *Registry) cmdDir() (string, error) {
	d := r.deps.Exec.Dir
	if d == "" {
		home := os.UserHomeDir
		if f := r.deps.Exec.HomeDir; f != nil {
			home = f
		}
		h, err := home()
		if err != nil {
			return "", fmt.Errorf("tools: cannot find the home directory to run in: %w", err)
		}
		d = h
	}
	if !filepath.IsAbs(d) {
		return "", fmt.Errorf("tools: the working directory %q is not an absolute path", d)
	}
	return d, nil
}

func (r *Registry) newCmd(argv []string, stdin []byte, maxOut int) (Cmd, error) {
	dir, err := r.cmdDir()
	if err != nil {
		return Cmd{}, err
	}
	return Cmd{Argv: argv, Dir: dir, Env: r.cmdEnv(), Stdin: stdin, MaxOutput: maxOut}, nil
}

// execute runs c with a deadline of timeout on top of ctx. A deadline hit is reported as
// timedOut (not an error); cancellation of ctx itself is returned as ctx.Err().
func (r *Registry) execute(ctx context.Context, c Cmd, timeout time.Duration) (res CmdResult, timedOut bool, err error) {
	if err := ctx.Err(); err != nil {
		return CmdResult{}, false, err
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err = r.runner().Run(tctx, c)
	// A failed group kill outranks the timeout and cancel it is joined with: the command may
	// still be running, so it must not be reported as stopped.
	var ke *GroupKillError
	if errors.As(err, &ke) {
		return res, false, err
	}
	if cerr := ctx.Err(); cerr != nil {
		return res, false, cerr
	}
	// The deadline counts even if the runner did not report it (it may return nil, or a result,
	// after the deadline passed): the command must be treated as timed out, not as finished.
	if errors.Is(tctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return res, true, nil
	}
	return res, false, err
}

// helper describes a short-lived helper process (gtk-launch, xdg-open, wl-copy).
type helper struct {
	tool    string // the MCP tool, for error text
	argv    []string
	env     []string // set on top of the allowlisted environment
	stdin   []byte
	timeout time.Duration
	hint    string // appended to a failure: what usually causes it
}

// runHelper runs h Detached and turns a timeout or a non-zero exit into an
// error. A detached helper has no stderr to quote, so the hint says what to check instead.
func (r *Registry) runHelper(ctx context.Context, h helper) error {
	c, err := r.newCmd(h.argv, h.stdin, 0)
	if err != nil {
		return err
	}
	c.Env = append(c.Env, h.env...)
	c.Lifetime = Detached
	res, timedOut, err := r.execute(ctx, c, h.timeout)
	switch {
	case err != nil:
		return failure(ctx, h.tool, err)
	case timedOut:
		return fmt.Errorf("tools: %s: %s did not finish within %s", h.tool, h.argv[0], h.timeout)
	case res.ExitCode != 0:
		return fmt.Errorf("tools: %s: %s failed (exit %d)%s", h.tool, h.argv[0], res.ExitCode, h.hint)
	}
	return nil
}

// snippet is a short single-line excerpt of a helper's stderr for error text.
func snippet(b []byte) string {
	s := strings.ToValidUTF8(strings.TrimSpace(string(b)), "\uFFFD")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "") + "…"
	}
	if s == "" {
		return "no error output"
	}
	return s
}

// envAllow is the whole environment a spawned process sees. It is an allowlist on purpose: the
// daemon's environment can carry API keys, the MCP capability and agent variables that a command
// must never inherit or echo back to the model.
var envAllow = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true,
	"LANGUAGE": true, "TZ": true, "TMPDIR": true,
	"WAYLAND_DISPLAY": true, "DISPLAY": true, "NIRI_SOCKET": true, "DBUS_SESSION_BUS_ADDRESS": true,
	// XDG keys are listed one by one: a prefix rule would also pass whatever else is named XDG_….
	"XDG_RUNTIME_DIR": true, "XDG_SESSION_TYPE": true, "XDG_CURRENT_DESKTOP": true, "XDG_SESSION_DESKTOP": true,
	"XDG_DATA_DIRS": true, "XDG_CONFIG_DIRS": true, "XDG_DATA_HOME": true, "XDG_CONFIG_HOME": true,
	"XDG_CACHE_HOME": true, "XDG_STATE_HOME": true,
}

var envAllowPrefix = []string{"LC_"}

// envSecretish names are dropped even if an allowlisted prefix would admit them.
var envSecretish = []string{"TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "KEY", "CAPABILITY", "FAZAI", "ANTHROPIC", "CLAUDE"}

// platformAllow is platformEnvAllow keyed like envKey.
var platformAllow = func() map[string]bool {
	m := make(map[string]bool, len(platformEnvAllow))
	for _, k := range platformEnvAllow {
		m[envKey(k)] = true
	}
	return m
}()

// envAllowed matches k by envKey: exactly on POSIX, case-insensitively on Windows, where "Path"
// is PATH and "github_token" must be refused like GITHUB_TOKEN.
func envAllowed(k string) bool {
	u := strings.ToUpper(k)
	for _, s := range envSecretish {
		if strings.Contains(u, s) {
			return false
		}
	}
	key := envKey(k)
	if envAllow[key] || platformAllow[key] {
		return true
	}
	for _, p := range envAllowPrefix {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// sanitizeEnv keeps the allowlisted KEY=VALUE entries in order and guarantees a PATH. On Windows
// a variable given more than once, in any case ("Path" and "PATH"), keeps only its last value
// (dedupEnv), so the PATH a program is resolved in is the PATH it runs with.
func sanitizeEnv(environ []string) []string {
	out := make([]string, 0, len(environ)+1)
	hasPath := false
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" || !envAllowed(k) {
			continue
		}
		if envKey(k) == "PATH" {
			hasPath = true
		}
		out = append(out, kv)
	}
	out = dedupEnv(out)
	if !hasPath {
		if p := fallbackPath(); p != "" {
			out = append(out, "PATH="+p)
		}
	}
	return out
}

func runCommandDef() *toolDef {
	return &toolDef{
		name: "run_command",
		desc: "Run a shell command with " + shellName + " and return its exit code, stdout and stderr (each truncated past 32 KiB). " +
			"The user is always asked to approve the exact command first. Use it only when no other tool can do the job; " +
			commandScope + " To open an app or URL use launch_app or open_url instead.",
		args: append([]argSpec{
			{name: "command", typ: "string", required: true, desc: "The shell command line, exactly as it should run"},
			{name: "timeout_seconds", typ: "integer", desc: "Kill the command after this many seconds (1 to 300, default 30)"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			cmdline := argStr(args, "command")
			switch {
			case strings.TrimSpace(cmdline) == "":
				return Prepared{}, errors.New("tools: run_command: \"command\" must not be empty")
			case len(cmdline) > maxCommandLen:
				return Prepared{}, fmt.Errorf("tools: run_command: command is longer than %d bytes", maxCommandLen)
			case !utf8.ValidString(cmdline) || strings.ContainsRune(cmdline, 0):
				return Prepared{}, errors.New("tools: run_command: command must be valid text without NUL bytes")
			}
			if err := checkShellLine(cmdline); err != nil {
				return Prepared{}, fmt.Errorf("tools: run_command: %w", err)
			}
			// The shell is resolved now: a line that could not run is refused before it is shown
			// for approval, and Run starts exactly this argv.
			argv, err := shellArgv(cmdline)
			if err != nil {
				return Prepared{}, fmt.Errorf("tools: run_command: %w", err)
			}
			timeout := defaultCommandTimeout
			if _, ok := args["timeout_seconds"]; ok {
				n := argInt(args, "timeout_seconds")
				if n < 1 || n > maxCommandTimeoutSecs {
					return Prepared{}, fmt.Errorf("tools: run_command: timeout_seconds must be 1 to %d, got %d", maxCommandTimeoutSecs, n)
				}
				timeout = time.Duration(n) * time.Second
			}
			// The directory is resolved now so the approval shows exactly where the command runs,
			// and Run uses that same path.
			dir, err := r.cmdDir()
			if err != nil {
				return Prepared{}, err
			}
			gen := r.generation()
			// The approval dialog shows Detail: the exact command line first, then where and for how long.
			actual := fmt.Sprintf("%s\n(in %s, stops after %s)", cmdline, dir, timeout)
			step := core.Step{Tool: "run_command", Title: "Running a command", Detail: stepDetail(actual, args)}
			return Prepared{Step: step, MandatoryApproval: true, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				c := Cmd{Argv: append([]string(nil), argv...), Dir: dir, Env: r.cmdEnv(),
					MaxOutput: maxOutputPerStream, Lifetime: ReapGroup}
				res, timedOut, err := r.execute(ctx, c, timeout)
				if err != nil {
					return mcp.CallResult{}, failure(ctx, "run_command", err)
				}
				return commandResult(res, timedOut, timeout), nil
			}}, nil
		},
	}
}

// commandResult renders a finished command for the model. Non-zero exits and timeouts are marked
// as errors so the model notices, but the output is still returned.
func commandResult(res CmdResult, timedOut bool, timeout time.Duration) mcp.CallResult {
	var b strings.Builder
	failed := true
	switch {
	case timedOut:
		fmt.Fprintf(&b, "Timed out after %s and was killed.\n", timeout)
	case res.ExitCode < 0:
		b.WriteString("Terminated by a signal.\n")
	case res.ExitCode != 0:
		fmt.Fprintf(&b, "Exit code %d.\n", res.ExitCode)
	default:
		b.WriteString("Exit code 0.\n")
		failed = res.OutputIncomplete // an unreliable capture is not a clean success
	}
	writeStream(&b, "stdout", res.Stdout, res.StdoutDropped)
	writeStream(&b, "stderr", res.Stderr, res.StderrDropped)
	if len(res.Stdout) == 0 && len(res.Stderr) == 0 && res.StdoutDropped == 0 && res.StderrDropped == 0 {
		b.WriteString("(no output)\n")
	}
	if res.OutputIncomplete {
		b.WriteString("[the output may be incomplete: a process outside the command's process group kept it open]\n")
	}
	out := textResult(b.String())
	out.IsError = failed
	return out
}

func writeStream(b *strings.Builder, name string, data []byte, dropped int64) {
	if len(data) == 0 && dropped == 0 {
		return
	}
	s := strings.ToValidUTF8(string(data), "\uFFFD")
	fmt.Fprintf(b, "--- %s ---\n%s", name, s)
	if !strings.HasSuffix(s, "\n") {
		b.WriteString("\n")
	}
	if dropped > 0 {
		fmt.Fprintf(b, "[%d more bytes truncated]\n", dropped)
	}
}
