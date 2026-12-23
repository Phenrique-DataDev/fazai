package health

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// codexFilesKept is the fixed warning for a check whose private files were deliberately left.
const codexFilesKept = "Private files were kept because Codex may still be using them"

// withKeptFiles adds codexFilesKept to a result that already failed because a command could not
// be stopped.
func withKeptFiles(r Result) Result {
	if r.Detail != "" {
		r.Detail += ". "
	}
	r.Detail += codexFilesKept
	return r
}

// CodexOptions configures CodexProbe. The zero value checks the `codex` on PATH.
type CodexOptions struct {
	Executable string                                    // "" = codex from PATH
	LookPath   func(string) (string, error)              // test seam; production uses agent.ResolveCodexExecutable (agent.ResolveCodexCommand on Windows)
	Env        []string                                  // KEY=VALUE base; default os.Environ(). Always passed through agent.CodexIsolatedEnv
	Exec       CaptureExecFunc                           // default runs the program for real
	MkdirTemp  func(dir, pattern string) (string, error) // test seam; default the verified private tree; working and home dirs are always private
}

// CodexProbe checks that the Codex CLI exists, reports its version, and is logged in with a
// ChatGPT account using `codex --version` and `codex login status`. Both read local state and make
// no model call. Production executable resolution, version parsing and the sanitized private
// environment are the exact helpers used by Codex runtime sessions. The commands run in a private
// empty working directory with isolated HOME, CODEX_HOME, XDG and TMPDIR paths, and the status
// command forces the file auth store so no user config is loaded. Its only auth source is the
// user's existing regular auth.json: a symlink on Linux (never a copy of credentials), and on
// Windows the private copy Codex sessions use, handed back after the commands exit; provider config,
// .env files, plugins, MCP servers, hooks and keyring auth in the user's Codex home are not
// consulted. API-key variables, provider overrides and Claude tokens are stripped by the shared
// Codex environment. Only the exact ChatGPT status line and version token are read; account
// identifiers, keys and other output never reach a Result.
func CodexProbe(o CodexOptions) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		return []Result{checkCodex(ctx, o)}
	}}
}

func checkCodex(ctx context.Context, o CodexOptions) (res Result) {
	const (
		label = "Codex CLI"
		app   = "codex"
	)
	name := o.Executable
	if name == "" {
		name = app
	}
	lookupFailed := func(err error) Result {
		return lookupFailure(label, app, "Install Codex CLI and make sure codex is on your PATH, then log in with codex login.", err)
	}
	base := o.Env
	if base == nil {
		base = os.Environ()
	}
	var prog agentProgram
	var err error
	if o.LookPath != nil {
		// Tests keep the narrow LookPath seam; production below uses the exact runtime resolver so
		// PATH shims (mise and similar, npm shims on Windows) resolve identically before the
		// private cwd is entered.
		path, err := o.LookPath(name)
		if err != nil {
			return lookupFailed(err)
		}
		path, err = resolveExecutable(path)
		if err != nil {
			return agentResult(label, Failed, "Couldn't resolve the Codex CLI path", "Check that codex is on your PATH.", errDetail(err))
		}
		prog = agentProgram{exe: path}
	} else {
		prog, err = lookupCodex(name, sanitizedNonClaudeEnv(base))
		if err != nil {
			return lookupFailed(err)
		}
	}

	tree, err := preparePrivateDir(base, o.MkdirTemp)
	if err != nil {
		return agentResult(label, Failed, "Couldn't prepare a folder to check Codex CLI", "", errDetail(err))
	}
	root := tree.Root()
	// One cleanup, in this order: the login is handed back (Windows writes a refreshed login back
	// to the user's file) only after every child exited, and before the tree that holds the copy
	// is removed. Both failures are reported. If a command's processes were not seen to end
	// (Windows only), neither runs: a live Codex may still be using the login copy and the tree.
	var finishLogin func() error
	notDrained := false
	defer func() {
		if notDrained {
			res = withKeptFiles(res)
			return
		}
		handBack := cleanupStep{what: "hand back the Codex login",
			fix: "Run codex login status in a terminal; if Codex asks you to log in, run codex login."}
		if finishLogin != nil {
			handBack.err = finishLogin()
		}
		res = withCleanup(res, label, handBack, removeStep(tree))
	}()

	var cwd, codexHome string
	for _, name := range []string{"cwd", "home", "config", "data", "state", "cache", "runtime", "tmp", "codex"} {
		p, err := tree.Mkdir(name)
		if err != nil {
			return agentResult(label, Failed, "Couldn't prepare a folder to check Codex CLI", "", errDetail(err))
		}
		switch name {
		case "cwd":
			cwd = p
		case "codex":
			codexHome = p
		}
	}

	// The user's login, if any, becomes codexHome/auth.json: a link to the user's file on Linux, a
	// private copy handed back by finishLogin on Windows. Nothing else of the user's Codex home is
	// visible to the check.
	hasFileAuth, finish, failed := linkCodexAuth(base, codexHome)
	finishLogin = finish
	if failed != nil {
		return *failed
	}

	env := agent.CodexIsolatedEnv(base, root)
	run := o.Exec
	if run == nil {
		run = runCapture
	}
	capture := prog.capture(run)
	run = func(ctx context.Context, exe string, args, env []string, dir string) ([]byte, []byte, error) {
		stdout, stderr, err := capture(ctx, exe, args, env, dir)
		if errors.Is(err, winsys.ErrJobNotDrained) {
			notDrained = true
		}
		return stdout, stderr, err
	}
	path := prog.exe

	version, failed := readVersionParsed(ctx, label, app, path, run, env, cwd, agent.ParseCodexVersion)
	if failed != nil {
		return *failed
	}
	// Runtime sessions use the strict app-server config contract validated against the shared
	// minimum; fail clearly on older or prerelease CLIs instead of running options their schema
	// might not support.
	if agent.CodexVersionTooNew(version) {
		return agentResult(label, Failed, "This Codex CLI version hasn't been checked with fazai on macOS yet",
			"Install Codex CLI "+agent.CodexNewestVersion()+", or choose Claude Code in settings.", "found "+version)
	}
	if !agent.CodexVersionSupported(version) {
		fix := "Update Codex CLI to version " + agent.CodexMinimumVersion + " or newer, then run codex login status in a terminal."
		if _, stable := parseStableVersion(version); stable {
			return agentResult(label, Failed, "Codex CLI is too old", fix, "found "+version)
		}
		return agentResult(label, Failed, "Codex CLI version isn't supported", fix, "found "+version)
	}

	stdout, stderr, runErr := run(ctx, path, []string{"login", "status", "-c", `cli_auth_credentials_store="file"`}, env, cwd)
	var killErr *tools.GroupKillError
	if errors.As(runErr, &killErr) {
		return agentResult(label, Failed, "Couldn't stop the Codex CLI check",
			"Run codex login status in a terminal to see what it is waiting for.", errDetail(killErr))
	}
	if ctx.Err() != nil {
		return agentResult(label, Failed, "Codex CLI didn't answer in time",
			"Run codex login status in a terminal to see what it is waiting for.", ctx.Err().Error())
	}
	if errors.Is(runErr, ErrOutputIncomplete) {
		return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT",
			"Run codex login status in a terminal to see its answer.", "its answer was incomplete")
	}

	// `codex login status` writes its answer to stderr (stdout is empty), but a warning line may
	// precede it and a future version may move the answer. Scan both streams for known status
	// lines without ever echoing any line; unknown lines (warnings) are ignored and conflicting
	// known statuses fail closed.
	const (
		codexChatGPT = iota + 1
		codexNotLoggedIn
		codexAPIKey
		codexOtherLogin
		codexStatusError
	)
	status := 0
	conflict := false
	keyringError := false
	scan := func(stream []byte) {
		for _, raw := range strings.Split(string(stream), "\n") {
			line := strings.TrimSpace(raw)
			class := 0
			switch {
			case line == "Not logged in":
				class = codexNotLoggedIn
			case line == "Logged in using ChatGPT":
				class = codexChatGPT
			case strings.HasPrefix(line, "API key configured"):
				class = codexAPIKey
			case strings.HasPrefix(line, "Logged in using "):
				class = codexOtherLogin
			case strings.HasPrefix(line, "Error checking login status"):
				class = codexStatusError
				if strings.Contains(strings.ToLower(line), "keyring") {
					keyringError = true
				}
			}
			if class == 0 {
				continue
			}
			if status != 0 && status != class {
				conflict = true
			}
			status = class
		}
	}
	scan(stderr)
	scan(stdout)

	detail := "unreadable answer"
	var exit *ExitStatusError
	if errors.As(runErr, &exit) {
		detail = exit.Error()
	} else if runErr != nil {
		// keep the generic detail; the runner error may carry paths or account data
		detail = "could not run"
	}

	fix := "Run codex login and sign in with ChatGPT."
	if conflict {
		return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix, "conflicting login statuses")
	}
	switch status {
	case codexNotLoggedIn:
		if !hasFileAuth {
			fix = "Run codex login and sign in with ChatGPT. Keyring-only logins aren't supported by this check."
		}
		return agentResult(label, Failed, "Codex isn't logged in", fix, "")
	case codexAPIKey:
		return agentResult(label, Failed, "Codex uses an API key, not a ChatGPT login", fix, "")
	case codexStatusError:
		if keyringError {
			return agentResult(label, Failed, "Codex keyring-only logins aren't supported by this check",
				"Log in with file storage by running codex login, then check again.", "keyring login could not be read")
		}
		return agentResult(label, Failed, "Couldn't read Codex login state",
			"Check permissions on your Codex auth file, then run codex login status in a terminal.", "could not read login state")
	case codexChatGPT:
		if runErr != nil {
			return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix, detail)
		}
		if !hasFileAuth {
			return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix,
				"login status didn't match the linked auth file")
		}
		return agentResult(label, OK, "Logged in using ChatGPT (codex "+version+")", "", "")
	case codexOtherLogin:
		return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix, "")
	default:
		return agentResult(label, Failed, "Codex gave an unexpected answer to login status",
			"Update Codex CLI, then run codex login status in a terminal.", detail)
	}
}
