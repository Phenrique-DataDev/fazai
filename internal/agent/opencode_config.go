package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const (
	openCodeAuthCommandTimeout   = 15 * time.Second
	openCodeAuthMaxBytes         = 1 << 20
	openCodeMCPStartupMS         = 10000
	openCodeMCPCatalogMS         = 10000
	openCodeMCPExecutionMS       = 600000
	openCodeGoProviderID         = "opencode-go"
	openCodeConsoleIntegrationID = "opencode"
)

var (
	openCodeStableVersionOutput = regexp.MustCompile(`^(opencode[[:space:]]+)?v?[0-9]+\.[0-9]+\.[0-9]+$`)
	openCodeProviderID          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// openCodeLaunchSpec is the isolated process launch prepared for OpenCode's ACP endpoint. The
// ACP transport owns starting and reaping the process; cleanup removes the private tmpfs tree,
// including the copied session login database, so a saved OpenCode session cannot outlive it.
type openCodeLaunchSpec struct {
	exe     string
	args    []string
	env     []string
	cwd     string
	model   string
	effort  string
	cleanup func() error
}

type openCodeProcessFunc func(context.Context, tools.Cmd) (tools.CmdResult, error)

// openCodeCatalogResolver has listModels' exact shape. Production passes listModels itself;
// package tests inject an in-memory answer while still exercising the launch selection rules.
type openCodeCatalogResolver func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error)

// prepareOpenCodeLaunch prepares OpenCode's isolated configuration, login copy and memory-backed
// directory tree. It synchronously resolves the positive vision catalog before credentials are
// copied, then runs only short CLI metadata/auth commands while preparing; the returned spec is
// for `opencode acp` and no ACP server is started here. Stored credentials are exported from the
// user's SQLite login database and imported into a private tmpfs database over bounded in-memory
// pipes. Environment credentials are never consulted or copied.
func prepareOpenCodeLaunch(ctx context.Context, opts Options) (*openCodeLaunchSpec, error) {
	return prepareOpenCodeLaunchWithProcess(ctx, opts, tools.RunProcess)
}

func prepareOpenCodeLaunchWithProcess(ctx context.Context, opts Options, run openCodeProcessFunc) (*openCodeLaunchSpec, error) {
	return prepareOpenCodeLaunchWithCatalog(ctx, opts, run, listModels)
}

func prepareOpenCodeLaunchWithCatalog(ctx context.Context, opts Options, run openCodeProcessFunc, catalog openCodeCatalogResolver) (spec *openCodeLaunchSpec, retErr error) {
	kind := NormalizeKind(opts.Kind)
	if kind != core.AgentOpenCode {
		return nil, fmt.Errorf("agent: %s isn't supported by the OpenCode backend", kind)
	}
	if err := OpenCodeUnsupported(); err != nil {
		return nil, err
	}
	// Invalid model shapes are a positively unusable selection, not an auth/process failure.
	// They are rejected before any catalog query, private state or child process exists.
	if opts.Model != "" {
		if !validToken(opts.Model) {
			return nil, &ModelUnavailableError{Model: opts.Model, Err: errors.New("agent: invalid OpenCode model reference")}
		}
		if _, _, err := openCodeModelReference(opts.Model); err != nil {
			return nil, &ModelUnavailableError{Model: opts.Model, Err: err}
		}
	}
	if opts.OpenCodeFallbackFrom != "" && opts.Model != "" {
		return nil, fmt.Errorf("agent: OpenCodeFallbackFrom requires an empty model selection")
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if run == nil {
		return nil, fmt.Errorf("agent: no OpenCode process runner")
	}
	if catalog == nil {
		return nil, fmt.Errorf("agent: no OpenCode model catalog resolver")
	}

	baseEnv := opts.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	baseEnv = append([]string{}, baseEnv...)

	// Resolve executables before any private working directory exists, so a relative executable
	// or PATH lookup can never change meaning once the child has a new cwd. opencodeCmd is the
	// complete command prefix: on Linux just the absolute executable; on Windows an absolute .exe,
	// or for an npm .cmd shim node.exe plus its script (never cmd.exe), found in the base
	// environment's PATH rather than the daemon's.
	opencodeCmd, err := resolveAgentCommand(opts.Executable, "opencode", baseEnv)
	if err != nil {
		return nil, openCodeResolveError(err)
	}
	if len(opencodeCmd) == 0 {
		return nil, fmt.Errorf("agent: OpenCode executable did not resolve")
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

	// The launch catalog is the same bounded positive-vision ListModels query used by the
	// picker, with this launch's already resolved executable and unsanitized base environment.
	// Selection happens before the session credential database is located, copied or imported:
	// a catalog with no vision model causes no auth import at all.
	catalogModels, err := catalog(ctx, core.AgentOpenCode, catalogDeps{opencodeExe: openCodeCatalogExecutable(opts.Executable, opencodeCmd), env: baseEnv})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selection, err := selectOpenCodeLaunchModel(opts.Model, opts.OpenCodeFallbackFrom, catalogModels)
	if err != nil {
		return nil, err
	}

	sourceDB, err := openCodeSessionSourceDB(baseEnv)
	if err != nil {
		return nil, err
	}
	// Unlike one-shot metadata probes, a session receives copied credentials, so its root comes
	// only from the platform's session location (see openCodeSessionPrivateDir).
	priv, err := openCodeSessionPrivateDir(baseEnv)
	if err != nil {
		return nil, err
	}
	// Lock the session root before any config write or auth command. Stale cleanup only removes
	// unlocked marked roots, so the held lock protects preparation and the copied login database
	// until cleanup runs after the child is gone.
	releaseLock, err := lockOpenCodeSession(priv)
	if err != nil {
		if removeErr := priv.remove(); removeErr != nil {
			return nil, errors.Join(err, fmt.Errorf("clean up OpenCode private session: %w", removeErr))
		}
		return nil, err
	}
	cleanup := openCodeSessionCleanup(priv, releaseLock)
	success := false
	defer func() {
		if !success {
			if err := cleanup(); err != nil {
				retErr = joinModelRetryCleanupError(retErr, fmt.Errorf("clean up OpenCode private session: %w", err))
			}
		}
	}()

	dirs, err := privateSubdirs(priv,
		"cwd", "home", "config-home", "config", "auth-read-config", "auth-import-config", "data-home", "cache-home", "state-home", "runtime", "tmp",
	)
	if err != nil {
		return nil, err
	}

	// The working directory must start empty: no project instructions, skills or files from the
	// user's tree can be discovered from it. This also avoids V2 project-config discovery bugs.
	entries, err := os.ReadDir(dirs["cwd"])
	if err != nil {
		return nil, fmt.Errorf("verify OpenCode working directory: %w", err)
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("agent: OpenCode working directory is not empty")
	}

	sessionConfigPath := filepath.Join(dirs["config"], "opencode.json")
	// Auth commands use separate global config directories containing no fazai MCP server. Read-only
	// metadata commands use a config without any integration.connect statement because v2.5 filters
	// denied integrations from integration.list. The write-capable import config is created only
	// after credential scoping, with literal connect exceptions for exactly the exported integrations.
	readConfigPath := filepath.Join(dirs["auth-read-config"], "opencode.json")
	readConfig := openCodeAuthReadConfig()
	if err := writeOpenCodeConfig(readConfigPath, readConfig); err != nil {
		return nil, err
	}
	importConfigPath := filepath.Join(dirs["auth-import-config"], "opencode.json")

	privateDB := filepath.Join(dirs["data-home"], "opencode", "opencode.db")
	exportEnv := catalogEnv(baseEnv, openCodeEnvOverrides(dirs, dirs["auth-read-config"], readConfigPath, sourceDB))
	readPrivateEnv := catalogEnv(baseEnv, openCodeEnvOverrides(dirs, dirs["auth-read-config"], readConfigPath, privateDB))
	importEnv := catalogEnv(baseEnv, openCodeEnvOverrides(dirs, dirs["auth-import-config"], importConfigPath, privateDB))
	sessionEnv := catalogEnv(baseEnv, openCodeEnvOverrides(dirs, dirs["config"], sessionConfigPath, privateDB))
	if err := prepareOpenCodePrivateDB(privateDB); err != nil {
		return nil, err
	}

	// Even the version probe is confined to the private database. The source login database is
	// opened only for the credential export below, never for conversation or unrelated metadata.
	versionOut, err := runOpenCodeCommand(ctx, run, opencodeCmd, []string{"--version"}, readPrivateEnv, dirs["cwd"], nil, "version check")
	if err != nil {
		return nil, err
	}
	stable := openCodeStableVersionOutput.Match(bytes.TrimSpace(versionOut))
	version, parsed := parseOpenCodeVersion(versionOut)
	zeroBytes(versionOut)
	if !stable || !parsed {
		return nil, fmt.Errorf("agent: OpenCode version isn't supported")
	}
	if !openCodeVersionAtLeast(version, openCodeMinPolicyVersion) {
		return nil, fmt.Errorf("agent: OpenCode v%d.%d.%d or newer is required", openCodeMinPolicyVersion[0], openCodeMinPolicyVersion[1], openCodeMinPolicyVersion[2])
	}

	prepareImport := func(credentials []openCodeScopedCredential) error {
		importConfig, err := openCodeAuthImportConfig(credentials)
		if err != nil {
			return err
		}
		return writeOpenCodeConfig(importConfigPath, importConfig)
	}
	seedResult, err := seedOpenCodeAuth(ctx, run, opencodeCmd, exportEnv, importEnv, readPrivateEnv, dirs["cwd"], selection.provider, prepareImport)
	if err != nil {
		if seedResult.exportStage {
			return nil, openCodeMissingProviderError(ctx, run, opencodeCmd, exportEnv, dirs["cwd"], selection.provider, opts.Model, seedResult, err)
		}
		return nil, err
	}
	if err := verifyOpenCodePrivateDB(privateDB); err != nil {
		return nil, err
	}
	// The session config is written only after credential resolution: provider.use keeps the selected
	// provider while integration.use names the integration that actually supplies its credential.
	sessionConfig, err := openCodeSessionConfig(mcpExe, dirs["cwd"], opts.Socket, opts.SessionCapability, selection.provider, seedResult.integrationID, selection.base, systemPromptWithSuffix(opts.PromptSuffix))
	if err != nil {
		return nil, err
	}
	if err := writeOpenCodeConfig(sessionConfigPath, sessionConfig); err != nil {
		return nil, err
	}

	success = true
	return &openCodeLaunchSpec{
		// A Windows shim's fixed leading arguments (its script) go before acp, so the process
		// layer starts exactly the program this preparation ran; on Linux the prefix is the
		// executable alone and the argv is unchanged.
		exe:     opencodeCmd[0],
		args:    catalogArgs(opencodeCmd, "acp", "--log-level", "none"),
		env:     sessionEnv,
		cwd:     dirs["cwd"],
		model:   selection.full,
		effort:  string(opts.Effort),
		cleanup: cleanup,
	}, nil
}

// openCodeSessionSourceDB locates the user's existing V2 credential database. Unlike the catalog
// probe there is no private fallback: a missing or in-memory source means there is no stored login
// authorized for the session.
func openCodeSessionSourceDB(base []string) (string, error) {
	source := openCodeSourceDB(base)
	if source == "" || source == ":memory:" {
		return "", fmt.Errorf("agent: OpenCode isn't logged in: run opencode auth login")
	}
	abs, err := filepath.Abs(source)
	if err != nil {
		return "", fmt.Errorf("resolve OpenCode login database: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("agent: OpenCode isn't logged in: run opencode auth login")
		}
		return "", fmt.Errorf("agent: cannot access OpenCode login database: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("agent: OpenCode login database is not a regular file")
	}
	return abs, nil
}

const openCodeNoVisionModelMessage = "No OpenCode model with image input is available"

type openCodeLaunchModelSelection struct {
	full     string
	provider string
	base     string
}

func openCodeNoVisionModelError() error {
	return errors.New(openCodeNoVisionModelMessage)
}

func openCodeCatalogModelReference(id string) (provider, base string, err error) {
	if !validToken(id) {
		return "", "", errors.New("agent: OpenCode model catalog returned an invalid model")
	}
	provider, base, err = openCodeModelReference(id)
	if err != nil || base != id {
		return "", "", errors.New("agent: OpenCode model catalog returned an invalid model")
	}
	return provider, base, nil
}

// selectOpenCodeLaunchModel chooses the actual model before any credential import or ACP process.
// An explicit request is accepted only when its base (without #variant) is positively present in
// the vision catalog. An empty request uses the shared catalog default order; the controller's
// fallback marker excludes the complete rejected base, never just one variant.
func selectOpenCodeLaunchModel(requested, fallbackFrom string, catalog []core.ModelInfo) (openCodeLaunchModelSelection, error) {
	rejectedBase := ""
	if fallbackFrom != "" {
		if requested != "" {
			return openCodeLaunchModelSelection{}, fmt.Errorf("agent: OpenCodeFallbackFrom requires an empty model selection")
		}
		// The fallback marker is the original rejected reference, and malformed originals are
		// precisely why some fallbacks exist. Such a reference cannot equal a valid catalog base,
		// so it excludes nothing rather than disabling the safe fallback path.
		if validToken(fallbackFrom) {
			if _, base, err := openCodeModelReference(fallbackFrom); err == nil {
				rejectedBase = base
			}
		}
	}

	models := orderedOpenCodeVisionModels(catalog)
	if len(models) == 0 {
		return openCodeLaunchModelSelection{}, openCodeNoVisionModelError()
	}
	if requested != "" {
		if !validToken(requested) {
			return openCodeLaunchModelSelection{}, &ModelUnavailableError{Model: requested, Err: errors.New("agent: invalid OpenCode model reference")}
		}
		provider, base, err := openCodeModelReference(requested)
		if err != nil {
			return openCodeLaunchModelSelection{}, &ModelUnavailableError{Model: requested, Err: err}
		}
		for _, info := range models {
			if info.ID != base {
				continue
			}
			return openCodeLaunchModelSelection{full: requested, provider: provider, base: base}, nil
		}
		return openCodeLaunchModelSelection{}, &ModelUnavailableError{Model: requested, Err: errors.New("agent: OpenCode model is not in the image-capable catalog")}
	}

	for _, info := range models {
		provider, base, err := openCodeCatalogModelReference(info.ID)
		if err != nil {
			return openCodeLaunchModelSelection{}, err
		}
		if rejectedBase != "" && base == rejectedBase {
			continue
		}
		return openCodeLaunchModelSelection{full: info.ID, provider: provider, base: base}, nil
	}
	return openCodeLaunchModelSelection{}, openCodeNoVisionModelError()
}

// openCodeModelReference converts the settings model to OpenCode's provider/model base form.
// Effort and other generation options are deliberately not encoded as an unverified #variant here:
// the ACP turn runner validates and applies them per model. The provider is also the credential
// integration scope when explicit, so it is restricted to a conservative glob-safe ID alphabet.
func openCodeModelReference(model string) (provider, selection string, err error) {
	if model == "" {
		return "", "", nil
	}
	base, variant, hash := strings.Cut(model, "#")
	if hash && (variant == "" || strings.Contains(variant, "#")) {
		return "", "", fmt.Errorf("agent: invalid OpenCode model variant")
	}
	provider, modelID, slash := strings.Cut(base, "/")
	if !slash || provider == "" || modelID == "" {
		return "", "", fmt.Errorf("agent: OpenCode model must be provider/model")
	}
	if !openCodeProviderID.MatchString(provider) {
		return "", "", fmt.Errorf("agent: OpenCode provider isn't a safe integration ID")
	}
	return provider, provider + "/" + modelID, nil
}

type openCodePolicyRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// openCodeAuthReadConfig is for read-only CLI metadata commands. It reuses the shared metadata
// policy config directly: v2.5 integration.list filters integrations denied integration.connect,
// and the read-only version/export/list commands need that metadata, so they omit the connect
// deny. They do not create credentials; the write-capable import command uses
// openCodeAuthImportConfig instead.
func openCodeAuthReadConfig() []byte {
	return []byte(openCodeCatalogConfig)
}

// openCodeAuthImportConfig starts from the shared read-only metadata policy, then denies every
// new integration connection and re-allows only literal integration IDs present in the scoped
// credential transfer. v2.5 server/src/handlers/credential.ts:30-36 authorizes
// integration.connect against exactly ctx.payload.integrationID, and server/src/handlers/
// integration.ts:26-31 matches the resource unchanged, so these entries cannot widen to
// unselected integrations. Later matching rules win in upstream policy evaluation.
func openCodeAuthImportConfig(credentials []openCodeScopedCredential) ([]byte, error) {
	ids := make([]string, 0, len(credentials))
	seen := make(map[string]bool, len(credentials))
	for _, credential := range credentials {
		if !openCodeGlobSafeIntegrationID(credential.integrationID) {
			return nil, fmt.Errorf("agent: OpenCode login integration cannot be safely isolated")
		}
		if seen[credential.integrationID] {
			continue
		}
		seen[credential.integrationID] = true
		ids = append(ids, credential.integrationID)
	}
	var cfg struct {
		Schema   string               `json:"$schema"`
		Update   string               `json:"update"`
		Policies []openCodePolicyRule `json:"policies"`
	}
	if err := json.Unmarshal([]byte(openCodeCatalogConfig), &cfg); err != nil {
		return nil, fmt.Errorf("decode shared OpenCode metadata policy: %w", err)
	}
	cfg.Policies = append(cfg.Policies, openCodePolicyRule{Action: "integration.connect", Resource: "*", Effect: "deny"})
	for _, id := range ids {
		cfg.Policies = append(cfg.Policies, openCodePolicyRule{Action: "integration.connect", Resource: id, Effect: "allow"})
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("encode OpenCode auth config: %w", err)
	}
	return out, nil
}

// openCodeGlobSafeIntegrationID accepts exact policy resources that cannot become patterns or
// change meaning under upstream wildcard matching. Integration IDs may be URLs, so this is not the
// provider/model ID alphabet; it rejects wildcard/brace glob metacharacters, backslash normalization
// ambiguity, whitespace and controls while permitting ordinary URL punctuation.
func openCodeGlobSafeIntegrationID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		switch r {
		case '*', '?', '[', ']', '{', '}', '\\':
			return false
		}
	}
	return true
}

// openCodeEnvOverrides is the complete set of fazai-controlled roots and feature switches. The
// explicit config file is also the only opencode.json in its private global config directory, so
// user global config, project config, compatibility instructions and logs cannot come from the
// user's tree.
func openCodeEnvOverrides(dirs map[string]string, configDir, configFile, dbPath string) map[string]string {
	return map[string]string{
		"HOME":                            dirs["home"],
		"XDG_CONFIG_HOME":                 dirs["config-home"],
		"XDG_DATA_HOME":                   dirs["data-home"],
		"XDG_CACHE_HOME":                  dirs["cache-home"],
		"XDG_STATE_HOME":                  dirs["state-home"],
		"XDG_RUNTIME_DIR":                 dirs["runtime"],
		"TMPDIR":                          dirs["tmp"],
		"OPENCODE_CONFIG_DIR":             configDir,
		"OPENCODE_CONFIG":                 configFile,
		"OPENCODE_DB":                     dbPath,
		"OPENCODE_DISABLE_PROJECT_CONFIG": "1",
		"OPENCODE_CONFIG_PROJECT_DISABLE": "1",
		"OPENCODE_DISABLE_CLAUDE_CODE":    "1",
		"OPENCODE_DISABLE_AUTOUPDATE":     "1",
		"OPENCODE_DISABLE_FILEWATCHER":    "1",
		"OPENCODE_FILEWATCHER_DISABLE":    "1",
		"OPENCODE_DISABLE_FFF":            "1",
		"NO_COLOR":                        "1",
	}
}

// openCodeSessionConfig builds the exact V2.5 JSON config shape. Policies first deny every tool,
// plugin, skill, MCP server, web-search provider and new integration connection, then name narrow
// exceptions for fazai's MCP tools and, when the selected model names one, its provider integration.
// Permissions independently deny every model tool before allowing that same narrow family, so a
// native tool or an unexpectedly named MCP tool fails closed even if policy evaluation changes.
func openCodeSessionConfig(mcpExe, cwd, socket, capability, provider, integrationID, model, prompt string) ([]byte, error) {
	if provider != "" && integrationID == "" {
		return nil, fmt.Errorf("agent: OpenCode credential integration is unresolved")
	}
	permissionRules := []map[string]string{
		{"action": "*", "resource": "*", "effect": "deny"},
		{"action": "fazai_*", "resource": "*", "effect": "allow"},
	}
	policies := []map[string]string{
		// v2.5 core/src/tool/mcp.ts asserts MCP permission action <normalized-server>_<tool> with
		// resources ["*"], and core/src/managed-policy.ts evaluates tool.use as <action>:<resource>.
		// The approved exception below is exactly fazai_*:*, never a broader bare tool prefix.
		{"action": "tool.use", "resource": "*", "effect": "deny"},
		{"action": "tool.use", "resource": "fazai_*:*", "effect": "allow"},
		{"action": "plugin.use", "resource": "*", "effect": "deny"},
		{"action": "skill.use", "resource": "*", "effect": "deny"},
		{"action": "mcp.use", "resource": "*", "effect": "deny"},
		{"action": "mcp.use", "resource": "fazai", "effect": "allow"},
		{"action": "websearch.use", "resource": "*", "effect": "deny"},
		{"action": "integration.connect", "resource": "*", "effect": "deny"},
	}
	if provider != "" {
		// v2.5 packages/schema/src/config/policy.ts documents provider.use as a provider ID and
		// integration.use as <integration>#<account>, or the bare integration for connectionless use;
		// core/src/managed-policy.ts builds that same account-qualified resource.
		policies = append(policies,
			map[string]string{"action": "provider.use", "resource": "*", "effect": "deny"},
			map[string]string{"action": "provider.use", "resource": provider, "effect": "allow"},
			map[string]string{"action": "integration.use", "resource": "*", "effect": "deny"},
			map[string]string{"action": "integration.use", "resource": integrationID, "effect": "allow"},
			map[string]string{"action": "integration.use", "resource": integrationID + "#*", "effect": "allow"},
		)
	}
	mcpServer := map[string]any{
		"type":     "local",
		"command":  []string{mcpExe, "mcp"},
		"cwd":      cwd,
		"codemode": false,
		"protocol": "legacy",
		"pool":     false,
		"environment": map[string]string{
			"FAZAI_SOCKET":      socket,
			"FAZAI_MCP_SESSION": capability,
		},
		"timeout": map[string]int{
			"startup":   openCodeMCPStartupMS,
			"catalog":   openCodeMCPCatalogMS,
			"execution": openCodeMCPExecutionMS,
		},
	}
	agents := map[string]any{
		"fazai": map[string]any{
			"system":      prompt,
			"description": "Operate the desktop through fazai's verified tools",
			"mode":        "primary",
			"permissions": permissionRules,
		},
		"build":   map[string]any{"hidden": true},
		"general": map[string]any{"hidden": true},
		"explore": map[string]any{"hidden": true},
		"plan":    map[string]any{"hidden": true},
	}
	cfg := map[string]any{
		"$schema":       "https://opencode.ai/config.json",
		"update":        "disable",
		"share":         "disabled",
		"automations":   false,
		"snapshots":     false,
		"formatter":     false,
		"lsp":           false,
		"websearch":     false,
		"warming":       false,
		"compaction":    map[string]any{"auto": false, "background": false},
		"skills":        []string{},
		"commands":      map[string]any{},
		"instructions":  []string{},
		"plugins":       []string{},
		"permissions":   permissionRules,
		"policies":      policies,
		"default_agent": "fazai",
		"agents":        agents,
		"mcp": map[string]any{
			"servers": map[string]any{"fazai": mcpServer},
		},
		"experimental": map[string]any{
			"all_flags": false,
			"todo":      false,
			// v2.5 core/src/session/blob.ts uses media_blob only to externalize inline media to
			// SQLite; off keeps data: media inline. core/src/tool/mcp.ts lowers MCP image parts to
			// data: file content independently. rich_media is read only by packages/tui for display.
			"media_blob":            false,
			"artifacts":             false,
			"console_watches":       false,
			"full_codemode":         false,
			"codemode_repl":         false,
			"codemode_agents":       false,
			"machines":              false,
			"machine_relays":        false,
			"home_memory":           false,
			"project_overlay":       false,
			"opencode_api":          false,
			"mcp_skills":            false,
			"compaction_jobs":       false,
			"sqlite_fts":            false,
			"google_ai_plan":        false,
			"browser_stream_tunnel": false,
			"rich_media":            false,
			"mcp_apps":              false,
			"video_generate":        false,
			"image_generate":        false,
		},
	}
	if model != "" {
		cfg["model"] = model
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("encode OpenCode config: %w", err)
	}
	return out, nil
}

type openCodeAuthSeedResult struct {
	integrationID string
	sourceList    *openCodeAuthListData
	sourceListRun bool
	exportStage   bool
}

// seedOpenCodeAuth performs the exact V2.5 export/import transfer. The export command reads the
// source database; the import command reads JSON only from stdin and writes the private database.
// Stdout and stdin both stay in memory and are bounded by the process runner. Credential buffers
// are zeroed after use. No command output is included in errors because it can contain raw secrets.
// exportStage reports that export or export scoping failed, before import could run.
func seedOpenCodeAuth(ctx context.Context, run openCodeProcessFunc, cmd []string, exportEnv, importEnv, listEnv []string, cwd, provider string, prepareImport func([]openCodeScopedCredential) error) (openCodeAuthSeedResult, error) {
	seed := openCodeAuthSeedResult{integrationID: provider, exportStage: true}
	// v2.5 auth export is not limited to registered integrations: handlers/auth/export.ts writes
	// client.credential.list unchanged, while integration.list projects only registered integrations.
	// A modelless transfer therefore first reads the redacted source auth list under the same
	// isolation and uses its stored key/oauth identities as the visibility oracle. opencode-go also
	// needs that redacted metadata because the provider alias and credential integration can differ.
	var visible *openCodeAuthListData
	if provider == "" || provider == openCodeGoProviderID {
		seed.sourceListRun = true
		sourceListOut, err := runOpenCodeCommand(ctx, run, cmd, []string{"auth", "list", "--format", "json", "--standalone", "--log-level", "none"}, exportEnv, cwd, nil, "source auth list")
		if err != nil {
			zeroBytes(sourceListOut)
			return seed, err
		}
		parsed, err := parseOpenCodeAuthList(sourceListOut)
		zeroBytes(sourceListOut)
		if err != nil {
			return seed, err
		}
		visible = &parsed
		seed.sourceList = visible
	}
	if provider == openCodeGoProviderID {
		seed.integrationID = openCodeGoCredentialIntegration(visible)
	}

	// The optional target reduces how many source credentials enter memory when a provider is
	// selected. Local scope validation remains mandatory because target resolution is metadata,
	// not a security boundary, and because modelless sessions intentionally export unscoped.
	exportArgs := []string{"auth", "export"}
	if seed.integrationID != "" {
		exportArgs = append(exportArgs, seed.integrationID)
	}
	exportArgs = append(exportArgs, "--standalone", "--log-level", "none")
	exportOut, err := runOpenCodeCommand(ctx, run, cmd, exportArgs, exportEnv, cwd, nil, "auth export")
	if err != nil {
		return seed, err
	}
	scoped, metadata, scopeErr := scopeOpenCodeAuthExport(exportOut, seed.integrationID, visible)
	zeroBytes(exportOut)
	if scopeErr != nil {
		return seed, scopeErr
	}
	defer zeroBytes(scoped)
	seed.exportStage = false
	if prepareImport == nil {
		return seed, fmt.Errorf("agent: no OpenCode auth import configurator")
	}
	if err := prepareImport(metadata); err != nil {
		return seed, err
	}
	importOut, err := runOpenCodeCommand(ctx, run, cmd, []string{"auth", "import", "--standalone", "--log-level", "none"}, importEnv, cwd, scoped, "auth import")
	zeroBytes(importOut)
	if err != nil {
		return seed, err
	}
	listOut, err := runOpenCodeCommand(ctx, run, cmd, []string{"auth", "list", "--format", "json", "--standalone", "--log-level", "none"}, listEnv, cwd, nil, "auth list")
	if err != nil {
		zeroBytes(listOut)
		return seed, err
	}
	verifyErr := verifyOpenCodeAuthList(listOut, metadata)
	zeroBytes(listOut)
	return seed, verifyErr
}

// openCodeGoCredentialIntegration chooses the credential integration behind the opencode-go
// provider. v2.5 ModelsDevPlugin registers catalog opencode-go as its own key/env integration.
// When an active stored opencode key/oauth connection exists, plugin/provider/opencode.ts load
// uses it (excluding only external credentials), publish integrates the Console document as
// integration opencode, ConfigProviderPlugin.integrate writes that integration onto provider
// aliases, and model-resolver.ts prepare resolves credentials through provider.integrationID.
// That active Console account therefore outranks a direct Go key. Without one, the catalog's
// direct Go integration remains the credential scope. Environment connections never count:
// OPENCODE_API_KEY is outside the session allowlist and is never copied.
func openCodeGoCredentialIntegration(visible *openCodeAuthListData) string {
	if visible != nil {
		for _, credential := range visible.credentials {
			if credential.integrationID == openCodeConsoleIntegrationID && credential.effective &&
				(credential.method == "key" || credential.method == "oauth") {
				return openCodeConsoleIntegrationID
			}
		}
	}
	return openCodeGoProviderID
}

// openCodeMissingProviderError returns the final preparation error after an explicit
// provider/model's scoped export failure. It classifies model unavailability only when
// redacted source auth-list metadata proves that the resolved credential integration has no
// usable key/oauth credential and another integration has a usable stored account. Context,
// timeout and failed-group-kill export errors stay ordinary without running an extra query. A
// probe failure keeps the original error, joined with the sanitized typed probe error when
// cancellation, deadline or a failed group kill occurred so a possibly leaked child is never
// hidden; generic probe failures, malformed or unknown source schemas and missing logins leave
// the original error.
func openCodeMissingProviderError(ctx context.Context, run openCodeProcessFunc, cmd []string, sourceEnv []string, cwd, provider, requestedModel string, seed openCodeAuthSeedResult, cause error) error {
	if provider == "" || requestedModel == "" || ctx.Err() != nil {
		return cause
	}
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, errOpenCodeLoginExpires) {
		return cause
	}
	var killErr *tools.GroupKillError
	if errors.As(cause, &killErr) {
		return cause
	}
	integrationID := seed.integrationID
	if integrationID == "" {
		integrationID = provider
	}
	var parsed openCodeAuthListData
	if seed.sourceListRun {
		if seed.sourceList == nil {
			return cause
		}
		parsed = *seed.sourceList
	} else {
		out, err := runOpenCodeCommand(ctx, run, cmd, []string{"auth", "list", "--format", "json", "--standalone", "--log-level", "none"}, sourceEnv, cwd, nil, "source auth list")
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return errors.Join(cause, err)
			}
			var probeKillErr *tools.GroupKillError
			if errors.As(err, &probeKillErr) {
				return errors.Join(cause, err)
			}
			return cause
		}
		var parseErr error
		parsed, parseErr = parseOpenCodeAuthList(out)
		zeroBytes(out)
		if parseErr != nil {
			return cause
		}
	}
	if ctx.Err() != nil {
		return errors.Join(cause, ctx.Err())
	}
	if !openCodeAuthListProvesMissingProvider(parsed, integrationID) {
		return cause
	}
	reason := fmt.Sprintf("agent: OpenCode provider %s has no stored usable credential for integration %s", provider, integrationID)
	return &ModelUnavailableError{Model: requestedModel, Err: errors.New(reason)}
}

// openCodeAuthListProvesMissingProvider reports whether validated redacted metadata positively
// proves that the resolved integration has no key/oauth credential while another integration has
// a usable stored account. Unknown connection types or methods, missing fields and malformed
// lists are rejected by parseOpenCodeAuthList before this point and never prove absence.
func openCodeAuthListProvesMissingProvider(parsed openCodeAuthListData, integrationID string) bool {
	selectedUsable := false
	otherUsable := false
	for _, credential := range parsed.credentials {
		if credential.method != "key" && credential.method != "oauth" {
			continue
		}
		if credential.integrationID == integrationID {
			selectedUsable = true
		} else {
			otherUsable = true
		}
	}
	return !selectedUsable && otherUsable
}

// runOpenCodeCommand runs one bounded CLI command through the reviewed process supervisor. The
// stdin byte slice is already bounded by the caller; stdout/stderr use the same cap. Nonzero exit
// details stay generic because OpenCode writes auth errors (and possibly credential material) to stderr.
func runOpenCodeCommand(ctx context.Context, run openCodeProcessFunc, cmd []string, args, env []string, cwd string, stdin []byte, action string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("agent: OpenCode %s: %w", action, err)
	}
	if len(stdin) > openCodeAuthMaxBytes {
		return nil, fmt.Errorf("agent: OpenCode %s input is too large", action)
	}
	cctx, cancel := context.WithTimeout(ctx, openCodeAuthCommandTimeout)
	defer cancel()
	if len(cmd) == 0 || cmd[0] == "" {
		return nil, fmt.Errorf("agent: OpenCode %s has no executable", action)
	}
	argv := append(append(make([]string, 0, len(cmd)+len(args)), cmd...), args...)
	res, err := run(cctx, tools.Cmd{
		Argv:      argv,
		Env:       env,
		Dir:       cwd,
		Stdin:     stdin,
		MaxOutput: openCodeAuthMaxBytes,
		Lifetime:  tools.ReapGroup,
	})
	zeroBytes(res.Stderr)
	if err != nil {
		zeroBytes(res.Stdout)
		// RunProcess errors carry context causes and *tools.GroupKillError, never process output.
		// Preserve exactly those typed causes but do not wrap arbitrary runner error text: tests inject
		// runners, and an unknown implementation must not be able to place auth diagnostics in ours.
		cause := openCodeRunnerCause(err)
		// Context state is typed and ours, not arbitrary runner text. Preserve it even when a
		// runner returns a plain error without wrapping the context cause (injected runners, or
		// a partial kill failure joined without the context).
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(cause, ctxErr) {
			cause = errors.Join(cause, ctxErr)
		} else if ctxErr == nil {
			if timeoutErr := cctx.Err(); timeoutErr != nil && !errors.Is(cause, timeoutErr) {
				cause = errors.Join(cause, timeoutErr)
			}
		}
		if ctx.Err() == nil && cctx.Err() != nil {
			if cause != nil {
				return nil, fmt.Errorf("agent: OpenCode %s timed out: %w", action, cause)
			}
			return nil, fmt.Errorf("agent: OpenCode %s timed out", action)
		}
		if cause != nil {
			return nil, fmt.Errorf("agent: OpenCode %s did not complete: %w", action, cause)
		}
		return nil, fmt.Errorf("agent: OpenCode %s did not complete", action)
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 {
		zeroBytes(res.Stdout)
		return nil, fmt.Errorf("agent: OpenCode %s output is incomplete or too large", action)
	}
	if res.ExitCode != 0 {
		zeroBytes(res.Stdout)
		return nil, fmt.Errorf("agent: OpenCode %s failed with exit status %d", action, res.ExitCode)
	}
	return res.Stdout, nil
}

func openCodeRunnerCause(err error) error {
	var causes []error
	if errors.Is(err, context.Canceled) {
		causes = append(causes, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		causes = append(causes, context.DeadlineExceeded)
	}
	var killErr *tools.GroupKillError
	if errors.As(err, &killErr) {
		// Keep the typed failure without copying an arbitrary underlying runner diagnostic.
		causes = append(causes, &tools.GroupKillError{Err: errors.New("process group could not be stopped")})
	}
	return errors.Join(causes...)
}

// openCodeLoginLeft is how long a copied login must still last: the private session cannot renew it.
const openCodeLoginLeft = time.Hour

var errOpenCodeLoginExpires = errors.New("agent: OpenCode's login for the selected provider has expired or soon will; use OpenCode once to renew it, or log in again")

// withoutOpenCodeRefresh returns a copy of an exported oauth credential that cannot be renewed.
// Providers rotate refresh tokens, so a private session that renewed its copy would log the
// user's own OpenCode out.
func withoutOpenCodeRefresh(raw json.RawMessage) (json.RawMessage, error) {
	var wire, value map[string]json.RawMessage
	defer func() {
		for _, m := range []map[string]json.RawMessage{wire, value} {
			for _, field := range m {
				zeroBytes(field)
			}
		}
	}()
	if json.Unmarshal(raw, &wire) != nil || json.Unmarshal(wire["value"], &value) != nil {
		return nil, fmt.Errorf("agent: OpenCode auth export has malformed credential value")
	}
	zeroBytes(value["refresh"])
	value["refresh"] = json.RawMessage(`"not-copied"`)
	scoped, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("agent: encode scoped OpenCode login")
	}
	zeroBytes(wire["value"])
	wire["value"] = scoped
	out, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("agent: encode scoped OpenCode login")
	}
	return out, nil
}

// scopeOpenCodeAuthExport validates the exact exported credential envelope and keeps stored
// account credentials only. External credentials are references to outside secret stores and are
// never imported. When a target integration is explicit, entries for every other integration are dropped. A
// modelless transfer also intersects the export with the redacted source auth list: v2.5 exports
// every credential row, including rows whose integrations are no longer registered, while only
// registered integrations can appear in auth list or use a credential. Those invisible rows are
// dropped before import instead of being copied into the private database.
func scopeOpenCodeAuthExport(data []byte, integrationID string, visible *openCodeAuthListData) ([]byte, []openCodeScopedCredential, error) {
	var entries []json.RawMessage
	// Every array element is a mutable copy of the export. Scrub all of them, including entries
	// decoded before a later syntax error, skipped external/other-provider credentials and partially
	// validated entries, on every return path.
	defer func() {
		for _, raw := range entries {
			zeroBytes(raw)
		}
	}()
	if err := decodeCatalogJSON(data, &entries); err != nil {
		return nil, nil, fmt.Errorf("agent: OpenCode auth export is not valid credential JSON")
	}

	visibleAll := map[openCodeCredentialIdentity]openCodeListedCredential{}
	visibleStored := map[openCodeCredentialIdentity]openCodeListedCredential{}
	if visible != nil {
		for _, credential := range visible.credentials {
			identity := openCodeCredentialIdentity{id: credential.id, integrationID: credential.integrationID}
			visibleAll[identity] = credential
			if credential.method == "key" || credential.method == "oauth" {
				visibleStored[identity] = credential
			}
		}
	}
	scoped := make([]json.RawMessage, 0, len(entries))
	metadata := make([]openCodeScopedCredential, 0, len(entries))
	exportedIDs := make(map[string]bool, len(entries))
	exportedVisible := make(map[openCodeCredentialIdentity]bool, len(visibleStored))
	activeByIntegration := make(map[string]bool, len(entries))
	scopedIntegrations := make(map[string]bool, len(entries))
	for _, raw := range entries {
		meta, valueType, err := inspectOpenCodeCredential(raw)
		if err != nil {
			return nil, nil, err
		}
		if exportedIDs[meta.id] {
			return nil, nil, fmt.Errorf("agent: OpenCode auth export has duplicate credential metadata")
		}
		exportedIDs[meta.id] = true
		identity := openCodeCredentialIdentity{id: meta.id, integrationID: meta.integrationID}
		if visible != nil {
			if listed, ok := visibleAll[identity]; ok && listed.method != valueType {
				return nil, nil, fmt.Errorf("agent: OpenCode auth export does not match source auth metadata")
			}
		}
		if valueType == "external" || (integrationID != "" && meta.integrationID != integrationID) {
			continue
		}
		if visible != nil {
			listed, ok := visibleStored[identity]
			if !ok {
				continue
			}
			if listed.method != valueType || listed.effective != meta.active {
				return nil, nil, fmt.Errorf("agent: OpenCode auth export does not match source auth metadata")
			}
			exportedVisible[identity] = true
		}
		if valueType == "oauth" {
			// A targeted session is sure to use this login, so say now that it won't last.
			if integrationID != "" && meta.active && meta.expires < time.Now().Add(openCodeLoginLeft).UnixMilli() {
				return nil, nil, errOpenCodeLoginExpires
			}
			raw, err = withoutOpenCodeRefresh(raw)
			if err != nil {
				return nil, nil, err
			}
			entries = append(entries, raw) // scrubbed with the others
		}
		scoped = append(scoped, raw)
		metadata = append(metadata, openCodeScopedCredential{id: meta.id, integrationID: meta.integrationID, method: valueType, active: meta.active})
		scopedIntegrations[meta.integrationID] = true
		if meta.active {
			if activeByIntegration[meta.integrationID] {
				return nil, nil, fmt.Errorf("agent: OpenCode auth export has malformed credential metadata")
			}
			activeByIntegration[meta.integrationID] = true
		}
	}
	if visible != nil {
		for identity := range visibleStored {
			// A targeted export contains only its integration's credentials, so completeness is
			// required only within that integration; other visible accounts never enter memory.
			if integrationID != "" && identity.integrationID != integrationID {
				continue
			}
			if !exportedVisible[identity] {
				return nil, nil, fmt.Errorf("agent: OpenCode auth export does not match source auth metadata")
			}
		}
	}
	if len(scoped) == 0 {
		if integrationID != "" {
			return nil, nil, fmt.Errorf("agent: no stored OpenCode login for the selected provider")
		}
		return nil, nil, fmt.Errorf("agent: OpenCode isn't logged in: run opencode auth login")
	}
	for integrationID := range scopedIntegrations {
		if !activeByIntegration[integrationID] {
			return nil, nil, fmt.Errorf("agent: OpenCode stored login active account cannot be preserved")
		}
	}
	out, err := json.Marshal(scoped)
	for _, raw := range scoped {
		zeroBytes(raw)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("agent: encode scoped OpenCode login")
	}
	return out, metadata, nil
}

// parseOpenCodeAuthList validates the redacted v2.5 auth-list shape without retaining integration
// names or credential labels. The effective marker is not a guess from display order: v2.5
// core/src/integration.ts:384-397 places the reversed stored-credential list before environment
// connections, and core/src/integration.ts:711-714 resolves the active connection as element zero
// of that same array. server/src/handlers/credential.ts:77-85 computes export active flags from the
// opposite end of the same credential ordering, so the first listed credential is exactly the
// exported active credential for a well-formed integration.
func parseOpenCodeAuthList(data []byte) (openCodeAuthListData, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list is not valid metadata JSON")
	}
	type wireConnection struct {
		Type   *string `json:"type"`
		ID     *string `json:"id"`
		Label  *string `json:"label"`
		Method *string `json:"method"`
		Name   *string `json:"name"`
	}
	var integrations []*struct {
		ID          *string            `json:"id"`
		Name        *string            `json:"name"`
		Connections *[]*wireConnection `json:"connections"`
	}
	if err := decodeCatalogJSON(trimmed, &integrations); err != nil {
		return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list is not valid metadata JSON")
	}
	var out openCodeAuthListData
	seenIntegrations := make(map[string]bool, len(integrations))
	seenCredentials := map[string]bool{}
	for _, integration := range integrations {
		if integration == nil || integration.ID == nil || *integration.ID == "" ||
			integration.Name == nil || *integration.Name == "" || integration.Connections == nil || len(*integration.Connections) == 0 {
			return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has malformed integration metadata")
		}
		if seenIntegrations[*integration.ID] {
			return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has duplicate integration metadata")
		}
		seenIntegrations[*integration.ID] = true
		credentialSeen := false
		envSeen := false
		for _, connection := range *integration.Connections {
			if connection == nil || connection.Type == nil {
				return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has malformed connection metadata")
			}
			switch *connection.Type {
			case "credential":
				if envSeen || connection.ID == nil || *connection.ID == "" || connection.Label == nil || connection.Method == nil {
					return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has malformed credential metadata")
				}
				switch *connection.Method {
				case "key", "oauth", "external":
				default:
					return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has an unsupported credential method")
				}
				if seenCredentials[*connection.ID] {
					return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has duplicate credential metadata")
				}
				seenCredentials[*connection.ID] = true
				out.credentials = append(out.credentials, openCodeListedCredential{
					id: *connection.ID, integrationID: *integration.ID, method: *connection.Method, effective: !credentialSeen,
				})
				credentialSeen = true
			case "env":
				if connection.Name == nil || *connection.Name == "" {
					return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has malformed connection metadata")
				}
				out.env = true
				envSeen = true
			default:
				return openCodeAuthListData{}, fmt.Errorf("agent: OpenCode auth list has an unsupported connection type")
			}
		}
	}
	return out, nil
}

// verifyOpenCodeAuthList checks the isolated auth list metadata after import. The empty private
// database starts with no conflicting IDs, so imported stored credentials must be exactly the
// scoped set, every effective connection must be the exported active account, and no environment
// connection may appear.
func verifyOpenCodeAuthList(data []byte, want []openCodeScopedCredential) error {
	actual, err := parseOpenCodeAuthList(data)
	if err != nil {
		return err
	}
	if actual.env {
		return fmt.Errorf("agent: OpenCode isolated login unexpectedly uses an environment credential")
	}
	type expectedCredential struct {
		method string
		active bool
		seen   bool
	}
	expected := make(map[openCodeCredentialIdentity]*expectedCredential, len(want))
	for _, credential := range want {
		identity := openCodeCredentialIdentity{id: credential.id, integrationID: credential.integrationID}
		if expected[identity] != nil {
			return fmt.Errorf("agent: OpenCode scoped login has duplicate credential metadata")
		}
		expected[identity] = &expectedCredential{method: credential.method, active: credential.active}
	}
	credentialCount := 0
	for _, connection := range actual.credentials {
		credentialCount++
		identity := openCodeCredentialIdentity{id: connection.id, integrationID: connection.integrationID}
		wantCredential, ok := expected[identity]
		if !ok || wantCredential.seen || wantCredential.method != connection.method {
			return fmt.Errorf("agent: OpenCode auth import created unexpected credential metadata")
		}
		if wantCredential.active != connection.effective {
			return fmt.Errorf("agent: OpenCode auth import did not preserve the active account")
		}
		wantCredential.seen = true
	}
	seen := 0
	for _, credential := range expected {
		if credential.seen {
			seen++
		}
	}
	if credentialCount != len(want) || seen != len(want) {
		return fmt.Errorf("agent: OpenCode auth import credential count does not match the scoped login")
	}
	return nil
}

type openCodeCredentialMeta struct {
	id            string
	integrationID string
	active        bool
	expires       int64 // unix milliseconds, oauth only
}

type openCodeCredentialIdentity struct {
	id            string
	integrationID string
}

type openCodeListedCredential struct {
	id            string
	integrationID string
	method        string
	effective     bool
}

type openCodeAuthListData struct {
	credentials []openCodeListedCredential
	env         bool
}

type openCodeScopedCredential struct {
	id            string
	integrationID string
	method        string
	active        bool
}

func inspectOpenCodeCredential(raw json.RawMessage) (openCodeCredentialMeta, string, error) {
	var wire struct {
		ID            *string         `json:"id"`
		IntegrationID *string         `json:"integrationID"`
		Label         *string         `json:"label"`
		Active        *bool           `json:"active"`
		Value         json.RawMessage `json:"value"`
	}
	fields := map[string]json.RawMessage(nil)
	// Decoding creates a second mutable copy of value and one copy per value field. Scrub those
	// copies before returning; the entry itself is scrubbed by scopeOpenCodeAuthExport after import
	// encoding, while credential strings are never decoded into immutable Go strings.
	defer func() {
		zeroBytes(wire.Value)
		for _, field := range fields {
			zeroBytes(field)
		}
	}()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&wire); err != nil {
		return openCodeCredentialMeta{}, "", fmt.Errorf("agent: OpenCode auth export has malformed credential metadata")
	}
	if rest := raw[dec.InputOffset():]; !openCodeJSONWhitespaceOnly(rest) {
		return openCodeCredentialMeta{}, "", fmt.Errorf("agent: OpenCode auth export has malformed credential metadata")
	}
	if wire.ID == nil || wire.IntegrationID == nil || wire.Label == nil || wire.Active == nil || len(bytes.TrimSpace(wire.Value)) == 0 {
		return openCodeCredentialMeta{}, "", fmt.Errorf("agent: OpenCode auth export has malformed credential metadata")
	}
	if err := json.Unmarshal(wire.Value, &fields); err != nil || len(fields) == 0 {
		return openCodeCredentialMeta{}, "", fmt.Errorf("agent: OpenCode auth export has malformed credential value")
	}
	typeRaw, ok := fields["type"]
	if !ok {
		return openCodeCredentialMeta{}, "", fmt.Errorf("agent: OpenCode auth export has malformed credential value")
	}
	var valueType string
	switch {
	case bytes.Equal(bytes.TrimSpace(typeRaw), []byte(`"oauth"`)):
		valueType = "oauth"
	case bytes.Equal(bytes.TrimSpace(typeRaw), []byte(`"key"`)):
		valueType = "key"
	case bytes.Equal(bytes.TrimSpace(typeRaw), []byte(`"external"`)):
		valueType = "external"
	default:
		return openCodeCredentialMeta{}, "", fmt.Errorf("agent: OpenCode auth export has an unsupported credential type")
	}
	if valueType != "external" {
		if err := validateOpenCodeCredentialValue(fields, valueType); err != nil {
			return openCodeCredentialMeta{}, "", err
		}
	}
	var expires int64 // checked above; only an oauth value has one
	_ = json.Unmarshal(fields["expires"], &expires)
	return openCodeCredentialMeta{id: *wire.ID, integrationID: *wire.IntegrationID, active: *wire.Active, expires: expires}, valueType, nil
}

func validateOpenCodeCredentialValue(fields map[string]json.RawMessage, valueType string) error {
	var allowed map[string]bool
	var required []string
	switch valueType {
	case "oauth":
		allowed = map[string]bool{"type": true, "methodID": true, "refresh": true, "access": true, "expires": true, "metadata": true}
		required = []string{"type", "methodID", "refresh", "access", "expires"}
	case "key":
		// configuration is the pre-v2.1 form-answer shape accepted by V2.5 auth import.
		allowed = map[string]bool{"type": true, "key": true, "metadata": true, "configuration": true}
		required = []string{"type", "key"}
	default:
		return fmt.Errorf("agent: OpenCode auth export has an unsupported credential type")
	}
	for name := range fields {
		if !allowed[name] {
			return fmt.Errorf("agent: OpenCode auth export has an unexpected credential field")
		}
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("agent: OpenCode auth export is missing credential data")
		}
	}
	for _, name := range []string{"type", "methodID", "refresh", "access", "key"} {
		raw, ok := fields[name]
		if !ok {
			continue
		}
		// Do not unmarshal credential strings into immutable Go strings: refresh/access/key are
		// secrets that cannot be zeroed afterward. The enclosing JSON decoder has already proven
		// each RawMessage syntactically valid, so a leading quote is the complete type check here.
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '"' {
			return fmt.Errorf("agent: OpenCode auth export has malformed credential value")
		}
	}
	if raw, ok := fields["expires"]; ok {
		var expires int64
		if err := json.Unmarshal(raw, &expires); err != nil || expires < 0 {
			return fmt.Errorf("agent: OpenCode auth export has malformed credential expiry")
		}
	}
	for _, name := range []string{"metadata", "configuration"} {
		raw, ok := fields[name]
		if !ok {
			continue
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return fmt.Errorf("agent: OpenCode auth export has malformed credential metadata")
		}
	}
	return nil
}

func openCodeJSONWhitespaceOnly(rest []byte) bool {
	for _, b := range rest {
		switch b {
		case ' ', '\n', '\r', '\t':
		default:
			return false
		}
	}
	return true
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
