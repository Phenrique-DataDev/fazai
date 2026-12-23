package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const (
	catalogCommandTimeout  = 10 * time.Second
	catalogHTTPTimeout     = 5 * time.Second
	catalogMaxCommandBytes = 4 << 20
	catalogMaxMetadataSize = 32 << 20
	catalogMemoryPrefix    = "fazai-catalog-"
	modelsDevAPIURL        = "https://models.dev/api.json"
	// openCodeProvenVisionModel is the exact OpenCode selection proven end-to-end for image
	// input. It is only a preference within the positive vision catalog, never a synthesized entry.
	openCodeProvenVisionModel = "opencode-go/muse-ember-1.1"
)

// openCodeMinPolicyVersion is the first release enforcing every policy action used below
// (websearch.use was added after the other actions, in v2.2.6).
var openCodeMinPolicyVersion = [3]int{2, 2, 6}

// openCodeCatalogConfig is the complete user-level configuration visible to the catalog query.
// Its denies hard-block tool permissions and stop config, plugin, skill, MCP and web-search code
// supplied through integrations or config directories from running while the provider catalog is
// assembled. integration.use and integration.connect are deliberately not denied as wildcards:
// since v2.2.3 integration.use matches every provider integration, and in v2.5 integration.connect
// filters integration.list (the source of the stored-login metadata this read-only query needs)
// even though credential.list has no connect gate; denying either would hide the user's logins.
// Full sessions and credential imports keep their own connection denies elsewhere.
const openCodeCatalogConfig = `{
  "$schema": "https://opencode.ai/config.json",
  "update": "disable",
  "policies": [
    { "action": "tool.use", "resource": "*", "effect": "deny" },
    { "action": "plugin.use", "resource": "*", "effect": "deny" },
    { "action": "skill.use", "resource": "*", "effect": "deny" },
    { "action": "mcp.use", "resource": "*", "effect": "deny" },
    { "action": "websearch.use", "resource": "*", "effect": "deny" }
  ]
}
`

type catalogHTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type catalogProcessFunc func(context.Context, tools.Cmd) (tools.CmdResult, error)

// catalogDeps keeps every external effect injectable so tests use fake executables and an
// in-process HTTP server: the real CLIs are never run in unit tests.
type catalogDeps struct {
	codexExe    string
	opencodeExe string
	env         []string
	httpDoer    catalogHTTPDoer
	metadataURL string
	runProcess  catalogProcessFunc

	commandTimeout time.Duration
	httpTimeout    time.Duration
	maxCommand     int
	maxMetadata    int64
}

func defaultCatalogDeps() catalogDeps {
	return catalogDeps{
		httpDoer:       &http.Client{Timeout: catalogHTTPTimeout},
		metadataURL:    modelsDevAPIURL,
		commandTimeout: catalogCommandTimeout,
		httpTimeout:    catalogHTTPTimeout,
		maxCommand:     catalogMaxCommandBytes,
		maxMetadata:    catalogMaxMetadataSize,
		runProcess:     tools.RunProcess,
	}
}

func (d catalogDeps) withDefaults() catalogDeps {
	if d.runProcess == nil {
		d.runProcess = tools.RunProcess
	}
	if d.httpDoer == nil {
		d.httpDoer = &http.Client{Timeout: catalogHTTPTimeout}
	}
	if d.metadataURL == "" {
		d.metadataURL = modelsDevAPIURL
	}
	if d.commandTimeout <= 0 {
		d.commandTimeout = catalogCommandTimeout
	}
	if d.httpTimeout <= 0 {
		d.httpTimeout = catalogHTTPTimeout
	}
	if d.maxCommand <= 0 {
		d.maxCommand = catalogMaxCommandBytes
	}
	if d.maxMetadata <= 0 {
		d.maxMetadata = catalogMaxMetadataSize
	}
	return d
}

func (d catalogDeps) baseEnv() []string {
	if d.env != nil {
		return d.env
	}
	return os.Environ()
}

// ListModels returns the models positively known to accept image input.
//
// The catalogs are deliberately partial evidence, not entitlement checks. Claude has no model
// listing command, so only its documented portable aliases are known and no alias is marked as
// the default. Codex --bundled is the catalog compiled into the CLI, not the caller's account
// catalog. Absence from either list therefore must not be treated by stale-model fallback as
// proof that a user-selected model is invalid. OpenCode's plain `models` output is authoritative
// for the provider/model IDs available to this installation but carries no capabilities, so each
// ID is admitted only when fresh models.dev metadata positively verifies image input.
//
// OpenCode has no one-shot native model.list API suitable here: a cold standalone server can
// answer before its catalog loads, and querying it still starts that server. Instead `models
// --standalone` runs with HOME, config, cache, state, runtime and temp locations in a private
// directory, project configuration disabled, and the minimal fazai config as its only user
// config. Stored CLI logins are consulted by naming the user's existing database through
// OPENCODE_DB; no turn or model request runs, and everything else OpenCode writes stays under
// the private data/state/cache/runtime directories. Providers defined only by user global
// config or plugins are intentionally absent rather than executed.
func ListModels(ctx context.Context, kind core.AgentKind) ([]core.ModelInfo, error) {
	if NormalizeKind(kind) == core.AgentOpenCode {
		if err := OpenCodeUnsupported(); err != nil {
			return nil, err
		}
	}
	return listModels(ctx, kind, defaultCatalogDeps())
}

func listModels(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
	deps = deps.withDefaults()
	switch NormalizeKind(kind) {
	case core.AgentClaude:
		return claudeModelAliases(), nil
	case core.AgentCodex:
		return listCodexModels(ctx, deps)
	case core.AgentOpenCode:
		return listOpenCodeModels(ctx, deps)
	default:
		return nil, fmt.Errorf("unknown agent kind %q", sanitizeDiag(string(kind)))
	}
}

// claudeModelAliases is the complete alias set exposed by Claude Code 2.1.x. Claude does not
// report which alias is its default, so Default is false everywhere rather than guessed.
func claudeModelAliases() []core.ModelInfo {
	return []core.ModelInfo{
		{ID: "opus", Name: "Opus"},
		{ID: "sonnet", Name: "Sonnet"},
		{ID: "haiku", Name: "Haiku"},
		{ID: "fable", Name: "Fable"},
	}
}

// privateSubdirs creates each named 0700 memory-backed subdirectory under priv.
func privateSubdirs(priv *privateDir, names ...string) (map[string]string, error) {
	out := make(map[string]string, len(names))
	for _, name := range names {
		dir, err := priv.mkdir(name)
		if err != nil {
			return nil, err
		}
		out[name] = dir
	}
	return out, nil
}

func listCodexModels(ctx context.Context, deps catalogDeps) (_ []core.ModelInfo, retErr error) {
	base := deps.baseEnv()
	argv, err := ResolveCodexCommand(deps.codexExe, base)
	if err != nil {
		return nil, fmt.Errorf("codex model catalog: %w", err)
	}
	priv, err := newPrivateDir(base, catalogMemoryPrefix)
	if err != nil {
		return nil, fmt.Errorf("codex model catalog: %w", err)
	}
	defer removeCatalogDir(priv, "codex", &retErr)

	// A scratch HOME and CODEX_HOME keep user config, hooks, plugins and credentials out of a
	// bundled-catalog query. Codex requires the directory to exist. The bundled answer is not
	// account-specific. The cwd starts empty so no project instruction or config is discovered.
	dirs, err := privateSubdirs(priv, "cwd", "home", "config", "data", "state", "cache", "runtime", "tmp", "codex")
	if err != nil {
		return nil, fmt.Errorf("codex model catalog: %w", err)
	}
	env := codexChildEnv(base, codexDirs{
		home:      dirs["home"],
		config:    dirs["config"],
		data:      dirs["data"],
		state:     dirs["state"],
		cache:     dirs["cache"],
		runtime:   dirs["runtime"],
		tmp:       dirs["tmp"],
		codexHome: dirs["codex"],
	})
	env = append(env, "CODEX_SQLITE_HOME="+dirs["codex"], "NO_COLOR=1")
	out, err := runCatalogProgram(ctx, deps, "codex", argv[0], catalogArgs(argv, "debug", "models", "--bundled"), env, dirs["cwd"], true)
	if err != nil {
		return nil, err
	}
	models, err := parseCodexCatalog(out)
	if err != nil {
		return nil, fmt.Errorf("parse codex model catalog: %w", err)
	}
	return models, nil
}

// catalogArgs returns the resolved prefix's fixed leading arguments (a Windows shim's script)
// followed by args, in a fresh slice.
func catalogArgs(prefix []string, args ...string) []string {
	out := append([]string(nil), prefix[1:]...)
	return append(out, args...)
}

// removeCatalogDir removes a catalog query's private tree and reports a failure in *errp rather
// than dropping it: a tree left behind must be visible to the caller, which then ignores the
// models returned with the error.
func removeCatalogDir(priv *privateDir, cli string, errp *error) {
	if err := priv.remove(); err != nil {
		*errp = errors.Join(*errp, fmt.Errorf("%s model catalog: %w", cli, err))
	}
}

func listOpenCodeModels(ctx context.Context, deps catalogDeps) (_ []core.ModelInfo, retErr error) {
	base := deps.baseEnv()
	argv, err := resolveAgentCommand(deps.opencodeExe, "opencode", base)
	if err != nil {
		return nil, fmt.Errorf("opencode model catalog: %w", err)
	}
	exe := argv[0]
	priv, err := newPrivateDir(base, catalogMemoryPrefix)
	if err != nil {
		return nil, fmt.Errorf("opencode model catalog: %w", err)
	}
	defer removeCatalogDir(priv, "opencode", &retErr)

	env, cwd, err := prepareOpenCodeIsolation(base, priv)
	if err != nil {
		return nil, fmt.Errorf("opencode model catalog: %w", err)
	}
	versionOut, err := runCatalogProgram(ctx, deps, "opencode", exe, catalogArgs(argv, "--version"), env, cwd, false)
	if err != nil {
		return nil, fmt.Errorf("check opencode version for model catalog: %w", err)
	}
	version, ok := parseOpenCodeVersion(versionOut)
	if !ok || !openCodeVersionAtLeast(version, openCodeMinPolicyVersion) {
		return nil, fmt.Errorf("opencode model catalog requires OpenCode v%d.%d.%d or newer", openCodeMinPolicyVersion[0], openCodeMinPolicyVersion[1], openCodeMinPolicyVersion[2])
	}
	out, err := runCatalogProgram(ctx, deps, "opencode", exe, catalogArgs(argv, "models", "--standalone", "--log-level", "none"), env, cwd, false)
	if err != nil {
		return nil, err
	}
	ids, err := parseOpenCodeIDs(out)
	if err != nil {
		return nil, fmt.Errorf("parse opencode model list: %w", err)
	}
	metadata, err := fetchOpenCodeMetadata(ctx, deps)
	if err != nil {
		return nil, err
	}
	return orderedOpenCodeVisionModels(intersectOpenCodeModels(ids, metadata)), nil
}

// prepareOpenCodeIsolation builds the only configuration and state tree the query may see:
// HOME, config, data, cache, state, runtime and temp all live in the private memory-backed
// root, the cwd is a separate empty directory, and both V2 project-config switches are off. The
// only explicit config file is the private minimal one. The single exception to private data is
// the stored-login database: when the user's existing OpenCode SQLite login database is present,
// OPENCODE_DB names its absolute path so the CLI can read stored logins (no turn or model request
// runs), while logs and newly created files go to the private data directory. If no such database
// exists the CLI uses the private default path.
func prepareOpenCodeIsolation(base []string, priv *privateDir) (env []string, cwd string, err error) {
	dirs, err := privateSubdirs(priv, "cwd", "home", "config-home", "config", "data-home", "cache-home", "state-home", "runtime", "tmp")
	if err != nil {
		return nil, "", err
	}
	configFile := filepath.Join(dirs["config"], "opencode.json")
	if err := os.WriteFile(configFile, []byte(openCodeCatalogConfig), 0o600); err != nil {
		return nil, "", fmt.Errorf("write isolated OpenCode config: %w", err)
	}
	dbPath, err := openCodeCatalogDB(base, dirs["data-home"])
	if err != nil {
		return nil, "", err
	}
	overrides := map[string]string{
		"HOME":                            dirs["home"],
		"XDG_CONFIG_HOME":                 dirs["config-home"],
		"XDG_DATA_HOME":                   dirs["data-home"],
		"XDG_CACHE_HOME":                  dirs["cache-home"],
		"XDG_STATE_HOME":                  dirs["state-home"],
		"XDG_RUNTIME_DIR":                 dirs["runtime"],
		"TMPDIR":                          dirs["tmp"],
		"OPENCODE_CONFIG_DIR":             dirs["config"],
		"OPENCODE_CONFIG":                 configFile,
		"OPENCODE_DB":                     dbPath,
		"OPENCODE_DISABLE_PROJECT_CONFIG": "1",
		"OPENCODE_CONFIG_PROJECT_DISABLE": "1",
		"OPENCODE_DISABLE_CLAUDE_CODE":    "1",
		"OPENCODE_DISABLE_AUTOUPDATE":     "1",
		"NO_COLOR":                        "1",
	}
	return catalogEnv(base, overrides), dirs["cwd"], nil
}

// openCodeCatalogDB picks OPENCODE_DB for the catalog query. A present source database is used by
// absolute path; a missing source or ":memory:" falls back to the private data directory. Access
// errors and non-regular paths are reported instead of silently hiding the user's login.
func openCodeCatalogDB(base []string, privateDataHome string) (string, error) {
	privateDB := filepath.Join(privateDataHome, "opencode", "opencode.db")
	source := openCodeSourceDB(base)
	if source == "" || source == ":memory:" {
		return privateDB, nil
	}
	abs, err := filepath.Abs(source)
	if err != nil {
		return "", fmt.Errorf("resolve OpenCode login database: %w", err)
	}
	info, statErr := os.Stat(abs)
	switch {
	case statErr == nil:
		if !info.Mode().IsRegular() {
			return "", errors.New("OpenCode login database path is not a regular file")
		}
		return abs, nil
	case errors.Is(statErr, os.ErrNotExist):
		return privateDB, nil
	default:
		return "", fmt.Errorf("cannot access OpenCode login database: %w", statErr)
	}
}

// openCodeSourceDB derives the source OpenCode V2 login database path from the unsanitized base
// environment: OPENCODE_DB (absolute, ":memory:", or relative to the data directory), then
// XDG_DATA_HOME, then <home>/.local/share (HOME, or USERPROFILE on Windows). This is the same resolution the CLI uses for its usual
// opencode.db.
func openCodeSourceDB(base []string) string {
	dataDir := envValue(base, "XDG_DATA_HOME")
	home := envValue(base, userHomeVar)
	if dataDir == "" {
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return ""
		}
		dataDir = filepath.Join(home, ".local", "share")
	}
	dataDir = filepath.Join(dataDir, "opencode")
	var p string
	if db := envValue(base, "OPENCODE_DB"); db != "" {
		if db == ":memory:" || filepath.IsAbs(db) {
			return db
		}
		p = filepath.Join(dataDir, db)
	} else {
		p = filepath.Join(dataDir, "opencode.db")
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func parseOpenCodeVersion(data []byte) (version [3]int, ok bool) {
	for _, field := range strings.Fields(string(data)) {
		field = strings.TrimPrefix(field, "v")
		parts := strings.Split(field, ".")
		if len(parts) != 3 {
			continue
		}
		valid := true
		for i, part := range parts {
			if part == "" {
				valid = false
				break
			}
			for j := 0; j < len(part); j++ {
				if part[j] < '0' || part[j] > '9' {
					valid = false
					break
				}
			}
			if !valid {
				break
			}
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 {
				valid = false
				break
			}
			version[i] = n
		}
		if valid {
			return version, true
		}
	}
	return [3]int{}, false
}

func openCodeVersionAtLeast(version, minimum [3]int) bool {
	for i := range version {
		if version[i] != minimum[i] {
			return version[i] > minimum[i]
		}
	}
	return true
}

// catalogEnv starts from the session allowlist (so provider API keys and overrides are absent),
// removes Claude-only credentials and controls that other agent CLIs do not need, and adds only
// fazai-controlled isolation variables.
func catalogEnv(base []string, overrides map[string]string) []string {
	kept := newEnvSet(sanitizedEnv(base), func(k string) bool {
		for _, drop := range []string{"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER"} {
			if envKeyEqual(k, drop) {
				return false
			}
		}
		return true
	})
	for k, v := range overrides {
		kept.set(k, v)
	}
	// On Windows the profile variables follow the private HOME, XDG config/data and TMPDIR the
	// caller chose, so no CLI falls back to the user's real profile. A no-op on Linux.
	home, roaming, local, tmp := overrides["HOME"], overrides["XDG_CONFIG_HOME"], overrides["XDG_DATA_HOME"], overrides["TMPDIR"]
	if home != "" && roaming != "" && local != "" && tmp != "" {
		kept.setProfileDirs(home, roaming, local, tmp)
	}
	return kept.list()
}

// runCatalogProgram runs one short metadata command through the reviewed shared process
// supervisor: its own process group is killed on cancellation and reaped after natural exit,
// output is bounded, and the returned error keeps both the context cause and any GroupKillError
// inspectable by callers.
func runCatalogProgram(ctx context.Context, deps catalogDeps, cli, exe string, args, env []string, dir string, includeStderr bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s model catalog: %w", cli, err)
	}
	cctx, cancel := context.WithTimeout(ctx, deps.commandTimeout)
	defer cancel()

	argv := append([]string{exe}, args...)
	res, err := deps.runProcess(cctx, tools.Cmd{
		Argv:      argv,
		Env:       env,
		Dir:       dir,
		MaxOutput: deps.maxCommand,
		Lifetime:  tools.ReapGroup,
	})
	if err != nil {
		if ctx.Err() == nil && cctx.Err() != nil {
			return nil, fmt.Errorf("%s model catalog timed out: %w", cli, err)
		}
		return nil, fmt.Errorf("%s model catalog: %w", cli, err)
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 {
		return nil, fmt.Errorf("%s model catalog output is incomplete or too large", cli)
	}
	if res.ExitCode != 0 {
		if includeStderr {
			if detail := sanitizeDiag(string(res.Stderr), secretValues(env)...); detail != "" {
				return nil, fmt.Errorf("%s model catalog failed: %s", cli, detail)
			}
		}
		return nil, fmt.Errorf("%s model catalog failed: exit status %d", cli, res.ExitCode)
	}
	return res.Stdout, nil
}

func decodeCatalogJSON(data []byte, v any) error {
	// json.Unmarshal validates the complete input as one JSON value without decoding trailing
	// data into interface{}, so malformed credential bytes cannot be copied there as secrets.
	return json.Unmarshal(data, v)
}

type codexCatalog struct {
	Models *[]codexCatalogEntry `json:"models"`
}

type codexCatalogEntry struct {
	Slug            string   `json:"slug"`
	DisplayName     string   `json:"display_name"`
	Visibility      string   `json:"visibility"`
	Priority        int      `json:"priority"`
	InputModalities []string `json:"input_modalities"`
	Default         bool     `json:"default"`
	IsDefault       bool     `json:"is_default"`
}

func (e codexCatalogEntry) explicitDefault() bool { return e.Default || e.IsDefault }

// parseCodexCatalog keeps picker-visible entries with explicit image input. Priority only
// preserves the catalog's picker order; it is never used to infer a default.
func parseCodexCatalog(data []byte) ([]core.ModelInfo, error) {
	var catalog codexCatalog
	if err := decodeCatalogJSON(data, &catalog); err != nil {
		return nil, err
	}
	if catalog.Models == nil {
		return nil, errors.New("missing or null models array")
	}
	entries := append([]codexCatalogEntry(nil), (*catalog.Models)...)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })

	seen := map[string]bool{}
	defaultSeen := false
	out := make([]core.ModelInfo, 0, len(entries))
	for _, e := range entries {
		if e.Visibility != "list" || !hasImageInput(e.InputModalities) || !validToken(e.Slug) || seen[e.Slug] {
			continue
		}
		seen[e.Slug] = true
		name := sanitizeDiag(e.DisplayName)
		if name == "" {
			name = e.Slug
		}
		def := e.explicitDefault() && !defaultSeen
		defaultSeen = defaultSeen || def
		out = append(out, core.ModelInfo{ID: e.Slug, Name: name, Default: def})
	}
	return out, nil
}

type openCodeID struct {
	provider string
	model    string
	full     string
}

func parseOpenCodeIDs(data []byte) ([]openCodeID, error) {
	var lines []string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		provider, model, ok := strings.Cut(line, "/")
		if !ok || provider == "" || model == "" || !validToken(line) || strings.ContainsAny(line, " \t\r") {
			return nil, errors.New("list is not provider/model lines")
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	ids := make([]openCodeID, 0, len(lines))
	last := ""
	for _, line := range lines {
		if line == last {
			continue
		}
		last = line
		provider, model, _ := strings.Cut(line, "/")
		ids = append(ids, openCodeID{provider: provider, model: model, full: line})
	}
	return ids, nil
}

type openCodeProviderMetadata struct {
	Models map[string]openCodeModelMetadata `json:"models"`
}

type openCodeModelMetadata struct {
	Name         string              `json:"name"`
	Attachment   bool                `json:"attachment"`
	Modalities   *openCodeModalities `json:"modalities"`
	Capabilities json.RawMessage     `json:"capabilities"`
}

type openCodeModalities struct {
	Input []string `json:"input"`
}

func openCodeMetadataUnavailable(reason string) error {
	return fmt.Errorf("opencode model metadata unavailable (image-capable models cannot be verified): %s", reason)
}

func openCodeMetadataTimedOut(err error) error {
	return fmt.Errorf("opencode model metadata unavailable (image-capable models cannot be verified): request timed out: %w", err)
}

func openCodeMetadataContextError(parent, child context.Context) error {
	if err := parent.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return openCodeMetadataTimedOut(err)
		}
		return fmt.Errorf("opencode model metadata unavailable (image-capable models cannot be verified): request canceled: %w", err)
	}
	if err := child.Err(); err != nil {
		return openCodeMetadataTimedOut(err)
	}
	return nil
}

func fetchOpenCodeMetadata(ctx context.Context, deps catalogDeps) (map[string]openCodeProviderMetadata, error) {
	cctx, cancel := context.WithTimeout(ctx, deps.httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, deps.metadataURL, nil)
	if err != nil {
		return nil, fmt.Errorf("prepare opencode metadata request: %w", err)
	}
	// No cookies, authentication or user data are sent. The public catalog is the only input.
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "fazai")
	resp, err := deps.httpDoer.Do(req)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, openCodeMetadataTimedOut(context.DeadlineExceeded)
		}
		return nil, openCodeMetadataUnavailable("network request failed")
	}
	if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
		return nil, ctxErr
	}
	if resp == nil {
		return nil, openCodeMetadataUnavailable("network response was empty")
	}
	if resp.Body == nil {
		return nil, openCodeMetadataUnavailable("network response had no body")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, openCodeMetadataUnavailable(fmt.Sprintf("response status %d", resp.StatusCode))
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, deps.maxMetadata+1))
	if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
		return nil, ctxErr
	}
	if readErr != nil {
		if errors.Is(readErr, context.DeadlineExceeded) {
			return nil, openCodeMetadataTimedOut(context.DeadlineExceeded)
		}
		return nil, openCodeMetadataUnavailable("response could not be read")
	}
	if int64(len(body)) > deps.maxMetadata {
		return nil, openCodeMetadataUnavailable("response is too large")
	}
	var metadata map[string]openCodeProviderMetadata
	decodeErr := decodeCatalogJSON(body, &metadata)
	if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
		return nil, ctxErr
	}
	if decodeErr != nil {
		// Never quote the body: it is large upstream data and may contain long encoded values.
		return nil, openCodeMetadataUnavailable("response is not valid metadata")
	}
	if len(metadata) == 0 {
		return nil, openCodeMetadataUnavailable("response is missing or empty")
	}
	return metadata, nil
}

// orderedOpenCodeVisionModels is the single default ordering shared by the picker catalog and
// OpenCode launch selection. The proven Muse model leads only when the positive catalog already
// contains it; every other entry keeps its catalog order. The first resulting entry is fazai's
// default, and all other Default metadata is cleared so exactly one entry is marked.
func orderedOpenCodeVisionModels(models []core.ModelInfo) []core.ModelInfo {
	out := append([]core.ModelInfo(nil), models...)
	preferred := -1
	for i, model := range out {
		if model.ID == openCodeProvenVisionModel {
			preferred = i
			break
		}
	}
	if preferred > 0 {
		copy(out[1:preferred+1], out[:preferred])
		out[0] = models[preferred]
	}
	for i := range out {
		out[i].Default = i == 0
	}
	return out
}

func intersectOpenCodeModels(ids []openCodeID, metadata map[string]openCodeProviderMetadata) []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(ids))
	for _, id := range ids {
		provider, ok := metadata[id.provider]
		if !ok {
			continue
		}
		model, ok := provider.Models[id.model]
		if !ok || !openCodeModelHasImageInput(model) {
			continue
		}
		name := sanitizeDiag(model.Name)
		if name == "" {
			name = id.model
		}
		out = append(out, core.ModelInfo{ID: id.full, Name: name})
	}
	return out
}

// openCodeModelHasImageInput requires positive metadata. Explicit input evidence is decisive:
// text-only modalities or capabilities override attachment=true, because attachment is ambiguous
// in older models.dev data. If no input modality/capability evidence exists at all, attachment is
// the positive signal required by the phase contract.
func openCodeModelHasImageInput(m openCodeModelMetadata) bool {
	positive := false
	if m.Modalities != nil && m.Modalities.Input != nil {
		if !hasImageInput(m.Modalities.Input) {
			return false
		}
		positive = true
	}
	if capPositive, present := openCodeCapabilityImage(m.Capabilities); present {
		if !capPositive {
			return false
		}
		positive = true
	}
	if positive {
		return true
	}
	return m.Attachment
}

func openCodeCapabilityImage(raw json.RawMessage) (positive, present bool) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return false, false
	}
	var capabilities struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(raw, &capabilities) != nil {
		// A present but malformed capabilities value is negative evidence, not absent evidence:
		// attachment=true is too ambiguous to override it.
		return false, true
	}
	input := bytes.TrimSpace(capabilities.Input)
	if len(input) == 0 || bytes.Equal(input, []byte("null")) {
		return false, false
	}
	switch input[0] {
	case '[':
		var values []string
		if json.Unmarshal(input, &values) != nil {
			return false, true
		}
		return hasImageInput(values), true
	case '{':
		var values map[string]bool
		if json.Unmarshal(input, &values) != nil {
			return false, true
		}
		image, ok := values["image"]
		return ok && image, true
	default:
		return false, true
	}
}

func hasImageInput(values []string) bool {
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "image" || strings.HasPrefix(value, "image/") {
			return true
		}
	}
	return false
}
