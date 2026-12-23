package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	codexMemoryPrefix  = "fazai-codex-"
	codexMCPTimeoutSec = 600.0
)

// codexLaunchSpec is the isolated process launch prepared for the Codex app-server. The RPC
// transport (added later) owns starting and reaping the process; cleanup removes the private
// tree, including the auth symlink and generated config, without touching the user's files.
type codexLaunchSpec struct {
	exe string
	// lead holds the fixed leading arguments of a resolved Windows npm shim (the Node script);
	// args already starts with them. Empty on Linux.
	lead    []string
	args    []string
	env     []string
	cwd     string
	cleanup func() error
	secrets []string
	// logDir is the plain file that keeps Codex from opening its log database, set only on macOS
	// (blockCodexLogs).
	logDir string
	// probeTimeout bounds the --version probe; zero means codexVersionProbeTimeout. Only tests
	// set it, so the timeout path runs without waiting out the real limit.
	probeTimeout time.Duration
}

// prepareCodexLaunch prepares Codex's isolated configuration and private directory tree. It
// never starts the process. On Linux it never reads auth.json: only its path is symlinked into
// the fresh CODEX_HOME so the ChatGPT login stays in the user's own file. On Windows a verified
// private copy is used and written back by cleanup (see CodexLogin).
//
// The config fields are restricted to the installed 0.177.4 schema
// (codex-rs/core/config.schema.json): no unknown keys may be introduced when --strict-config is
// passed to app-server.
func prepareCodexLaunch(opts Options) (_ *codexLaunchSpec, retErr error) {
	kind := NormalizeKind(opts.Kind)
	if kind != core.AgentCodex {
		return nil, fmt.Errorf("agent: %s isn't supported by the Codex backend", kind)
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}

	baseEnv := opts.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}

	// Resolve executables before any private working directory exists, so a relative
	// executable or PATH lookup can never change meaning once the child has a new cwd.
	codexArgv, err := ResolveCodexCommand(opts.Executable, baseEnv)
	if err != nil {
		return nil, codexSessionResolveError(err)
	}
	mcpExe := opts.MCPExecutable
	if mcpExe == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find the fazai executable: %w", err)
		}
		mcpExe = self
	}
	mcpExe, err = resolveExecutable(mcpExe, "")
	if err != nil {
		return nil, err
	}

	authSrc, err := CodexAuthSource(baseEnv)
	if err != nil {
		return nil, err
	}

	priv, err := newPrivateDir(baseEnv, codexMemoryPrefix)
	if err != nil {
		return nil, err
	}
	// cleanup runs only after the app-server (or the version probe) has been reaped: a Windows
	// login copy is written back first, then the private tree is removed whatever that returned.
	var login *CodexLogin
	cleanup := func() error { return errors.Join(login.Finish(), priv.remove()) }
	success := false
	defer func() {
		if !success {
			// A failed write-back or removal is reported with the error that caused it, never
			// dropped: either may leave a login or private files behind.
			if cerr := cleanup(); cerr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove Codex private state: %w", cerr))
			}
		}
	}()

	cwd, err := priv.mkdir("cwd")
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"home", "config", "data", "state", "cache", "runtime", "tmp", "codex"} {
		if _, err := priv.mkdir(name); err != nil {
			return nil, err
		}
	}

	// The working directory must start empty: no project instructions, skills or files from the
	// user's tree can be discovered from it.
	entries, err := os.ReadDir(cwd)
	if err != nil {
		return nil, fmt.Errorf("verify Codex working directory: %w", err)
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("agent: Codex working directory is not empty")
	}

	codexHome := filepath.Join(priv.root, "codex")
	logDir, err := blockCodexLogs(priv.root)
	if err != nil {
		return nil, err
	}
	configPath := filepath.Join(codexHome, "config.toml")
	if err := writeCodexConfig(configPath, logDir, mcpExe, opts.Socket, opts.SessionCapability); err != nil {
		return nil, err
	}
	if login, err = linkCodexLoginFrom(authSrc, codexHome); err != nil {
		return nil, err
	}

	childEnv := CodexIsolatedEnv(baseEnv, priv.root)
	secrets := append([]string{opts.SessionCapability}, secretValues(childEnv)...)

	success = true
	lead := append([]string(nil), codexArgv[1:]...)
	return &codexLaunchSpec{
		exe:     codexArgv[0],
		lead:    lead,
		args:    append(append([]string(nil), lead...), "app-server", "--strict-config", "--stdio"),
		env:     childEnv,
		cwd:     cwd,
		cleanup: cleanup,
		secrets: secrets,
		logDir:  logDir,
	}, nil
}

type codexDirs struct {
	home      string
	config    string
	data      string
	state     string
	cache     string
	runtime   string
	tmp       string
	codexHome string
}

// codexEnvDropped removes Claude-only variables, provider/API/credential overrides and fazai's
// own socket/capability from the child environment regardless of future allowlist edits.
func codexEnvDropped(key string) bool {
	if envDenied(key) {
		return true
	}
	upper := strings.ToUpper(key)
	switch upper {
	case "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER":
		return true
	}
	for _, prefix := range []string{"CLAUDE_", "ANTHROPIC_", "OPENAI_", "CODEX_", "FAZAI_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// codexChildEnv derives the minimal Codex environment from the sanitized base environment and
// points every writable root (HOME, XDG, CODEX_HOME, TMPDIR) at the private memory tree.
func codexChildEnv(baseEnv []string, dirs codexDirs) []string {
	kept := newEnvSet(sanitizedEnv(baseEnv), func(k string) bool { return !codexEnvDropped(k) })
	kept.set("HOME", dirs.home)
	kept.set("XDG_CONFIG_HOME", dirs.config)
	kept.set("XDG_DATA_HOME", dirs.data)
	kept.set("XDG_STATE_HOME", dirs.state)
	kept.set("XDG_CACHE_HOME", dirs.cache)
	kept.set("XDG_RUNTIME_DIR", dirs.runtime)
	kept.set("CODEX_HOME", dirs.codexHome)
	kept.set("TMPDIR", dirs.tmp)
	kept.setProfileDirs(dirs.home, dirs.config, dirs.data, dirs.tmp)
	return kept.list()
}

// tomlQuote encodes a TOML basic string. Quotes, backslashes and control characters are escaped
// so paths, sockets and capabilities cannot inject config keys or break out of the table.
func tomlQuote(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("value is not valid UTF-8")
	}
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("value contains NUL")
	}
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

// codexConfigTOML builds the strict config.toml. Every key is defined by the installed 0.177.4
// schema; the fazai MCP entry is the only server and is limited to direct model exposure.
func codexConfigTOML(mcpExe, socket, capability string) (string, error) {
	qExe, err := tomlQuote(mcpExe)
	if err != nil {
		return "", fmt.Errorf("quote MCP executable: %w", err)
	}
	qSocket, err := tomlQuote(socket)
	if err != nil {
		return "", fmt.Errorf("quote socket path: %w", err)
	}
	qCapability, err := tomlQuote(capability)
	if err != nil {
		return "", fmt.Errorf("quote session capability: %w", err)
	}

	var b strings.Builder
	b.WriteString(`model_provider = "openai"
forced_login_method = "chatgpt"
cli_auth_credentials_store = "file"
sandbox_mode = "read-only"
approval_policy = "never"
web_search = "disabled"
suppress_unstable_features_warning = true
allow_login_shell = false
check_for_update_on_startup = false
include_apps_instructions = false
include_collaboration_mode_instructions = false
include_environment_context = false
include_permissions_instructions = false
project_doc_max_bytes = 0
notify = []

[features]
agent_message_board = false
agent_message_board_mcp = false
analytics_plan_history = false
apps = false
apps_early_resource_discovery = false
browser_annotation_api = false
browser_use = false
browser_use_external = false
browser_use_full_cdp_access = false
catalog_apps_instructions = false
code_mode = false
code_mode_all_tools_schema = false
code_mode_buffered_exec = false
code_mode_host = false
code_mode_host_output_truncation = false
code_mode_interrupt = false
code_mode_mcp_result_dedup = false
code_mode_only = false
code_mode_only_strict_3p_tools = false
code_mode_prewarm = false
code_mode_schema_composition = false
code_mode_tool_description_first = false
code_mode_tool_search = false
collaboration_modes = false
computer_use = false
daemon_auto_start = false
defer_image_generation = false
enable_fanout = false
enable_mcp_apps = false
exec_permission_approvals = false
hooks = false
image_generation = false
in_app_browser = false
in_app_local_automation = false
js_repl = false
js_repl_tools_only = false
mcp_refresh_reason_telemetry = false
memories = false
multi_agent_mode = false
multi_agent_v2 = false
omit_app_server_notification_media = true
omit_skill_descriptions = true
plugin_discovery_prefetch = false
plugin_hooks = false
plugin_sharing = false
plugins = false
recommended_plugins = false
remote_plugin = false
request_permissions_tool = false
request_rule = false
runtime_metrics = false
search_tool = false
send_async_message = false
shell_snapshot = false
shell_tool = false
skill_catalog_deltas = false
skill_env_var_dependency_prompt = false
skill_mcp_dependency_install = false
skill_search = false
skip_host_skill_discovery = true
standalone_web_search = false
statsig_gates = false
tool_search = false
tool_suggest = false
unified_exec = false
view_image = false
wake_on_agent_messages = false
web_search_indexed_default = false
write_stdin_approval = false

[history]
persistence = "none"

[analytics]
enabled = false

[feedback]
enabled = false

[otel]
exporter = "none"
log_agent_responses = false
log_user_prompt = false
metrics_exporter = "none"
trace_exporter = "none"

[memories]
dedicated_tools = false
generate_memories = false
use_memories = false

[agents]
enabled = false

[apps._default]
destructive_enabled = false
enabled = false
open_world_enabled = false

[plugins._default]
enabled = false

[skills]
include_instructions = false

[skills.bundled]
enabled = false

[tui]
notifications = false

[browser_use]
allow_history_access = false

[computer_use]
default_app_access = "deny"
`)
	// fazai's controller owns tool approval; scope Codex's MCP auto-approval to fazai only.
	fmt.Fprintf(&b, `
[mcp_servers.fazai]
args = ["mcp"]
command = %s
enabled = true
default_tools_approval_mode = "approve"
env = { FAZAI_SOCKET = %s, FAZAI_MCP_SESSION = %s }
omit_tools_from = ["code_mode", "deferred"]
required = true
startup_readiness = "connection"
tool_timeout_sec = %.1f
`, qExe, qSocket, qCapability, codexMCPTimeoutSec)
	return b.String(), nil
}

// writeCodexConfig creates config.toml exclusively as a private file (0600 on Linux, a
// user-only DACL on Windows) and verifies it before returning. The caller's private directory
// cleanup removes it on error. A logDir (macOS only) is written as log_dir.
func writeCodexConfig(path, logDir, mcpExe, socket, capability string) error {
	content, err := codexConfigTOML(mcpExe, socket, capability)
	if err != nil {
		return fmt.Errorf("build Codex config: %w", err)
	}
	if logDir != "" {
		qLogDir, err := tomlQuote(logDir)
		if err != nil {
			return fmt.Errorf("build Codex config: quote log folder: %w", err)
		}
		// A top-level key, so it goes before the first table.
		content = "log_dir = " + qLogDir + "\n" + content
	}
	return writeCodexConfigFile(path, content)
}
