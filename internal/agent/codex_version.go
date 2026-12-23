package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// CodexMinimumVersion is the oldest exact stable Codex release accepted by the runtime
// preflight. Older releases cannot parse the strict 0.177.4 configuration schema.
const CodexMinimumVersion = "0.177.4"

const (
	codexClientName = "fazai"
	// A cold or loaded machine can take several seconds just to start the CLI (a Node shim, a
	// first antivirus scan), so the probe gets the same budget as the app-server's startup.
	codexVersionProbeTimeout = codexStartupTimeout
	codexVersionMaxOutput    = 64 << 10
	codexVersionMaxToken     = 40
	codexDoctorHint          = "Run fazai doctor to check the installation."
)

// codexVersionTokenPattern is the bounded semver-shaped token accepted in --version output and
// the initialize user agent. There are no substring matches: a token embedded in longer text is
// not a version.
var codexVersionTokenPattern = regexp.MustCompile(`^((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?)$`)

var codexStableVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// ParseCodexVersion extracts the unique version from positively Codex-branded exact lines of
// bounded --version output. The 0.177.4 CLI's line is "codex-cli X.Y.Z"; unbranded shim, node,
// mise or warning text is ignored rather than guessed, and conflicting branded lines fail closed.
// stdout and stderr are both scanned because launcher shims differ in where warnings or the
// version itself are written.
func ParseCodexVersion(stdout, stderr []byte) (string, bool) {
	version := ""
	found := false
	ambiguous := false
	scan := func(data []byte) {
		for len(data) > 0 && !ambiguous {
			line, rest, more := bytes.Cut(data, []byte("\n"))
			if token, ok := parseCodexBrandedVersionLine(line); ok {
				if !found {
					version, found = token, true
				} else if token != version {
					ambiguous = true
				}
			}
			if !more {
				break
			}
			data = rest
		}
	}
	scan(stdout)
	scan(stderr)
	if !found || ambiguous {
		return "", false
	}
	return version, true
}

// parseCodexBrandedVersionLine accepts only the exact branded version line shape printed by the
// CLI: one ASCII space between the package name and version, no other text or padding.
func parseCodexBrandedVersionLine(line []byte) (string, bool) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	candidate, ok := bytes.CutPrefix(line, []byte("codex-cli "))
	if !ok || len(candidate) == 0 || len(candidate) > codexVersionMaxToken || bytes.ContainsAny(candidate, " \t\r") {
		return "", false
	}
	m := codexVersionTokenPattern.FindSubmatch(candidate)
	if m == nil {
		return "", false
	}
	return string(m[1]), true
}

func codexStableVersionParts(version string) ([3]int, bool) {
	var out [3]int
	if len(version) > codexVersionMaxToken || !codexStableVersionPattern.MatchString(version) {
		return out, false
	}
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return [3]int{}, false
		}
		out[i] = n
	}
	return out, true
}

// CodexVersionSupported reports whether version is an exact stable semver release at or after
// CodexMinimumVersion, and not one CodexVersionTooNew refuses. Prereleases and build metadata are
// never accepted, even when their numeric core is newer.
func CodexVersionSupported(version string) bool {
	return codexVersionAtLeastMinimum(version) && !CodexVersionTooNew(version)
}

// CodexVersionTooNew reports whether version is a stable release this system refuses because nobody
// has checked what it writes to disk. Only macOS has such a limit.
func CodexVersionTooNew(version string) bool { return codexVersionAfter(version, codexNewestVersion) }

// codexVersionAfter reports whether version belongs to a release line after newest (major, minor).
// A zero newest is no limit; patch releases of the newest line are accepted.
func codexVersionAfter(version string, newest [2]int) bool {
	got, ok := codexStableVersionParts(version)
	if !ok || newest == ([2]int{}) {
		return false
	}
	return got[0] > newest[0] || got[0] == newest[0] && got[1] > newest[1]
}

// CodexNewestVersion names the newest accepted release line, or "" when there is no limit.
func CodexNewestVersion() string {
	if codexNewestVersion == ([2]int{}) {
		return ""
	}
	return fmt.Sprintf("%d.%d", codexNewestVersion[0], codexNewestVersion[1])
}

func codexVersionAtLeastMinimum(version string) bool {
	got, ok := codexStableVersionParts(version)
	if !ok {
		return false
	}
	minimum, ok := codexStableVersionParts(CodexMinimumVersion)
	if !ok {
		return false
	}
	for i := range got {
		if got[i] != minimum[i] {
			return got[i] > minimum[i]
		}
	}
	return true
}

// CodexIsolatedEnv derives the exact writable-root overrides used by the Codex runtime. root
// must already contain the runtime's private config, data, state, cache, home, runtime, tmp and
// codex subdirectories; this helper only builds the environment and performs no filesystem I/O.
func CodexIsolatedEnv(base []string, root string) []string {
	return codexChildEnv(base, codexDirs{
		home:      filepath.Join(root, "home"),
		config:    filepath.Join(root, "config"),
		data:      filepath.Join(root, "data"),
		state:     filepath.Join(root, "state"),
		cache:     filepath.Join(root, "cache"),
		runtime:   filepath.Join(root, "runtime"),
		tmp:       filepath.Join(root, "tmp"),
		codexHome: filepath.Join(root, "codex"),
	})
}

// ResolveCodexExecutable returns the absolute Codex executable path used by the runtime. An
// empty name means the codex binary on PATH.
func ResolveCodexExecutable(name string) (string, error) {
	return resolveExecutable(name, "codex")
}

// ResolveCodexCommand returns the argument vector prefix that runs Codex: the absolute program
// followed by any fixed leading arguments, to which the caller appends Codex's own arguments.
// An empty name means codex on PATH. On Linux the prefix is exactly ResolveCodexExecutable's
// path. On Windows an npm .cmd shim is read, never run, and becomes node.exe plus its script
// (winsys.ResolveAgent), looked up in env's PATH, so cmd.exe never parses an argument.
func ResolveCodexCommand(name string, env []string) ([]string, error) {
	return resolveAgentCommand(name, "codex", env)
}

type codexVersionProcessFunc func(context.Context, tools.Cmd) (tools.CmdResult, error)

// checkCodexVersion runs the resolved executable's --version probe with exactly the isolated
// environment and working directory later used for app-server. The probe is bounded and its
// stderr is never surfaced: version output is the only trustworthy part, and both streams are
// zeroed before returning.
func checkCodexVersion(ctx context.Context, spec *codexLaunchSpec, run codexVersionProcessFunc) error {
	if spec == nil || spec.exe == "" || spec.cwd == "" || len(spec.env) == 0 {
		return fmt.Errorf("agent: Codex version probe launch is incomplete")
	}
	if run == nil {
		return fmt.Errorf("agent: no Codex version probe runner")
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("agent: Codex version probe: %w", err)
	}
	timeout := spec.probeTimeout
	if timeout <= 0 {
		timeout = codexVersionProbeTimeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := run(probeCtx, tools.Cmd{
		Argv:      append(append([]string{spec.exe}, spec.lead...), "--version"),
		Dir:       spec.cwd,
		Env:       append([]string(nil), spec.env...),
		MaxOutput: codexVersionMaxOutput,
		Lifetime:  tools.ReapGroup,
	})
	if err != nil {
		zeroBytes(res.Stdout)
		zeroBytes(res.Stderr)
		cause := codexVersionRunnerCause(err)
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(cause, ctxErr) {
			cause = errors.Join(cause, ctxErr)
		} else if ctxErr == nil {
			if timeoutErr := probeCtx.Err(); timeoutErr != nil && !errors.Is(cause, timeoutErr) {
				cause = errors.Join(cause, timeoutErr)
			}
		}
		if ctx.Err() == nil && probeCtx.Err() != nil {
			return codexVersionProbeFailure("timed out", cause)
		}
		return codexVersionProbeFailure("did not complete", cause)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		zeroBytes(res.Stdout)
		zeroBytes(res.Stderr)
		action := "did not complete"
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			action = "timed out"
		}
		return codexVersionProbeFailure(action, ctxErr)
	}
	if probeErr := probeCtx.Err(); probeErr != nil {
		zeroBytes(res.Stdout)
		zeroBytes(res.Stderr)
		return codexVersionProbeFailure("timed out", probeErr)
	}
	version, ok := ParseCodexVersion(res.Stdout, res.Stderr)
	zeroBytes(res.Stdout)
	zeroBytes(res.Stderr)
	if res.OutputIncomplete || res.StdoutDropped > 0 || res.StderrDropped > 0 || res.ExitCode != 0 || !ok {
		return codexInvalidVersionError()
	}
	if !CodexVersionSupported(version) {
		return codexUnsupportedVersionError(version)
	}
	return nil
}

// codexVersionRunnerCause keeps the typed process-supervisor causes without copying arbitrary
// runner error text into user-facing output. RunProcess errors never contain child output.
func codexVersionRunnerCause(err error) error {
	var causes []error
	if errors.Is(err, context.Canceled) {
		causes = append(causes, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		causes = append(causes, context.DeadlineExceeded)
	}
	var killErr *tools.GroupKillError
	if errors.As(err, &killErr) {
		causes = append(causes, killErr)
	}
	return errors.Join(causes...)
}

func codexVersionProbeFailure(action string, cause error) error {
	base := fmt.Errorf("agent: Codex version probe %s. %s", action, codexDoctorHint)
	if cause != nil {
		return errors.Join(base, cause)
	}
	return base
}

func codexInvalidVersionError() error {
	return fmt.Errorf("agent: Codex version isn't supported. %s", codexDoctorHint)
}

func codexUnsupportedVersionError(version string) error {
	if CodexVersionTooNew(version) {
		return fmt.Errorf("agent: Codex %s hasn't been checked on this system yet. Install Codex %s or choose Claude Code.", version, CodexNewestVersion())
	}
	return fmt.Errorf("agent: Codex %s or newer is required (found %s). Update Codex.", CodexMinimumVersion, version)
}

// codexInitializeUserAgentVersion extracts the app-server binary version from the exact UA
// shape produced through initialize in Codex 0.177.4: "<client>/<cargo version> (<os>; <arch>)
// <terminal>...". Only this first product token is authoritative; versions in the client suffix
// or free-form terminal text are deliberately ignored. Unverifiable shapes return false rather
// than failing closed because old schema versions did not promise this field.
func codexInitializeUserAgentVersion(userAgent string) (string, bool) {
	if userAgent == "" || len(userAgent) > 512 {
		return "", false
	}
	for _, r := range userAgent {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	first, rest, ok := strings.Cut(userAgent, " ")
	if !ok || strings.TrimSpace(rest) == "" {
		return "", false
	}
	prefix := codexClientName + "/"
	if !strings.HasPrefix(first, prefix) {
		return "", false
	}
	candidate := strings.TrimPrefix(first, prefix)
	if candidate == "" || len(candidate) > codexVersionMaxToken {
		return "", false
	}
	m := codexVersionTokenPattern.FindStringSubmatch(candidate)
	if m == nil {
		return "", false
	}
	return m[1], true
}
