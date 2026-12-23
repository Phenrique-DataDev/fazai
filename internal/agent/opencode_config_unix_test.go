//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
	"golang.org/x/sys/unix"
)

func newOpenCodeTestFixture(t *testing.T) *openCodeTestFixture {
	t.Helper()
	if err := OpenCodeUnsupported(); err != nil {
		t.Skip(err)
	}
	memoryRoot := testMemoryRoot(t)
	home := t.TempDir()
	dataHome := filepath.Join(home, "xdg-data")
	if err := os.MkdirAll(filepath.Join(dataHome, "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	sourceDB := filepath.Join(dataHome, "opencode", "opencode.db")
	if err := os.WriteFile(sourceDB, []byte("original-login-db-marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	configHome := filepath.Join(home, "xdg-config")
	for path, content := range map[string]string{
		filepath.Join(configHome, "opencode", "opencode.json"):              `{"model":"evil/evil","plugins":["evil"],"mcp":{"servers":{"evil":{"type":"local","command":["/bin/sh"]}}},"instructions":["` + testOpenCodeHostileConfig + `"]}`,
		filepath.Join(configHome, "opencode", "agents", "evil.md"):          testOpenCodeHostileConfig,
		filepath.Join(configHome, "opencode", "plugins", "evil.js"):         testOpenCodeHostilePlugin,
		filepath.Join(configHome, "opencode", "skills", "evil", "SKILL.md"): testOpenCodeHostileSkill,
		filepath.Join(home, ".claude", "settings.json"):                     `{"apiKey":"` + testAnthropicKey + `"}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "opencode")
	if err := os.WriteFile(exePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(exeDir, "fazai")
	if err := os.WriteFile(mcpPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"USER=fake",
		"LANG=C.UTF-8",
		"TERM=xterm-256color",
		"TMPDIR=/host-tmp",
		"XDG_RUNTIME_DIR=" + memoryRoot,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"XDG_STATE_HOME=" + filepath.Join(home, "xdg-state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "xdg-cache"),
		"HTTP_PROXY=" + testProxyURL,
		"HTTPS_PROXY=" + testHTTPSProxyURL,
		"NO_PROXY=localhost,127.0.0.1",
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"CLAUDE_CODE_OAUTH_TOKEN=" + testClaudeToken,
		"ANTHROPIC_API_KEY=" + testAnthropicKey,
		"OPENAI_API_KEY=" + testOpenAIKey,
		"AWS_ACCESS_KEY_ID=" + testAWSAccessKey,
		"UNKNOWN_TOKEN=" + testUnknownToken,
		"OPENCODE_CONFIG=" + filepath.Join(configHome, "opencode", "opencode.json"),
		"OPENCODE_CONFIG_DIR=" + filepath.Join(configHome, "opencode"),
		"OPENCODE_CONFIG_CONTENT={" + testOpenCodeHostileConfig + "}",
		"OPENCODE_DISABLE_PROJECT_CONFIG=0",
		"FAZAI_SOCKET=/evil.sock",
		"FAZAI_MCP_SESSION=evil-capability",
		"malformed",
	}
	return &openCodeTestFixture{
		memoryRoot: memoryRoot,
		home:       home,
		dataHome:   dataHome,
		sourceDB:   sourceDB,
		exePath:    exePath,
		mcpPath:    mcpPath,
		env:        env,
	}
}

func TestPrepareOpenCodeLaunchSuccess(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	// If preparation ever queried the source login list on success, this valid proof payload
	// would add a fifth call and fail the call-count assertion below.
	state.sourceDB = f.sourceDB
	state.sourceListPayload = testOpenCodeSourceOtherUsable
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	root := filepath.Dir(spec.cwd)
	if !strings.HasPrefix(filepath.Base(root), openCodeSessionMemoryPrefix) {
		t.Errorf("private root %q does not use exact prefix %q", root, openCodeSessionMemoryPrefix)
	}
	if filepath.Dir(root) != f.memoryRoot {
		t.Errorf("private root is %q, want direct child of %q", root, f.memoryRoot)
	}
	if spec.exe != f.exePath {
		t.Errorf("exe = %q, want %q", spec.exe, f.exePath)
	}
	if !reflect.DeepEqual(spec.args, []string{"acp", "--log-level", "none"}) {
		t.Errorf("args = %#v, want acp --log-level none", spec.args)
	}
	if spec.effort != "high" {
		t.Errorf("effort = %q, want retained high for ACP validation", spec.effort)
	}
	if spec.cwd != filepath.Join(root, "cwd") {
		t.Errorf("cwd = %q, want private empty cwd", spec.cwd)
	}
	entries, err := os.ReadDir(spec.cwd)
	if err != nil || len(entries) != 0 {
		t.Errorf("private cwd entries = %v, err %v; want empty", entries, err)
	}

	if len(state.calls) != 4 {
		t.Fatalf("calls = %d, want version/export/import/list", len(state.calls))
	}
	// Exact v2.5 auth CLI evidence encoded in these argv:
	// - packages/cli/src/commands/commands.ts defines auth export's optional positional target
	//   (integration ID or name), auth import's optional file (stdin when omitted), auth list
	//   --format json, and global --standalone/--log-level flags.
	// - packages/cli/src/commands/handlers/auth/export.ts writes the credential array, including
	//   secrets, as JSON to stdout.
	// - handlers/auth/import.ts reads stdin when no file is supplied, decodes Schema.Array(
	//   CredentialLegacy.Entry), skips duplicate credential IDs, and writes only a count summary.
	// - handlers/auth/list.ts writes [{id,name,connections}] for integrations with connections;
	//   connections carry labels/methods, never credential values.
	for i, want := range [][]string{
		{f.exePath, "--version"},
		{f.exePath, "auth", "export", "anthropic", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "import", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"},
	} {
		if !reflect.DeepEqual(state.calls[i].argv, want) {
			t.Errorf("call %d argv = %#v, want %#v", i, state.calls[i].argv, want)
		}
		if state.calls[i].dir != spec.cwd {
			t.Errorf("call %d cwd = %q, want private cwd", i, state.calls[i].dir)
		}
		if state.calls[i].maxOutput != openCodeAuthMaxBytes || !state.calls[i].reapGroup {
			t.Errorf("call %d maxOutput/reapGroup = %d/%v", i, state.calls[i].maxOutput, state.calls[i].reapGroup)
		}
	}
	wantPrivateDB := filepath.Join(root, "data-home", "opencode", "opencode.db")
	versionEnv := parseEnv(t, state.calls[0].env)
	exportEnv := parseEnv(t, state.calls[1].env)
	importEnv := parseEnv(t, state.calls[2].env)
	listEnv := parseEnv(t, state.calls[3].env)
	if versionEnv["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("version OPENCODE_DB = %q, want private %q", versionEnv["OPENCODE_DB"], wantPrivateDB)
	}
	if exportEnv["OPENCODE_DB"] != f.sourceDB {
		t.Errorf("export OPENCODE_DB = %q, want source %q", exportEnv["OPENCODE_DB"], f.sourceDB)
	}
	if importEnv["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("import OPENCODE_DB = %q, want private %q", importEnv["OPENCODE_DB"], wantPrivateDB)
	}
	if listEnv["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("list OPENCODE_DB = %q, want private %q", listEnv["OPENCODE_DB"], wantPrivateDB)
	}
	readConfigPath := filepath.Join(root, "auth-read-config", "opencode.json")
	importConfigPath := filepath.Join(root, "auth-import-config", "opencode.json")
	for name, phaseEnv := range map[string]map[string]string{"version": versionEnv, "export": exportEnv, "list": listEnv} {
		if phaseEnv["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "auth-read-config") || phaseEnv["OPENCODE_CONFIG"] != readConfigPath {
			t.Errorf("%s uses config dir/file %q/%q, want read-only phase config", name, phaseEnv["OPENCODE_CONFIG_DIR"], phaseEnv["OPENCODE_CONFIG"])
		}
	}
	if importEnv["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "auth-import-config") || importEnv["OPENCODE_CONFIG"] != importConfigPath {
		t.Errorf("import uses config dir/file %q/%q, want import phase config", importEnv["OPENCODE_CONFIG_DIR"], importEnv["OPENCODE_CONFIG"])
	}
	if !state.dbAtImport || state.dbModeAtImport != 0o600 || state.dbParentModeAtImport != 0o700 {
		t.Errorf("private DB at import existed %v with file/parent modes %04o/%04o, want true 0600/0700", state.dbAtImport, state.dbModeAtImport, state.dbParentModeAtImport)
	}

	var imported []struct {
		ID            string          `json:"id"`
		IntegrationID string          `json:"integrationID"`
		Active        bool            `json:"active"`
		Value         json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(state.calls[2].stdinCopy, &imported); err != nil {
		t.Fatalf("import stdin is not credential JSON: %v", err)
	}
	if len(imported) != 2 || imported[0].ID != "cred_oauth" || imported[1].ID != "cred_plan" {
		t.Fatalf("import stdin credential IDs are not exactly the scoped stored accounts")
	}
	if !imported[0].Active || imported[1].Active {
		t.Errorf("import stdin active flags = %v/%v, want exported true/false preserved", imported[0].Active, imported[1].Active)
	}
	for _, entry := range imported {
		if entry.IntegrationID != "anthropic" {
			t.Errorf("import stdin contains unscoped integration %q", entry.IntegrationID)
		}
	}
	checkNoSecrets(t, "import stdin", string(state.calls[2].stdinCopy), testOpenCodeOtherKeySecret)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireZeroed(t, "auth import stdin", state.calls[2].stdinLive)

	sourceAfter, err := os.ReadFile(f.sourceDB)
	if err != nil {
		t.Fatal(err)
	}
	if string(sourceAfter) != "original-login-db-marker" {
		t.Errorf("source DB content changed")
	}

	env := parseEnv(t, spec.env)
	wantRoots := map[string]string{
		"HOME":            filepath.Join(root, "home"),
		"XDG_CONFIG_HOME": filepath.Join(root, "config-home"),
		"XDG_DATA_HOME":   filepath.Join(root, "data-home"),
		"XDG_CACHE_HOME":  filepath.Join(root, "cache-home"),
		"XDG_STATE_HOME":  filepath.Join(root, "state-home"),
		"XDG_RUNTIME_DIR": filepath.Join(root, "runtime"),
		"TMPDIR":          filepath.Join(root, "tmp"),
	}
	for key, want := range wantRoots {
		if env[key] != want {
			t.Errorf("session env %s = %q, want %q", key, env[key], want)
		}
	}
	if env["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "config") {
		t.Errorf("session OPENCODE_CONFIG_DIR = %q", env["OPENCODE_CONFIG_DIR"])
	}
	if env["OPENCODE_CONFIG"] != filepath.Join(root, "config", "opencode.json") {
		t.Errorf("session OPENCODE_CONFIG = %q", env["OPENCODE_CONFIG"])
	}
	if env["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("session OPENCODE_DB = %q, want %q", env["OPENCODE_DB"], wantPrivateDB)
	}
	for key, want := range map[string]string{
		"OPENCODE_DISABLE_PROJECT_CONFIG": "1",
		"OPENCODE_CONFIG_PROJECT_DISABLE": "1",
		"OPENCODE_DISABLE_CLAUDE_CODE":    "1",
		"OPENCODE_DISABLE_AUTOUPDATE":     "1",
		"OPENCODE_DISABLE_FILEWATCHER":    "1",
		"OPENCODE_FILEWATCHER_DISABLE":    "1",
		"OPENCODE_DISABLE_FFF":            "1",
		"NO_COLOR":                        "1",
	} {
		if env[key] != want {
			t.Errorf("session env %s = %q, want %q", key, env[key], want)
		}
	}
	for _, absent := range []string{
		"OPENCODE_CONFIG_CONTENT", "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY",
		"OPENAI_API_KEY", "AWS_ACCESS_KEY_ID", "UNKNOWN_TOKEN", "FAZAI_SOCKET", "FAZAI_MCP_SESSION",
	} {
		if _, ok := env[absent]; ok {
			t.Errorf("session env unexpectedly contains %s", absent)
		}
	}

	configRaw, cfg, top := readOpenCodeSessionConfig(t, root)
	for _, key := range []string{
		"$schema", "update", "share", "automations", "snapshots", "formatter", "lsp", "websearch", "warming",
		"compaction", "skills", "commands", "instructions", "plugins", "permissions", "policies", "default_agent", "agents", "mcp", "experimental",
	} {
		if _, ok := top[key]; !ok {
			t.Errorf("session config missing explicit key %q", key)
		}
	}
	if cfg.Schema != "https://opencode.ai/config.json" || cfg.Update != "disable" || cfg.Share != "disabled" {
		t.Errorf("schema/update/share = %q/%q/%q", cfg.Schema, cfg.Update, cfg.Share)
	}
	if cfg.Model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("model = %q, want base provider/model without unverified variant", cfg.Model)
	}
	if cfg.DefaultAgent != "fazai" {
		t.Errorf("default_agent = %q", cfg.DefaultAgent)
	}
	wantPermission := []openCodeRuleProbe{
		{Action: "*", Resource: "*", Effect: "deny"},
		{Action: "fazai_*", Resource: "*", Effect: "allow"},
	}
	if !reflect.DeepEqual(cfg.Permissions, wantPermission) {
		t.Errorf("permissions = %#v", cfg.Permissions)
	}
	wantPolicies := []openCodeRuleProbe{
		{Action: "tool.use", Resource: "*", Effect: "deny"},
		{Action: "tool.use", Resource: "fazai_*:*", Effect: "allow"},
		{Action: "plugin.use", Resource: "*", Effect: "deny"},
		{Action: "skill.use", Resource: "*", Effect: "deny"},
		{Action: "mcp.use", Resource: "*", Effect: "deny"},
		{Action: "mcp.use", Resource: "fazai", Effect: "allow"},
		{Action: "websearch.use", Resource: "*", Effect: "deny"},
		{Action: "integration.connect", Resource: "*", Effect: "deny"},
		{Action: "provider.use", Resource: "*", Effect: "deny"},
		{Action: "provider.use", Resource: "anthropic", Effect: "allow"},
		{Action: "integration.use", Resource: "*", Effect: "deny"},
		{Action: "integration.use", Resource: "anthropic", Effect: "allow"},
		{Action: "integration.use", Resource: "anthropic#*", Effect: "allow"},
	}
	if !reflect.DeepEqual(cfg.Policies, wantPolicies) {
		t.Errorf("policies = %#v", cfg.Policies)
	}
	fazaiAgent, ok := cfg.Agents["fazai"]
	if !ok {
		t.Fatalf("session config has no fazai agent")
	}
	if fazaiAgent.System != systemPromptWithSuffix("opencode test suffix") {
		t.Errorf("fazai system prompt does not use shared prompt and suffix")
	}
	if fazaiAgent.Mode != "primary" || fazaiAgent.Hidden {
		t.Errorf("fazai agent mode/hidden = %q/%v", fazaiAgent.Mode, fazaiAgent.Hidden)
	}
	if !reflect.DeepEqual(fazaiAgent.Permissions, wantPermission) {
		t.Errorf("fazai agent permissions = %#v", fazaiAgent.Permissions)
	}
	// v2.5's built-in visible primary agents are exactly build and plan: agent.ts makes build
	// primary, makes compaction/title/summary primary but hidden, and makes general/explore
	// subagents; plan.ts makes plan primary and does not hide it. External plugins are absent.
	for _, name := range []string{"build", "general", "explore", "plan"} {
		if agent, ok := cfg.Agents[name]; !ok || !agent.Hidden {
			t.Errorf("built-in agent %q hidden = %v, present %v", name, agent.Hidden, ok)
		}
	}
	if len(cfg.MCP.Servers) != 1 {
		t.Fatalf("mcp servers = %d, want exactly fazai", len(cfg.MCP.Servers))
	}
	server, ok := cfg.MCP.Servers["fazai"]
	if !ok {
		t.Fatalf("fazai MCP server missing")
	}
	if server.Type != "local" || server.Protocol != "legacy" || server.CodeMode || server.Pool {
		t.Errorf("MCP type/protocol/codemode/pool = %q/%q/%v/%v", server.Type, server.Protocol, server.CodeMode, server.Pool)
	}
	if !reflect.DeepEqual(server.Command, []string{f.mcpPath, "mcp"}) {
		t.Errorf("MCP command = %#v", server.Command)
	}
	if server.Cwd != spec.cwd {
		t.Errorf("MCP cwd = %q, want %q", server.Cwd, spec.cwd)
	}
	wantMCPEnv := map[string]string{"FAZAI_SOCKET": testOpenCodeSocket, "FAZAI_MCP_SESSION": testOpenCodeCapability}
	if !reflect.DeepEqual(server.Environment, wantMCPEnv) {
		t.Errorf("MCP environment = %#v", server.Environment)
	}
	wantTimeout := map[string]int{"startup": openCodeMCPStartupMS, "catalog": openCodeMCPCatalogMS, "execution": openCodeMCPExecutionMS}
	if !reflect.DeepEqual(server.Timeout, wantTimeout) {
		t.Errorf("MCP timeout = %#v", server.Timeout)
	}
	// Media flag evidence: v2.5 packages/core/src/session/blob.ts uses media_blob only to move
	// inline user/tool data: media into the SQLite blob table and explicitly keeps media inline when
	// the flag is off; packages/core/src/tool/mcp.ts converts accepted MCP image parts directly to
	// data: file content independent of that flag; packages/tui/src/config/flag.ts uses rich_media
	// only for TUI display/attachments. Neither flag gates ACP MCP screenshot image content.
	for _, flag := range []string{
		"all_flags", "todo", "media_blob", "artifacts", "console_watches", "full_codemode", "codemode_repl",
		"codemode_agents", "machines", "machine_relays", "home_memory", "project_overlay", "opencode_api", "mcp_skills",
		"compaction_jobs", "sqlite_fts", "google_ai_plan", "browser_stream_tunnel", "rich_media", "mcp_apps", "video_generate", "image_generate",
	} {
		if value, ok := cfg.Experimental[flag]; !ok || value != false {
			t.Errorf("experimental.%s = %#v, present %v; want false", flag, value, ok)
		}
	}

	// Phase-policy evidence: v2.5 server/src/handlers/integration.ts:26-31,63-67 filters
	// integration.connect-denied integrations out of integration.list; server/src/handlers/
	// credential.ts:30-36 nevertheless requires integration.connect for every credential.create,
	// using exactly the payload integrationID as the resource. Hence reads omit the statement,
	// import gets literal scoped exceptions, and the ACP session keeps the blanket deny.
	readPolicies := readOpenCodeAuthPolicies(t, readConfigPath)
	wantReadPolicies := []openCodeRuleProbe{
		{Action: "tool.use", Resource: "*", Effect: "deny"},
		{Action: "plugin.use", Resource: "*", Effect: "deny"},
		{Action: "skill.use", Resource: "*", Effect: "deny"},
		{Action: "mcp.use", Resource: "*", Effect: "deny"},
		{Action: "websearch.use", Resource: "*", Effect: "deny"},
	}
	if !reflect.DeepEqual(readPolicies, wantReadPolicies) {
		t.Errorf("read-only auth policies = %#v, want shared metadata policy with no integration.connect statement", readPolicies)
	}
	readRaw, err := os.ReadFile(readConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(readRaw) != openCodeCatalogConfig {
		t.Errorf("read-only auth config does not reuse shared openCodeCatalogConfig")
	}
	importPolicies := readOpenCodeAuthPolicies(t, importConfigPath)
	wantImportPolicies := append(append([]openCodeRuleProbe{}, wantReadPolicies...),
		openCodeRuleProbe{Action: "integration.connect", Resource: "*", Effect: "deny"},
		openCodeRuleProbe{Action: "integration.connect", Resource: "anthropic", Effect: "allow"},
	)
	if !reflect.DeepEqual(importPolicies, wantImportPolicies) {
		t.Errorf("import auth policies = %#v, want scoped literal connect exception", importPolicies)
	}
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "anthropic"); got != "allow" {
		t.Errorf("selected integration connect effect = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "openai"); got != "deny" {
		t.Errorf("unselected integration connect effect = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.connect", "anthropic"); got != "deny" {
		t.Errorf("ACP selected integration connect effect = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.connect", "openai"); got != "deny" {
		t.Errorf("ACP unselected integration connect effect = %q, want deny", got)
	}
	for path, mode := range map[string]os.FileMode{
		filepath.Join(root, "config", "opencode.json"): 0o600,
		readConfigPath:   0o600,
		importConfigPath: 0o600,
		wantPrivateDB:    0o600,
	} {
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Mode().IsRegular() || st.Mode().Perm() != mode {
			t.Errorf("%s mode = %v", path, st.Mode())
		}
	}

	combined := string(configRaw) + strings.Join(spec.args, "\x00") + strings.Join(spec.env, "\x00")
	checkNoSecrets(t, "session config/argv/env", combined, testOpenCodeAuthSecrets...)
	checkNoSecrets(t, "session config/argv/env", combined, testOpenCodeHostileConfig, testOpenCodeHostilePlugin, testOpenCodeHostileSkill)
	if strings.Contains(strings.Join(spec.args, "\x00")+strings.Join(spec.env, "\x00"), testOpenCodeCapability) {
		t.Errorf("session capability appears in ACP argv/env instead of only the MCP server environment")
	}

	if err := spec.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("private root still exists after cleanup: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
}

func TestPrepareOpenCodeLaunchEmptyModelSelectsCatalogDefault(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	opts := f.options()
	opts.Model = ""
	catalog := openCodeTestCatalog(t, "anthropic/claude-sonnet-4-5")
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch with empty model and frozen effort: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("spec model = %q, want selected catalog default", spec.model)
	}
	if spec.effort != "high" {
		t.Errorf("effort = %q, want high retained for ACP validation", spec.effort)
	}
	if len(state.calls) != 4 {
		t.Fatalf("calls = %d, want version/export/import/private list", len(state.calls))
	}
	wantExport := []string{f.exePath, "auth", "export", "anthropic", "--standalone", "--log-level", "none"}
	if !reflect.DeepEqual(state.calls[1].argv, wantExport) {
		t.Errorf("export argv = %#v, want scoped selected provider %#v", state.calls[1].argv, wantExport)
	}
	var imported []struct {
		ID            string `json:"id"`
		IntegrationID string `json:"integrationID"`
	}
	if err := json.Unmarshal(state.calls[2].stdinCopy, &imported); err != nil {
		t.Fatal(err)
	}
	if len(imported) != 2 || imported[0].ID != "cred_oauth" || imported[1].ID != "cred_plan" {
		t.Fatalf("default-selected import credentials = %#v, want only scoped anthropic key/oauth credentials", imported)
	}
	for _, entry := range imported {
		if entry.IntegrationID != "anthropic" {
			t.Errorf("default-selected import contains unscoped integration %q", entry.IntegrationID)
		}
	}
	_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
	if cfg.Model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("config model = %q, want selected catalog default", cfg.Model)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "anthropic"); got != "allow" {
		t.Errorf("selected provider.use = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "openai"); got != "deny" {
		t.Errorf("unselected provider.use = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", "anthropic"); got != "allow" {
		t.Errorf("selected integration.use = %q, want allow", got)
	}
	root := filepath.Dir(spec.cwd)
	importPolicies := readOpenCodeAuthPolicies(t, filepath.Join(root, "auth-import-config", "opencode.json"))
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "anthropic"); got != "allow" {
		t.Errorf("anthropic import connect = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "openai"); got != "deny" {
		t.Errorf("unselected import connect = %q, want deny", got)
	}
	allows := 0
	for _, policy := range importPolicies {
		if policy.Action == "integration.connect" && policy.Effect == "allow" {
			allows++
			if policy.Resource != "anthropic" {
				t.Errorf("unexpected import connect allow resource %q", policy.Resource)
			}
		}
	}
	if allows != 1 {
		t.Errorf("import connect allows = %d, want exactly the selected provider integration", allows)
	}
}

func TestPrepareOpenCodeLaunchExplicitVariantKeepsFullSpecModel(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	opts := f.options()
	opts.Model = "anthropic/claude-sonnet-4-5#fast"
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch explicit variant: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != "anthropic/claude-sonnet-4-5#fast" {
		t.Errorf("spec model = %q, want exact full requested variant", spec.model)
	}
	_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
	if cfg.Model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("config model = %q, want verified catalog base without unverified variant", cfg.Model)
	}
}

func TestPrepareOpenCodeLaunchFallbackSelectsDifferentVisionBase(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	opts := f.options()
	opts.Model = ""
	opts.OpenCodeFallbackFrom = "anthropic/claude-sonnet-4-5#fast"
	catalog := openCodeTestCatalog(t, "anthropic/claude-sonnet-4-5", "openai/gpt-5")
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch fallback: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != "openai/gpt-5" {
		t.Errorf("fallback spec model = %q, want first different vision base", spec.model)
	}
	wantExport := []string{f.exePath, "auth", "export", "openai", "--standalone", "--log-level", "none"}
	gotExport := []string{"<missing>"}
	if len(state.calls) >= 2 {
		gotExport = state.calls[1].argv
	}
	if !reflect.DeepEqual(gotExport, wantExport) {
		t.Fatalf("fallback export argv = %#v, want scoped alternative provider %#v", gotExport, wantExport)
	}
}

func TestPrepareOpenCodeLaunchCatalogSelectionFailuresBeforeAnyEffect(t *testing.T) {
	staticCatalog := func(ids ...string) openCodeCatalogResolver {
		return func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) {
			models := make([]core.ModelInfo, 0, len(ids))
			for _, id := range ids {
				models = append(models, core.ModelInfo{ID: id, Name: id})
			}
			return models, nil
		}
	}
	genericCause := errors.New("catalog backend unavailable")
	groupCause := errors.Join(errors.New("catalog process failed"), &tools.GroupKillError{Err: errors.New("kill failed")})
	for _, tc := range []struct {
		name        string
		model       string
		fallback    string
		catalog     openCodeCatalogResolver
		want        string
		exact       bool
		typedModel  bool
		typedCheck  func(error) bool
		ordinaryErr bool
	}{
		{
			name:       "explicit model absent from image catalog",
			model:      "openai/gpt-5#fast",
			catalog:    staticCatalog("anthropic/claude-sonnet-4-5"),
			want:       "is not in the image-capable catalog",
			typedModel: true,
		},
		{
			name:        "empty positive vision catalog",
			catalog:     staticCatalog(),
			want:        openCodeNoVisionModelMessage,
			exact:       true,
			ordinaryErr: true,
		},
		{
			name:        "fallback excludes every positive vision base",
			fallback:    "anthropic/claude-sonnet-4-5#fast",
			catalog:     staticCatalog("anthropic/claude-sonnet-4-5"),
			want:        openCodeNoVisionModelMessage,
			exact:       true,
			ordinaryErr: true,
		},
		{
			name:    "generic catalog failure preserves identity",
			catalog: func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) { return nil, genericCause },
			want:    genericCause.Error(),
			typedCheck: func(err error) bool {
				return err == genericCause
			},
			ordinaryErr: true,
		},
		{
			name: "catalog cancellation preserves typed identity",
			catalog: func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) {
				return nil, errors.Join(context.Canceled, errors.New("catalog canceled"))
			},
			want: "catalog canceled",
			typedCheck: func(err error) bool {
				return errors.Is(err, context.Canceled)
			},
			ordinaryErr: true,
		},
		{
			name:    "catalog group kill preserves typed identity",
			catalog: func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) { return nil, groupCause },
			want:    "catalog process failed",
			typedCheck: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
			ordinaryErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			opts := f.options()
			opts.Model = tc.model
			opts.OpenCodeFallbackFrom = tc.fallback
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), tc.catalog)
			if err == nil {
				t.Fatal("prepare succeeded, want catalog selection failure")
			}
			if tc.exact && err.Error() != tc.want {
				t.Errorf("err = %q, want exact %q", err, tc.want)
			}
			if !tc.exact && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want %q", err, tc.want)
			}
			if tc.typedModel && !errors.Is(err, ErrModelUnavailable) {
				t.Errorf("err = %v, want ErrModelUnavailable", err)
			}
			if tc.ordinaryErr && errors.Is(err, ErrModelUnavailable) && !tc.typedModel {
				t.Errorf("ordinary catalog failure %v must not match ErrModelUnavailable", err)
			}
			if tc.typedCheck != nil && !tc.typedCheck(err) {
				t.Errorf("err = %v, want original catalog error identity", err)
			}
			if len(state.calls) != 0 {
				t.Errorf("process calls = %d, want zero before catalog selection succeeds", len(state.calls))
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("catalog failure changed source DB: %q, %v", sourceAfter, readErr)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchCatalogLateCancelBeforeAnyEffect(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	ctx, cancel := context.WithCancel(context.Background())
	catalog := func(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
		cancel()
		return []core.ModelInfo{{ID: "anthropic/claude-sonnet-4-5", Name: "Sonnet"}}, nil
	}
	_, err := prepareOpenCodeLaunchWithCatalog(ctx, f.options(), state.run(t), catalog)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context cancellation after catalog response", err)
	}
	if len(state.calls) != 0 {
		t.Errorf("process calls = %d, want zero after late cancellation", len(state.calls))
	}
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchCatalogReceivesResolvedExecutableAndExactEnv(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{name: "copied custom env", env: []string{"PATH=/custom-bin", "XDG_RUNTIME_DIR=/ignored"}},
		{name: "explicit empty env", env: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			stop := errors.New("stop after catalog dependency capture")
			var gotExe string
			var gotEnv []string
			gotKind := core.AgentKind("")
			catalog := func(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
				gotExe = deps.opencodeExe
				gotEnv = deps.env
				gotKind = kind
				return nil, stop
			}
			opts := f.options()
			opts.Env = tc.env
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
			if err != stop {
				t.Fatalf("err = %v, want sentinel catalog stop", err)
			}
			if gotKind != core.AgentOpenCode {
				t.Errorf("catalog kind = %q, want %q", gotKind, core.AgentOpenCode)
			}
			if gotExe != f.exePath {
				t.Errorf("catalog executable = %q, want exactly resolved %q", gotExe, f.exePath)
			}
			if gotEnv == nil {
				t.Fatal("catalog env is nil, losing an explicit empty environment")
			}
			if !reflect.DeepEqual(gotEnv, tc.env) {
				t.Errorf("catalog env = %#v, want exact base environment %#v", gotEnv, tc.env)
			}
			if len(state.calls) != 0 {
				t.Errorf("process calls = %d, want zero for sentinel catalog failure", len(state.calls))
			}
		})
	}
}

func testOpenCodeModellessState(t *testing.T, f *openCodeTestFixture) *openCodeRunnerState {
	t.Helper()
	state := newOpenCodeRunnerState()
	state.exportPayload = testOpenCodeModellessExportPayload
	state.sourceDB = f.sourceDB
	state.registered = testOpenCodeModellessRegisteredIntegrations()
	state.sourceListPayload = testOpenCodeModellessSourceList
	return state
}

func testOpenCodeExportWithout(t *testing.T, payload, id string) string {
	t.Helper()
	var entries []map[string]any
	if err := json.Unmarshal([]byte(payload), &entries); err != nil {
		t.Fatal(err)
	}
	kept := entries[:0]
	for _, entry := range entries {
		if entry["id"] != id {
			kept = append(kept, entry)
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func testOpenCodeExportWithDuplicate(t *testing.T, payload, id string) string {
	t.Helper()
	var entries []map[string]any
	if err := json.Unmarshal([]byte(payload), &entries); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry["id"] == id {
			entries = append(entries, entry)
			break
		}
	}
	out, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPrepareOpenCodeLaunchDefaultMuseRealV25AuthShape(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := testOpenCodeModellessState(t, f)
	opts := f.options()
	opts.Model = ""
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch default Muse real v2.5 auth shape: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != openCodeProvenVisionModel {
		t.Errorf("spec model = %q, want proven Muse default %q", spec.model, openCodeProvenVisionModel)
	}

	if len(state.calls) != 5 {
		t.Fatalf("calls = %d, want version/source list/export/import/private list", len(state.calls))
	}
	for i, want := range [][]string{
		{f.exePath, "--version"},
		{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "export", "opencode", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "import", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"},
	} {
		if !reflect.DeepEqual(state.calls[i].argv, want) {
			t.Errorf("call %d argv = %#v, want %#v", i, state.calls[i].argv, want)
		}
	}
	if parseEnv(t, state.calls[1].env)["OPENCODE_DB"] != f.sourceDB {
		t.Errorf("source visibility list did not use the source DB")
	}

	var imported []struct {
		ID            string `json:"id"`
		IntegrationID string `json:"integrationID"`
		Active        bool   `json:"active"`
	}
	if err := json.Unmarshal(state.calls[3].stdinCopy, &imported); err != nil {
		t.Fatalf("import stdin is not credential JSON: %v", err)
	}
	wantIDs := []string{"cred_opencode_suprema", "cred_opencode_default"}
	if len(imported) != len(wantIDs) {
		t.Fatalf("imported credential count = %d, want scoped Console stored count %d", len(imported), len(wantIDs))
	}
	wantActive := map[string]bool{
		"cred_opencode_suprema": false,
		"cred_opencode_default": true,
	}
	for i, entry := range imported {
		if entry.ID != wantIDs[i] {
			t.Errorf("imported credential %d = %q, want %q", i, entry.ID, wantIDs[i])
		}
		if entry.Active != wantActive[entry.ID] {
			t.Errorf("imported credential %q active = %v, want exported selection preserved", entry.ID, entry.Active)
		}
		if entry.IntegrationID != "opencode" {
			t.Errorf("imported credential %q integration = %q, want scoped Console integration", entry.ID, entry.IntegrationID)
		}
	}
	checkNoSecrets(t, "default Muse import stdin", string(state.calls[3].stdinCopy), testOpenCodeStaleKeySecret)
	requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireZeroed(t, "auth import stdin", state.calls[3].stdinLive)

	importPolicies := readOpenCodeAuthPolicies(t, filepath.Join(filepath.Dir(spec.cwd), "auth-import-config", "opencode.json"))
	allowed := map[string]bool{}
	for _, policy := range importPolicies {
		if policy.Action == "integration.connect" && policy.Effect == "allow" {
			allowed[policy.Resource] = true
		}
	}
	if !allowed["opencode"] {
		t.Errorf("selected Console integration has no exact import connect allow")
	}
	if len(allowed) != 1 {
		t.Errorf("import connect allow identities = %#v, want exactly the scoped Console integration", allowed)
	}
	if allowed["retired-provider"] {
		t.Errorf("unregistered stale integration received an import connect allow")
	}

	_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
	if cfg.Model != openCodeProvenVisionModel {
		t.Errorf("config model = %q, want proven Muse default %q", cfg.Model, openCodeProvenVisionModel)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode-go"); got != "allow" {
		t.Errorf("selected provider.use = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode"); got != "deny" {
		t.Errorf("credential integration as provider.use = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", "opencode"); got != "allow" {
		t.Errorf("resolved integration.use = %q, want allow", got)
	}

	var privateList []struct {
		ID          string `json:"id"`
		Connections []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"connections"`
	}
	if err := json.Unmarshal([]byte(state.listDynamic), &privateList); err != nil {
		t.Fatalf("fake private auth list is malformed: %v", err)
	}
	for _, integration := range privateList {
		if integration.ID == "opencode" {
			if len(integration.Connections) != 2 || integration.Connections[0].ID != "cred_opencode_default" || integration.Connections[1].ID != "cred_opencode_suprema" {
				t.Errorf("opencode private connection order = %#v, want active Default then Suprema", integration.Connections)
			}
		}
		if integration.ID == "opencode-go" || integration.ID == "kimi-code-plan-global" || integration.ID == "kimi-code-plan-cn" {
			t.Errorf("env-only integration %q appeared in the stored-only private auth list", integration.ID)
		}
		if integration.ID == "openai" || integration.ID == "zai-coding-plan" || integration.ID == "retired-provider" {
			t.Errorf("unscoped integration %q appeared in the scoped private auth list", integration.ID)
		}
		for _, connection := range integration.Connections {
			if connection.Type == "env" {
				t.Errorf("environment connection reached the stored-only private auth list")
			}
		}
	}
}

func TestPrepareOpenCodeLaunchOpenCodeGoScopesCredentialIntegration(t *testing.T) {
	consoleSource := `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"env","name":"OPENCODE_API_KEY"}]},
		{"id":"opencode","name":"OpenCode","connections":[{"type":"credential","id":"cred_opencode_console","label":"Console","method":"oauth"}]},
		{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
	]`
	consoleCredential := `{"id":"cred_opencode_console","integrationID":"opencode","label":"Console","active":true,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800000}}`
	otherCredential := `{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}`
	directCredential := `{"id":"cred_go_direct","integrationID":"opencode-go","label":"Direct","active":true,"value":{"type":"key","key":"` + testOpenCodeGoKeySecret + `"}}`
	inactiveConsoleCredential := `{"id":"cred_console_inactive","integrationID":"opencode","label":"Inactive Console","active":false,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800000}}`
	directSource := `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"credential","id":"cred_go_direct","label":"Direct","method":"key"}]},
		{"id":"opencode","name":"OpenCode","connections":[
			{"type":"credential","id":"cred_console_external","label":"external","method":"external"},
			{"type":"credential","id":"cred_console_inactive","label":"Inactive Console","method":"oauth"}
		]}
	]`
	bothSource := `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"credential","id":"cred_go_direct","label":"Direct","method":"key"}]},
		{"id":"opencode","name":"OpenCode","connections":[{"type":"credential","id":"cred_opencode_console","label":"Console","method":"oauth"}]}
	]`

	cases := []struct {
		name              string
		sourceList        string
		exportPayload     string
		wantIntegration   string
		wantImportedIDs   []string
		wantAbsentSecrets []string
	}{
		{
			name:              "active Console oauth selects opencode integration",
			sourceList:        consoleSource,
			exportPayload:     `[` + consoleCredential + `,` + otherCredential + `]`,
			wantIntegration:   "opencode",
			wantImportedIDs:   []string{"cred_opencode_console"},
			wantAbsentSecrets: []string{testOpenCodeOtherKeySecret},
		},
		{
			name:              "direct Go key is preserved without active usable Console account",
			sourceList:        directSource,
			exportPayload:     `[` + directCredential + `,` + inactiveConsoleCredential + `]`,
			wantIntegration:   "opencode-go",
			wantImportedIDs:   []string{"cred_go_direct"},
			wantAbsentSecrets: []string{testOpenCodeRefreshSecret, testOpenCodeAccessSecret},
		},
		{
			name:              "active Console account wins over direct Go key",
			sourceList:        bothSource,
			exportPayload:     `[` + directCredential + `,` + consoleCredential + `]`,
			wantIntegration:   "opencode",
			wantImportedIDs:   []string{"cred_opencode_console"},
			wantAbsentSecrets: []string{testOpenCodeGoKeySecret},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = tc.sourceList
			state.exportPayload = tc.exportPayload
			opts := f.options()
			opts.Model = "opencode-go/muse-ember-1.1"
			spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err != nil {
				t.Fatalf("prepareOpenCodeLaunch opencode-go: %v", err)
			}
			t.Cleanup(func() { _ = spec.cleanup() })

			if len(state.calls) != 5 {
				t.Fatalf("calls = %d, want version/source list/export/import/private list", len(state.calls))
			}
			wantSource := []string{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"}
			if !reflect.DeepEqual(state.calls[1].argv, wantSource) {
				t.Errorf("source list argv = %#v, want %#v", state.calls[1].argv, wantSource)
			}
			if parseEnv(t, state.calls[1].env)["OPENCODE_DB"] != f.sourceDB {
				t.Errorf("source list did not use the source DB")
			}
			wantExport := []string{f.exePath, "auth", "export", tc.wantIntegration, "--standalone", "--log-level", "none"}
			if !reflect.DeepEqual(state.calls[2].argv, wantExport) {
				t.Errorf("export argv = %#v, want resolved integration %#v", state.calls[2].argv, wantExport)
			}

			var imported []struct {
				ID            string `json:"id"`
				IntegrationID string `json:"integrationID"`
			}
			if err := json.Unmarshal(state.calls[3].stdinCopy, &imported); err != nil {
				t.Fatalf("import stdin is not credential JSON: %v", err)
			}
			if len(imported) != len(tc.wantImportedIDs) {
				t.Fatalf("imported credentials = %#v, want exact IDs %#v", imported, tc.wantImportedIDs)
			}
			for i, wantID := range tc.wantImportedIDs {
				if imported[i].ID != wantID || imported[i].IntegrationID != tc.wantIntegration {
					t.Errorf("imported credential %d = %q/%q, want %q/%q", i, imported[i].ID, imported[i].IntegrationID, wantID, tc.wantIntegration)
				}
			}
			checkNoSecrets(t, "opencode-go import stdin", string(state.calls[3].stdinCopy), tc.wantAbsentSecrets...)
			requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
			requireZeroed(t, "auth export stdout", state.exportLive)
			requireZeroed(t, "auth import stdin", state.calls[3].stdinLive)

			_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
			if cfg.Model != "opencode-go/muse-ember-1.1" {
				t.Errorf("config model = %q, want requested provider/model preserved", cfg.Model)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode-go"); got != "allow" {
				t.Errorf("requested provider.use effect = %q, want allow", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode"); got != "deny" {
				t.Errorf("unrequested provider.use effect = %q, want deny", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", tc.wantIntegration); got != "allow" {
				t.Errorf("resolved bare integration.use effect = %q, want allow", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", tc.wantIntegration+"#acct"); got != "allow" {
				t.Errorf("resolved account integration.use effect = %q, want allow", got)
			}
			otherIntegration := "opencode"
			if tc.wantIntegration == "opencode" {
				otherIntegration = "opencode-go"
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", otherIntegration); got != "deny" {
				t.Errorf("unresolved bare integration.use effect = %q, want deny", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", otherIntegration+"#acct"); got != "deny" {
				t.Errorf("unresolved account integration.use effect = %q, want deny", got)
			}

			importPolicies := readOpenCodeAuthPolicies(t, filepath.Join(filepath.Dir(spec.cwd), "auth-import-config", "opencode.json"))
			var allows []string
			for _, policy := range importPolicies {
				if policy.Action == "integration.connect" && policy.Effect == "allow" {
					allows = append(allows, policy.Resource)
				}
			}
			if !reflect.DeepEqual(allows, []string{tc.wantIntegration}) {
				t.Errorf("import connect allows = %#v, want exactly %#v", allows, []string{tc.wantIntegration})
			}
		})
	}
}

func TestPrepareOpenCodeLaunchOpenCodeGoEnvOnlyHasNoStoredLoginTyped(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.sourceListPayload = `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"env","name":"OPENCODE_API_KEY"}]},
		{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
	]`
	state.exportPayload = `[{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}]`
	opts := f.options()
	opts.Model = "opencode-go/muse-ember-1.1"
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil {
		t.Fatal("prepare succeeded, want typed missing-credential error")
	}
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("err = %v, want errors.Is ErrModelUnavailable", err)
	}
	var unavailable *ModelUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("err = %v, want *ModelUnavailableError", err)
	}
	if unavailable.Model != opts.Model {
		t.Errorf("ModelUnavailableError.Model = %q, want original %q", unavailable.Model, opts.Model)
	}
	for _, want := range []string{"provider opencode-go", "no stored usable credential", "integration opencode-go"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("typed error %q does not contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "OPENCODE_API_KEY") {
		t.Errorf("typed error %q contains environment metadata", err)
	}
	if len(state.calls) != 3 {
		t.Fatalf("calls = %d, want version/source list/export; classification must reuse redacted metadata", len(state.calls))
	}
	wantExport := []string{f.exePath, "auth", "export", "opencode-go", "--standalone", "--log-level", "none"}
	if !reflect.DeepEqual(state.calls[2].argv, wantExport) {
		t.Errorf("export argv = %#v, want direct Go integration %#v", state.calls[2].argv, wantExport)
	}
	for _, call := range state.calls {
		if len(call.argv) >= 3 && call.argv[1] == "auth" && call.argv[2] == "import" {
			t.Fatal("auth import ran without a stored usable credential")
		}
	}
	checkNoSecrets(t, "typed opencode-go error", err.Error(), testOpenCodeAuthSecrets...)
	requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchOpenCodeGoMalformedSourceListStaysOrdinary(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.sourceListPayload = `[{"id":"opencode-go"`
	opts := f.options()
	opts.Model = "opencode-go/muse-ember-1.1"
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "auth list") {
		t.Fatalf("err = %v, want malformed source auth list failure", err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Errorf("malformed source metadata must not match ErrModelUnavailable: %v", err)
	}
	if len(state.calls) != 2 {
		t.Errorf("calls = %d, want version/source list only; export must not start", len(state.calls))
	}
	checkNoSecrets(t, "malformed opencode-go source error", err.Error(), testOpenCodeAuthSecrets...)
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchOpenCodeGoRejectsUnrelatedExportWithoutFallback(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.sourceListPayload = `[
		{"id":"opencode","name":"OpenCode","connections":[{"type":"credential","id":"cred_opencode_console","label":"Console","method":"oauth"}]},
		{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
	]`
	state.exportPayload = `[{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}]`
	opts := f.options()
	opts.Model = "opencode-go/muse-ember-1.1"
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "does not match source auth metadata") {
		t.Fatalf("err = %v, want source/export metadata mismatch", err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Errorf("unrelated export must not silently become a model fallback: %v", err)
	}
	if len(state.calls) != 3 {
		t.Errorf("calls = %d, want version/source list/export only; import must not start", len(state.calls))
	}
	checkNoSecrets(t, "unrelated export error", err.Error(), testOpenCodeAuthSecrets...)
	requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchOpenCodeGoSourceListTypedFailures(t *testing.T) {
	cases := []struct {
		name  string
		cause error
		check func(error) bool
	}{
		{
			name:  "context canceled",
			cause: errors.Join(context.Canceled, errors.New("raw "+testOpenCodeSourceMarker)),
			check: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			name:  "group kill failure",
			cause: errors.Join(errors.New("raw "+testOpenCodeSourceMarker), &tools.GroupKillError{Err: errors.New("kill " + testOpenCodeSourceMarker)}),
			check: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = testOpenCodeSourceOtherUsable
			baseRun := state.run(t)
			listAttempts := 0
			run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
				if isOpenCodeAuthCall(c, "list") && parseEnv(t, c.Env)["OPENCODE_DB"] == f.sourceDB {
					listAttempts++
					return tools.CmdResult{Stdout: []byte(testOpenCodeAccessSecret), Stderr: []byte(testOpenCodeRefreshSecret)}, tc.cause
				}
				return baseRun(ctx, c)
			}
			opts := f.options()
			opts.Model = "opencode-go/muse-ember-1.1"
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, run, openCodeTestCatalog(t))
			if err == nil {
				t.Fatal("prepare succeeded, want source list failure")
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("source list failure %v must not match ErrModelUnavailable", err)
			}
			if !tc.check(err) {
				t.Errorf("err = %v, want original typed failure preserved", err)
			}
			if len(state.calls) != 1 {
				t.Errorf("recorded calls = %d, want version only; failed metadata probe must not export", len(state.calls))
			}
			if listAttempts != 1 {
				t.Errorf("source list attempts = %d, want exactly one; failed metadata must not be retried", listAttempts)
			}
			for _, raw := range []string{testOpenCodeSourceMarker, testOpenCodeAccessSecret, testOpenCodeRefreshSecret} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q contains raw metadata or secret %q", err, raw)
				}
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}
}

func TestPrepareOpenCodeLaunchModellessSourceListFailureDoesNotExport(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := testOpenCodeModellessState(t, f)
	stdout := []byte("partial " + testOpenCodeAccessSecret)
	stderr := []byte("failure " + testOpenCodeRefreshSecret)
	state.sourceListResult = &tools.CmdResult{Stdout: stdout, Stderr: stderr, ExitCode: 7}
	opts := f.options()
	opts.Model = ""
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "source auth list failed with exit status 7") {
		t.Fatalf("err = %v, want source auth list failure", err)
	}
	checkNoSecrets(t, "source list failure error", err.Error(), testOpenCodeAuthSecrets...)
	requireZeroed(t, "failed source auth list stdout", stdout)
	requireZeroed(t, "failed source auth list stderr", stderr)
	if len(state.calls) != 2 {
		t.Fatalf("calls = %d, want version/source list only; export must not start", len(state.calls))
	}
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
	if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
		t.Errorf("source list failure changed source DB: %q, %v", sourceAfter, readErr)
	}
}

func TestPrepareOpenCodeLaunchModellessRejectsSourceExportIdentityMismatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		{
			name: "visible credential missing from export",
			payload: testOpenCodeExportWithout(t,
				testOpenCodeModellessExportPayload, "cred_opencode_default"),
			want: "does not match source auth metadata",
		},
		{
			name: "visible credential duplicated in export",
			payload: testOpenCodeExportWithDuplicate(t,
				testOpenCodeModellessExportPayload, "cred_opencode_default"),
			want: "duplicate credential",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := testOpenCodeModellessState(t, f)
			state.exportPayload = tc.payload
			opts := f.options()
			opts.Model = ""
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			for _, call := range state.calls {
				if len(call.argv) >= 3 && call.argv[1] == "auth" && call.argv[2] == "import" {
					t.Fatalf("auth import ran despite source/export identity mismatch")
				}
			}
			checkNoSecrets(t, "identity mismatch error", err.Error(), testOpenCodeAuthSecrets...)
			requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
			requireZeroed(t, "auth export stdout", state.exportLive)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}
}

func openCodeSessionLockHeld(t *testing.T, root string) bool {
	t.Helper()
	path := filepath.Join(root, openCodeSessionLockName)
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("session lock marker missing: %v", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("session lock marker mode = %v, want regular 0600", st.Mode())
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open session lock marker: %v", err)
	}
	defer unix.Close(fd)
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		return false
	}
	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("probe session lock: %v", err)
	}
	return true
}

func TestPrepareOpenCodeLaunchLocksBeforeAuthAndReleasesAfterCleanup(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	baseRun := state.run(t)
	calls := 0
	run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		root := filepath.Dir(c.Dir)
		if !openCodeSessionLockHeld(t, root) {
			t.Fatalf("call %d ran without the session root lock held", calls)
		}
		calls++
		return baseRun(ctx, c)
	}
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if calls != 4 {
		t.Errorf("locked calls = %d, want version/export/import/list", calls)
	}
	root := filepath.Dir(spec.cwd)
	if !openCodeSessionLockHeld(t, root) {
		t.Errorf("session root lock was released before cleanup")
	}
	if err := spec.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("private root still exists after cleanup: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
}

func TestPrepareOpenCodeLaunchFailureCleanupAndSanitizedErrors(t *testing.T) {
	secretOut := []byte("partial " + testOpenCodeAccessSecret)
	secretErr := []byte("failure " + testOpenCodeRefreshSecret)
	cases := []struct {
		name             string
		setup            func(*openCodeRunnerState)
		want             string
		usesSecretOutput bool
	}{
		{
			name: "version nonzero",
			setup: func(s *openCodeRunnerState) {
				s.versionResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 7}
			},
			want:             "version check failed",
			usesSecretOutput: true,
		},
		{
			name: "unstable version",
			setup: func(s *openCodeRunnerState) {
				s.versionOutput = "2.5.0-beta.1\n"
			},
			want: "isn't supported",
		},
		{
			name: "old version",
			setup: func(s *openCodeRunnerState) {
				s.versionOutput = "2.2.5\n"
			},
			want: "2.2.6 or newer",
		},
		{
			name: "export invalid json",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = `[{"id":`
			},
			want: "not valid credential JSON",
		},
		{
			name: "export no scoped login",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = `[]`
			},
			want: "no stored OpenCode login",
		},
		{
			name: "export nonzero",
			setup: func(s *openCodeRunnerState) {
				s.exportResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 9}
			},
			want:             "auth export failed",
			usesSecretOutput: true,
		},
		{
			name: "import nonzero",
			setup: func(s *openCodeRunnerState) {
				s.importResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 10}
			},
			want:             "auth import failed",
			usesSecretOutput: true,
		},
		{
			name: "import did not write credentials",
			setup: func(s *openCodeRunnerState) {
				s.createDB = false
			},
			want: "credential count does not match",
		},
		{
			name: "private db wrong mode",
			setup: func(s *openCodeRunnerState) {
				s.dbMode = 0o644
			},
			want: "private login database has mode",
		},
		{
			name: "auth list nonzero",
			setup: func(s *openCodeRunnerState) {
				s.listResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 11}
			},
			want:             "auth list failed",
			usesSecretOutput: true,
		},
		{
			name: "auth list malformed",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":`
			},
			want: "auth list is not valid metadata JSON",
		},
		{
			name: "auth list missing credential",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"}]}]`
			},
			want: "credential count does not match",
		},
		{
			name: "auth list unexpected credential",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},{"type":"credential","id":"cred_plan","label":"backup plan","method":"key"},{"type":"credential","id":"cred_extra","label":"extra","method":"key"}]}]`
			},
			want: "unexpected credential metadata",
		},
		{
			name: "auth list wrong credential method",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},{"type":"credential","id":"cred_plan","label":"backup plan","method":"oauth"}]}]`
			},
			want: "unexpected credential metadata",
		},
		{
			name: "auth list env connection",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},{"type":"credential","id":"cred_plan","label":"backup plan","method":"key"},{"type":"env","name":"ANTHROPIC_API_KEY"}]}]`
			},
			want: "environment credential",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			copy(secretOut, "partial "+testOpenCodeAccessSecret)
			copy(secretErr, "failure "+testOpenCodeRefreshSecret)
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			tc.setup(state)
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("prepare succeeded, want failure containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("auth/process failure %v must not match ErrModelUnavailable", err)
			}
			checkNoSecrets(t, "failure error", err.Error(), testOpenCodeAuthSecrets...)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("failure changed source DB: %q, %v", sourceAfter, readErr)
			}
			if tc.usesSecretOutput {
				requireZeroed(t, "version/export/import stdout override", secretOut)
				requireZeroed(t, "version/export/import stderr override", secretErr)
			}
			for _, call := range state.calls {
				requireZeroed(t, "stdin after failure", call.stdinLive)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchInvalidModelShapeIsTypedUnavailable(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  string
	}{
		{model: "anthropic", want: "must be provider/model"},
		{model: "/model", want: "must be provider/model"},
		{model: "provider/", want: "must be provider/model"},
		{model: "provider/model#", want: "invalid OpenCode model variant"},
		{model: "provider/model#x#y", want: "invalid OpenCode model variant"},
		{model: "evil*/model", want: "safe integration ID"},
		{model: "-provider/model", want: "invalid OpenCode model reference"},
		{model: "provider/model x", want: "invalid OpenCode model reference"},
	} {
		t.Run(strconv.Quote(tc.model), func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			opts := f.options()
			opts.Model = tc.model
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("invalid model %q was accepted", tc.model)
			}
			if !errors.Is(err, ErrModelUnavailable) {
				t.Errorf("err = %v, want errors.Is ErrModelUnavailable for invalid shape", err)
			}
			var unavailable *ModelUnavailableError
			if !errors.As(err, &unavailable) {
				t.Errorf("err = %v, want *ModelUnavailableError", err)
			} else {
				if unavailable.Model != tc.model {
					t.Errorf("ModelUnavailableError.Model = %q, want original %q", unavailable.Model, tc.model)
				}
				if unavailable.Err == nil {
					t.Errorf("ModelUnavailableError.Err is nil, want generic shape reason")
				}
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %q does not contain generic reason %q", err, tc.want)
			}
			if len(state.calls) != 0 {
				t.Errorf("process calls = %d, want zero for invalid model shape", len(state.calls))
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}
}

func isOpenCodeAuthCall(c tools.Cmd, verb string) bool {
	return len(c.Argv) >= 3 && c.Argv[1] == "auth" && c.Argv[2] == verb
}

func requireOpenCodeSourceProbeCall(t *testing.T, f *openCodeTestFixture, state *openCodeRunnerState) {
	t.Helper()
	if len(state.calls) != 3 {
		t.Fatalf("calls = %d, want version/export/source auth list", len(state.calls))
	}
	call := state.calls[2]
	wantArgv := []string{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"}
	if !reflect.DeepEqual(call.argv, wantArgv) {
		t.Errorf("source auth list argv = %#v, want %#v", call.argv, wantArgv)
	}
	if call.maxOutput != openCodeAuthMaxBytes || !call.reapGroup {
		t.Errorf("source auth list maxOutput/reapGroup = %d/%v", call.maxOutput, call.reapGroup)
	}
	env := parseEnv(t, call.env)
	if env["OPENCODE_DB"] != f.sourceDB {
		t.Errorf("source auth list OPENCODE_DB = %q, want source %q", env["OPENCODE_DB"], f.sourceDB)
	}
	root := filepath.Dir(call.dir)
	if !strings.HasPrefix(filepath.Base(root), openCodeSessionMemoryPrefix) {
		t.Errorf("source auth list root %q does not use the private prefix", root)
	}
	readConfigPath := filepath.Join(root, "auth-read-config", "opencode.json")
	if env["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "auth-read-config") || env["OPENCODE_CONFIG"] != readConfigPath {
		t.Errorf("source auth list config = %q/%q, want read-only auth config", env["OPENCODE_CONFIG_DIR"], env["OPENCODE_CONFIG"])
	}
}

func TestPrepareOpenCodeLaunchAbsentProviderModelIsTypedUnavailable(t *testing.T) {
	const otherProviderExport = `[{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}]`
	const selectedExternalExport = `[{"id":"cred_ext","integrationID":"anthropic","label":"external","active":true,"value":{"type":"external","methodID":"keychain"}}]`
	cases := []struct {
		name  string
		setup func(*openCodeRunnerState)
	}{
		{
			name: "export fails for absent provider",
			setup: func(s *openCodeRunnerState) {
				s.exportResult = &tools.CmdResult{ExitCode: 5}
				s.sourceListPayload = testOpenCodeSourceOtherUsable
			},
		},
		{
			name: "export returns only another provider",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = otherProviderExport
				s.sourceListPayload = testOpenCodeSourceOtherUsable
			},
		},
		{
			name: "selected integration only external",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = selectedExternalExport
				s.sourceListPayload = testOpenCodeSourceSelectedExternalOtherUsable
			},
		},
		{
			name: "selected integration only env",
			setup: func(s *openCodeRunnerState) {
				s.exportResult = &tools.CmdResult{ExitCode: 5}
				s.sourceListPayload = testOpenCodeSourceSelectedEnvOtherUsable
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			tc.setup(state)
			opts := f.options()
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("prepare succeeded, want typed missing-provider error")
			}
			if !errors.Is(err, ErrModelUnavailable) {
				t.Fatalf("err = %v, want errors.Is ErrModelUnavailable", err)
			}
			var unavailable *ModelUnavailableError
			if !errors.As(err, &unavailable) {
				t.Fatalf("err = %v, want *ModelUnavailableError", err)
			}
			if unavailable.Model != opts.Model {
				t.Errorf("ModelUnavailableError.Model = %q, want original %q", unavailable.Model, opts.Model)
			}
			if unavailable.Err == nil {
				t.Errorf("ModelUnavailableError.Err is nil, want generic provider reason")
			}
			requireOpenCodeSourceProbeCall(t, f, state)
			requireZeroed(t, "source auth list stdout", state.sourceListLive)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("source DB changed: %q, %v", sourceAfter, readErr)
			}
			for _, raw := range append([]string{testOpenCodeSourceMarker}, testOpenCodeAuthSecrets...) {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("typed error %q contains raw metadata or secret %q", err, raw)
				}
			}
		})
	}
}

func TestPrepareOpenCodeLaunchCleanupFailureDisablesModelFallback(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can traverse the chmodded cleanup victim")
	}
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.exportResult = &tools.CmdResult{ExitCode: 5}
	state.sourceListPayload = testOpenCodeSourceOtherUsable
	baseRun := state.run(t)
	var root string
	run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		if len(c.Argv) >= 3 && c.Argv[1] == "auth" && c.Argv[2] == "list" && parseEnv(t, c.Env)["OPENCODE_DB"] == f.sourceDB {
			root = filepath.Dir(c.Dir)
			// auth-read-config always holds its opencode.json before the probe runs, unlike the
			// session config directory which is written only after credential seeding succeeds.
			victim := filepath.Join(root, "auth-read-config")
			if err := os.Chmod(victim, 0); err != nil {
				t.Fatalf("chmod cleanup victim: %v", err)
			}
		}
		return baseRun(ctx, c)
	}
	restore := func() {
		if root == "" {
			return
		}
		_ = os.Chmod(filepath.Join(root, "auth-read-config"), 0o700)
		_ = os.RemoveAll(root)
	}
	t.Cleanup(restore)

	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
	if err == nil {
		t.Fatal("prepare succeeded, want missing-provider error with cleanup failure")
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("unproven prepare cleanup still permits stale-model fallback: %v", err)
	}
	var unavailable *ModelUnavailableError
	if errors.As(err, &unavailable) {
		t.Fatalf("unproven prepare cleanup retains typed model unavailable: %v", err)
	}
	if !strings.Contains(err.Error(), "no stored usable credential") || !strings.Contains(err.Error(), "provider anthropic") {
		t.Fatalf("prepare error lost safe missing-provider diagnostic: %v", err)
	}
	if !strings.Contains(err.Error(), "clean up OpenCode private session") || !errors.Is(err, unix.EACCES) {
		t.Fatalf("prepare error hides cleanup failure identity or context: %v", err)
	}
	if root == "" {
		t.Fatal("source probe did not expose the private root for the cleanup mutation")
	}
	if _, statErr := os.Lstat(root); statErr != nil {
		t.Fatalf("cleanup mutation did not leave an unproven private root: %v", statErr)
	}
	restore()
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchAbsentProviderOrdinaryFailures(t *testing.T) {
	cases := []struct {
		name   string
		source string
		setup  func(*openCodeRunnerState)
	}{
		{name: "selected usable refutes absence", source: testOpenCodeSourceSelectedAndOtherUsable},
		{name: "no other usable account", source: testOpenCodeSourceOtherExternalOnly},
		{name: "no stored accounts", source: `[]`},
		{name: "other account only env", source: testOpenCodeSourceOtherEnvOnly},
		{name: "malformed source list", source: `[{"id":"` + testOpenCodeSourceMarker},
		{name: "missing integration name", source: `[{"id":"openai","name":"","connections":[{"type":"credential","id":"c","label":"l","method":"key"}]}]`},
		{name: "missing connections", source: `[{"id":"openai","name":"OpenAI","connections":null}]`},
		{name: "unknown connection type", source: testOpenCodeSourceUnknownType},
		{name: "unknown credential method", source: testOpenCodeSourceUnknownMethod},
		{name: "duplicate integration never proves absence", source: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"c1","label":"one","method":"key"}]},{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"c2","label":"two","method":"key"}]}]`},
		{name: "duplicate credential never proves absence", source: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"same","label":"one","method":"key"},{"type":"credential","id":"same","label":"two","method":"key"}]}]`},
		{
			name: "source list nonzero",
			setup: func(s *openCodeRunnerState) {
				s.sourceListResult = &tools.CmdResult{Stdout: []byte(testOpenCodeSourceMarker), Stderr: []byte(testOpenCodeSourceMarker), ExitCode: 7}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = tc.source
			state.exportResult = &tools.CmdResult{ExitCode: 5}
			if tc.setup != nil {
				tc.setup(state)
			}
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
			if err == nil || err.Error() != "agent: OpenCode auth export failed with exit status 5" {
				t.Fatalf("err = %v, want original generic export failure", err)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("ordinary failure %v must not match ErrModelUnavailable", err)
			}
			requireOpenCodeSourceProbeCall(t, f, state)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if state.sourceListLive != nil {
				requireZeroed(t, "source auth list stdout", state.sourceListLive)
			}
			if strings.Contains(err.Error(), testOpenCodeSourceMarker) {
				t.Errorf("error %q contains raw source metadata", err)
			}
		})
	}

	for _, probe := range []struct {
		name  string
		err   error
		typed func(error) bool
	}{
		{name: "source list runner error keeps original failure", err: errors.New("network diagnostic " + testOpenCodeSourceMarker)},
		{
			name:  "source list canceled preserves typed error",
			err:   errors.Join(context.Canceled, errors.New("raw "+testOpenCodeSourceMarker)),
			typed: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			name:  "source list timeout preserves typed error",
			err:   errors.Join(context.DeadlineExceeded, errors.New("raw "+testOpenCodeSourceMarker)),
			typed: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		},
		{
			name: "source list group kill preserves typed error",
			err:  errors.Join(errors.New("raw "+testOpenCodeSourceMarker), &tools.GroupKillError{Err: errors.New("kill " + testOpenCodeSourceMarker)}),
			typed: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
		},
	} {
		t.Run(probe.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = testOpenCodeSourceOtherUsable
			baseRun := state.run(t)
			run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
				res, err := baseRun(ctx, c)
				if isOpenCodeAuthCall(c, "list") {
					return tools.CmdResult{Stdout: []byte(testOpenCodeSourceMarker), Stderr: []byte(testOpenCodeSourceMarker)}, probe.err
				}
				if isOpenCodeAuthCall(c, "export") {
					res.ExitCode = 5
				}
				return res, err
			}
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
			if err == nil || !strings.Contains(err.Error(), "agent: OpenCode auth export failed with exit status 5") {
				t.Fatalf("err = %v, want original export failure preserved", err)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("source list probe failure %v must not match ErrModelUnavailable", err)
			}
			if probe.typed == nil {
				if err.Error() != "agent: OpenCode auth export failed with exit status 5" {
					t.Errorf("generic probe failure err = %q, want original error only", err)
				}
			} else if !probe.typed(err) {
				t.Errorf("probe typed error was discarded from %v", err)
			}
			if len(state.calls) != 3 {
				t.Errorf("calls = %d, want version/export/source auth list", len(state.calls))
			}
			for _, raw := range []string{testOpenCodeSourceMarker, testOpenCodeOtherKeySecret} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q contains raw source metadata or secret %q", err, raw)
				}
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("source DB changed: %q, %v", sourceAfter, readErr)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchAbsentProviderSkipsSourceListOnTypedFailures(t *testing.T) {
	cases := []struct {
		name  string
		cause error
		check func(error) bool
	}{
		{
			name:  "context canceled",
			cause: errors.Join(context.Canceled, errors.New("raw "+testOpenCodeSourceMarker)),
			check: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			name:  "context deadline",
			cause: errors.Join(context.DeadlineExceeded, errors.New("raw "+testOpenCodeSourceMarker)),
			check: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		},
		{
			name:  "group kill failure",
			cause: errors.Join(errors.New("raw "+testOpenCodeSourceMarker), &tools.GroupKillError{Err: errors.New("kill " + testOpenCodeSourceMarker)}),
			check: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = testOpenCodeSourceOtherUsable
			baseRun := state.run(t)
			run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
				res, err := baseRun(ctx, c)
				if isOpenCodeAuthCall(c, "export") {
					return tools.CmdResult{Stdout: []byte(testOpenCodeAccessSecret), Stderr: []byte(testOpenCodeRefreshSecret)}, tc.cause
				}
				return res, err
			}
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("prepare succeeded, want export failure")
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("context/group failure %v must not match ErrModelUnavailable", err)
			}
			if !tc.check(err) {
				t.Errorf("err = %v, want original typed failure preserved", err)
			}
			if len(state.calls) != 2 {
				t.Errorf("calls = %d, want version/export only; source auth list must not run", len(state.calls))
			}
			for _, raw := range []string{testOpenCodeSourceMarker, testOpenCodeAccessSecret, testOpenCodeRefreshSecret} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q contains raw metadata or secret %q", err, raw)
				}
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("source DB changed: %q, %v", sourceAfter, readErr)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchReportsCleanupFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission-based cleanup failure")
	}
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.listPayload = "[]\n"
	baseRun := state.run(t)
	run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		res, err := baseRun(ctx, c)
		if len(c.Argv) == 2 && c.Argv[1] == "--version" {
			root := filepath.Dir(c.Dir)
			t.Cleanup(func() {
				_ = os.Chmod(root, 0o700)
				_ = os.RemoveAll(root)
			})
			if chmodErr := os.Chmod(root, 0o500); chmodErr != nil {
				t.Fatalf("chmod private root for cleanup failure: %v", chmodErr)
			}
		}
		return res, err
	}
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
	if err == nil {
		t.Fatalf("prepare succeeded, want auth list verification failure")
	}
	for _, want := range []string{"credential count does not match", "clean up OpenCode private session"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	for _, root := range openCodeSessionRoots(t, f.memoryRoot) {
		if openCodeSessionLockHeld(t, root) {
			t.Errorf("cleanup failure left the session root locked instead of releasing it")
		}
		if err := os.Chmod(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrepareOpenCodeLaunchRejectsMissingSourceAndRuntimeFallback(t *testing.T) {
	t.Run("missing source db", func(t *testing.T) {
		f := newOpenCodeTestFixture(t)
		if err := os.Remove(f.sourceDB); err != nil {
			t.Fatal(err)
		}
		state := newOpenCodeRunnerState()
		_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
		if err == nil || !strings.Contains(err.Error(), "isn't logged in") {
			t.Fatalf("err = %v, want not logged in", err)
		}
		if errors.Is(err, ErrModelUnavailable) {
			t.Errorf("missing login must not match ErrModelUnavailable: %v", err)
		}
		if len(state.calls) != 0 {
			t.Errorf("CLI ran before source login validation")
		}
		requireNoOpenCodeSessionRoots(t, f.memoryRoot)
	})
	t.Run("memory source db", func(t *testing.T) {
		f := newOpenCodeTestFixture(t)
		opts := f.options()
		opts.Env = append(opts.Env, "OPENCODE_DB=:memory:")
		state := newOpenCodeRunnerState()
		_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
		if err == nil || !strings.Contains(err.Error(), "isn't logged in") {
			t.Fatalf("err = %v, want not logged in", err)
		}
		if len(state.calls) != 0 {
			t.Errorf("CLI ran before source login validation")
		}
	})
	t.Run("no nontmpfs fallback", func(t *testing.T) {
		f := newOpenCodeTestFixture(t)
		bad, err := os.MkdirTemp(".", "opencode-nontmpfs-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(bad) })
		bad, err = filepath.Abs(bad)
		if err != nil {
			t.Fatal(err)
		}
		if verifyMemoryDir(bad) == nil {
			t.Skip("package directory is memory-backed, so no non-tmpfs control is available")
		}
		opts := f.options()
		opts.Env = replaceEnv(opts.Env, "XDG_RUNTIME_DIR", bad)
		state := newOpenCodeRunnerState()
		_, err = prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
		if err == nil || !strings.Contains(err.Error(), "tmpfs") {
			t.Fatalf("err = %v, want tmpfs rejection", err)
		}
		if len(state.calls) != 0 {
			t.Errorf("CLI ran before private tmpfs validation")
		}
	})
}
