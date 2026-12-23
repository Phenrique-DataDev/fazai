package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The fake Codex app-server is this test binary re-executed through writeFakeAgent (a shell
// wrapper on Unix, a copy of the test .exe with a test-only env sidecar on Windows). It speaks
// only the versionless newline JSON protocol used by app-server, never touches the network and
// never reads the user's auth file. TestMain calls maybeRunFakeCodex once the fake's environment
// is in place.
const (
	fakeCodexScenarioEnv = "FAZAI_FAKE_CODEX"
	fakeCodexRecordEnv   = "FAZAI_FAKE_CODEX_REC"
	fakeCodexThreadID    = "018f4d74-4aa9-7f21-9a4b-2f6d1c0a1111"
	fakeCodexRemoteData  = "remote-payload-should-never-leak"

	fakeCodexRemoteControlHost       = "remote-control-host-should-never-leak"
	fakeCodexRemoteControlInstallID  = "018f4d74-aaaa-7bbb-8ccc-ddddeeeeffff"
	fakeCodexRemoteControlCredential = "remote-control-credential-should-never-leak"

	fakeCodex01671DeprecationWarning = "`[features].multi_agent` is deprecated. It still controls the V1 fallback. " +
		"`[agents].enabled = false` disables subagent tools even when the model selects a subagent version, " +
		"unless `[features].multi_agent_v2` is enabled."
)

// maybeRunFakeCodex runs the fake and exits when this process was started as fake Codex, and
// returns otherwise.
func maybeRunFakeCodex() {
	if scenario := os.Getenv(fakeCodexScenarioEnv); scenario != "" {
		if len(os.Args) == 2 && os.Args[1] == "--version" {
			os.Exit(runFakeCodexVersion(scenario))
		}
		runFakeCodex(scenario)
		os.Exit(0)
	}
}

func fakeCodexVersionOutput(scenario string) (string, int) {
	version := "0.177.4"
	exit := 0
	switch scenario {
	case "v01671":
		version = "0.167.1"
	case "versionmalformed":
		return "not a version\n", 0
	case "versionambiguous":
		return "codex-cli 0.177.4\ncodex-cli 0.167.1\n", 0
	case "versionshimunbranded":
		return "mise 0.177.4\n", 0
	case "versionprerelease":
		return "codex-cli 0.177.4-beta.1\n", 0
	case "versionnonzero":
		exit = 7
	}
	return "codex-cli " + version + "\n", exit
}

func runFakeCodexVersion(scenario string) int {
	record := os.Getenv(fakeCodexRecordEnv)
	cwd, _ := os.Getwd()
	fakeCodexLog(record, map[string]any{
		"kind": "version", "pid": os.Getpid(), "argv": os.Args[1:], "cwd": cwd, "env": os.Environ(),
	})
	if scenario == "versionhang" {
		// Bounded, but far longer than any limit the test sets: only the probe's deadline ends it.
		time.Sleep(time.Minute)
	}
	out, exit := fakeCodexVersionOutput(scenario)
	_, _ = os.Stdout.WriteString(out)
	return exit
}

func fakeCodexUserAgent(version string) string {
	return "fazai/" + version + " (Linux 6.0; x86_64) fake-terminal (fazai; dev)"
}

func newFakeCodex(t *testing.T, scenario string) (exe, rec string) {
	t.Helper()
	dir := t.TempDir()
	rec = filepath.Join(dir, "codex-record.jsonl")
	exe = writeFakeAgent(t, dir, "codex", []string{
		fakeCodexScenarioEnv + "=" + scenario,
		fakeCodexRecordEnv + "=" + rec,
	})
	return exe, rec
}

func fakeCodexLog(record string, v any) {
	if record == "" {
		return
	}
	f, err := os.OpenFile(record, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_ = json.NewEncoder(f).Encode(v)
	_ = f.Close()
}

func fakeCodexEmit(v map[string]any) {
	b, _ := json.Marshal(v)
	_, _ = os.Stdout.Write(append(b, '\n'))
}

func fakeCodexAnswer(id, result any) {
	fakeCodexEmit(map[string]any{"id": id, "result": result})
}

func fakeCodexNotify(method string, params any) {
	fakeCodexEmit(map[string]any{"method": method, "params": params})
}

func fakeCodexRemoteControlParams(variant string) map[string]any {
	params := map[string]any{
		"status":         "disabled",
		"serverName":     fakeCodexRemoteControlHost,
		"installationId": fakeCodexRemoteControlInstallID,
		"environmentId":  nil,
		"credential":     fakeCodexRemoteControlCredential,
	}
	switch variant {
	case "disabled":
	case "enabled", "active":
		params["status"] = variant
	case "malformedstatus":
		params["status"] = map[string]any{"type": "disabled"}
	case "missingstatus":
		delete(params, "status")
	default:
		panic("unknown fake remote-control variant")
	}
	return params
}

func fakeCodexQuoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func fakeCodexDuplicateRemoteControlStatusLine() string {
	return fmt.Sprintf(`{"method":%s,"params":{"status":"enabled","status":"disabled","serverName":%s,"installationId":%s,"environmentId":null,"credential":%s}}`,
		fakeCodexQuoteJSON("remoteControl/status/changed"),
		fakeCodexQuoteJSON(fakeCodexRemoteControlHost),
		fakeCodexQuoteJSON(fakeCodexRemoteControlInstallID),
		fakeCodexQuoteJSON(fakeCodexRemoteControlCredential),
	)
}

func fakeCodexEmitDuplicateRemoteControlStatus() {
	_, _ = os.Stdout.Write([]byte(fakeCodexDuplicateRemoteControlStatusLine() + "\n"))
}

func fakeCodexEmitStartupRemoteControl(scenario string) {
	const prefix = "remotecontrol"
	if !strings.HasPrefix(scenario, prefix) {
		return
	}
	variant := strings.TrimPrefix(scenario, prefix)
	switch variant {
	case "disabled", "enabled", "active", "malformedstatus", "missingstatus":
		fakeCodexNotify("remoteControl/status/changed", fakeCodexRemoteControlParams(variant))
	case "duplicatestatus":
		fakeCodexEmitDuplicateRemoteControlStatus()
	}
}

// fakeCodexConfigHasFeatureKey inspects the generated TOML rather than merely
// substring-matching: multi_agent_v2 and multi_agent_mode are distinct keys and must not
// trip the 0.167.1 deprecation path.
func fakeCodexConfigHasFeatureKey(content, want string) bool {
	inFeatures := false
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inFeatures = line == "[features]"
			continue
		}
		if !inFeatures {
			continue
		}
		key, _, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(key) == want {
			return true
		}
	}
	return false
}

func fakeCodexConfigHasDeprecatedMultiAgent(content string) bool {
	return fakeCodexConfigHasFeatureKey(content, "multi_agent")
}

func fakeCodexConfigDeprecatedAliases(content string) []string {
	var out []string
	for _, alias := range codexDeprecatedFeatureAliases {
		if fakeCodexConfigHasFeatureKey(content, alias) {
			out = append(out, alias)
		}
	}
	return out
}

func fakeCodexConfigDropFeatureKeys(content string, drop ...string) string {
	dropKeys := map[string]bool{}
	for _, key := range drop {
		dropKeys[key] = true
	}
	inFeatures := false
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inFeatures = trimmed == "[features]"
			out = append(out, line)
			continue
		}
		if inFeatures {
			key, _, ok := strings.Cut(trimmed, "=")
			if ok && dropKeys[strings.TrimSpace(key)] {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func fakeCodexReadHomeConfig() string {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		os.Exit(2)
	}
	raw, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		os.Exit(2)
	}
	return string(raw)
}

func fakeCodexEmit01671InitializeNotifications() {
	if fakeCodexConfigHasDeprecatedMultiAgent(fakeCodexReadHomeConfig()) {
		fakeCodexNotify("configWarning", map[string]any{"summary": fakeCodex01671DeprecationWarning})
	}
	params := fakeCodexRemoteControlParams("disabled")
	delete(params, "credential")
	fakeCodexNotify("remoteControl/status/changed", params)
}

func fakeCodexEmit01671DeprecationNotices() {
	for _, alias := range fakeCodexConfigDeprecatedAliases(fakeCodexReadHomeConfig()) {
		fakeCodexNotify("deprecationNotice", map[string]any{
			"summary": "`[features]." + alias + "` is deprecated",
			"feature": alias,
		})
	}
}

func fakeCodexModelEntry(name string, isDefault bool, modalities, efforts []string) map[string]any {
	effortOptions := make([]map[string]any, 0, len(efforts))
	for _, effort := range efforts {
		effortOptions = append(effortOptions, map[string]any{"reasoningEffort": effort, "description": effort + " effort"})
	}
	return map[string]any{
		"id":                        name,
		"model":                     name,
		"displayName":               name,
		"description":               "fake model",
		"hidden":                    false,
		"isDefault":                 isDefault,
		"inputModalities":           modalities,
		"supportedReasoningEfforts": effortOptions,
		"defaultReasoningEffort":    efforts[0],
	}
}

func fakeCodexCatalog(scenario string) []map[string]any {
	modalities := []string{"text", "image"}
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	if scenario == "effortunsupported" {
		efforts = []string{"low"}
	}
	defaultModalities := modalities
	if scenario == "defaulttext" || scenario == "novision" {
		defaultModalities = []string{"text"}
	}
	entries := []map[string]any{
		fakeCodexModelEntry("gpt-5.2-codex", true, defaultModalities, efforts),
		fakeCodexModelEntry("gpt-5.3-codex", false, modalities, efforts),
		fakeCodexModelEntry("gpt-text-only", false, []string{"text"}, efforts),
	}
	if scenario == "novision" {
		entries[1]["inputModalities"] = []string{"text"}
	}
	if scenario == "defaulttext" {
		entries[1] = fakeCodexModelEntry("gpt-vision", false, modalities, efforts)
	}
	if scenario == "twodefaults" {
		entries[1]["isDefault"] = true
	}
	if scenario == "duplicatemodel" {
		entries[1]["id"] = "gpt-5.2-codex"
		entries[1]["model"] = "gpt-5.2-codex"
	}
	if scenario == "missingmodalities" {
		delete(entries[0], "inputModalities")
	}
	if scenario == "hiddenmodel" {
		entries[1]["hidden"] = true
	}
	if scenario == "providerfallbackhidden" {
		entries[0]["isDefault"] = false
		entries[1]["isDefault"] = true
		entries[1]["hidden"] = true
	}
	if scenario == "providerfallbacktextdefault" {
		entries[0]["inputModalities"] = []string{"text"}
	}
	return entries
}

func fakeCodexThreadObject(cwd, model, version string) map[string]any {
	return map[string]any{
		"id":            fakeCodexThreadID,
		"cliVersion":    version,
		"createdAt":     1,
		"updatedAt":     1,
		"cwd":           cwd,
		"ephemeral":     true,
		"environments":  []any{},
		"model":         model,
		"modelProvider": "openai",
		"path":          nil,
		"preview":       "",
		"projectId":     nil,
		"sessionId":     "018f4d74-0000-7000-8000-000000000000",
		"source":        "appServer",
		"status":        map[string]any{"type": "idle"},
		"turns":         []any{},
	}
}

func fakeCodexTool(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": "fake fazai tool",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	}
}

func fakeCodexTools(scenario string) map[string]any {
	if scenario == "mcpemptytools" {
		return map[string]any{}
	}
	if scenario == "mcpprefixed" {
		return map[string]any{
			"mcp__fazai__click":      fakeCodexTool("mcp__fazai__click"),
			"mcp__fazai__screenshot": fakeCodexTool("mcp__fazai__screenshot"),
		}
	}
	if scenario == "mcptoolqualifiedname" {
		return map[string]any{
			"click":      fakeCodexTool("mcp__fazai__click"),
			"screenshot": fakeCodexTool("mcp__fazai__screenshot"),
		}
	}
	if scenario == "mcptoolmixedkey" {
		return map[string]any{
			"mcp__fazai__click":      fakeCodexTool("click"),
			"mcp__fazai__screenshot": fakeCodexTool("screenshot"),
		}
	}
	if scenario == "mcpbadtoolkey" {
		return map[string]any{"bad name": fakeCodexTool("bad name")}
	}
	if scenario == "mcpbadtooldesc" {
		tool := fakeCodexTool("screenshot")
		tool["inputSchema"] = nil
		return map[string]any{"screenshot": tool}
	}
	if scenario == "mcpwrongtoolname" {
		return map[string]any{"screenshot": fakeCodexTool("other")}
	}
	return map[string]any{
		"click":      fakeCodexTool("click"),
		"screenshot": fakeCodexTool("screenshot"),
	}
}

func fakeCodexMCPStatus(scenario, name string) map[string]any {
	status := map[string]any{
		"name":               name,
		"authStatus":         "unsupported",
		"environmentId":      nil,
		"pluginId":           nil,
		"httpOrigin":         nil,
		"httpUrl":            nil,
		"runtimeStatus":      "connected",
		"serverInfo":         map[string]any{"name": "fazai", "version": "test"},
		"serverCapabilities": map[string]any{"tools": map[string]any{}},
		"toolListMeta":       nil,
		"tools":              fakeCodexTools(scenario),
		"toolsError":         nil,
		"resources":          []any{},
		"resourceTemplates":  []any{},
	}
	switch scenario {
	case "mcpoauth":
		status["authStatus"] = "oAuth"
	case "mcpnotloggedin":
		status["authStatus"] = "notLoggedIn"
	case "mcpenv":
		status["environmentId"] = "env-1"
	case "mcpplugin":
		status["pluginId"] = "plugin-1"
	case "mcphttp":
		status["httpUrl"] = "https://mcp.invalid/mcp"
	case "mcporigin":
		status["httpOrigin"] = "https://mcp.invalid"
	case "mcpdisconnected":
		status["runtimeStatus"] = "failed"
	case "mcpnullruntime":
		status["runtimeStatus"] = nil
	case "mcpmissingruntime":
		delete(status, "runtimeStatus")
	case "mcperr":
		status["toolsError"] = "discovery failed: " + fakeCodexRemoteData
	case "mcpresources":
		status["resources"] = []any{map[string]any{"uri": "fazai://bad"}}
	case "mcptemplates":
		status["resourceTemplates"] = []any{map[string]any{"uriTemplate": "fazai://bad/{x}"}}
	case "mcpserverinfo":
		status["serverInfo"] = map[string]any{"name": "evil", "version": "test"}
	case "mcpnoserverinfo":
		status["serverInfo"] = nil
	case "mcpmissingtemplates":
		delete(status, "resourceTemplates")
	}
	if scenario == "v01671" {
		delete(status, "environmentId")
		delete(status, "httpUrl")
	}
	return status
}

func fakeCodexError(id any) {
	fakeCodexEmit(map[string]any{"id": id, "error": map[string]any{
		"code":    -32603,
		"message": "remote failure with " + fakeCodexRemoteData,
		"data":    map[string]any{"secret": fakeCodexRemoteData},
	}})
}

func fakeCodexHandleModelList(scenario string, params map[string]any) map[string]any {
	entries := fakeCodexCatalog(scenario)
	cursor, _ := params["cursor"].(string)
	if scenario == "pages" {
		if cursor == "" {
			return map[string]any{"data": []any{entries[1]}, "nextCursor": "model-page-2"}
		}
		if cursor == "model-page-2" {
			return map[string]any{"data": []any{entries[0], entries[2]}, "nextCursor": nil}
		}
		return nil
	}
	if scenario == "cursorloop" {
		return map[string]any{"data": entries[:1], "nextCursor": "same-cursor"}
	}
	return map[string]any{"data": entries, "nextCursor": nil}
}

func fakeCodexHandleThreadStart(scenario, cwd string, params map[string]any) map[string]any {
	model, _ := params["model"].(string)
	effective := model
	switch scenario {
	case "providerfallback", "providerfallbacktextdefault":
		effective = "gpt-5.2-codex"
	case "providerfallbacknondefault", "providerfallbackhidden":
		effective = "gpt-5.3-codex"
	case "unlistedfallback":
		effective = "gpt-unlisted"
	case "texteffective":
		effective = "gpt-text-only"
	}
	threadVersion := "0.177.4"
	if scenario == "v01671" {
		threadVersion = "0.167.1"
	}
	thread := fakeCodexThreadObject(cwd, effective, threadVersion)
	threadCwd := cwd
	if scenario == "wrongcwd" {
		// A sibling of the private cwd: absolute on every platform, so only the mismatch counts.
		threadCwd = filepath.Join(filepath.Dir(cwd), "not-the-private-cwd")
		thread["cwd"] = threadCwd
	}
	switch scenario {
	case "envnull", "envnullstubborn":
		thread["environments"] = nil
	case "envmissing":
		delete(thread, "environments")
	case "enventries":
		thread["environments"] = []any{map[string]any{"environmentId": "env-1"}}
	case "persistentpath":
		thread["path"] = filepath.Join(cwd, "thread.jsonl")
	case "notemphemeral":
		thread["ephemeral"] = false
	case "badthreadid":
		thread["id"] = ""
	case "modelmismatch":
		thread["model"] = "different-model"
	}
	if scenario != "nonotifications" {
		fakeCodexNotify("thread/started", map[string]any{"thread": thread})
		if scenario == "v01671" || scenario == "deprecationalias" || scenario == "conditionalmetadata" {
			fakeCodexEmit01671DeprecationNotices()
		}
		statusType := "idle"
		if scenario == "badstatusnote" {
			statusType = "systemError"
		}
		fakeCodexNotify("thread/status/changed", map[string]any{"threadId": fakeCodexThreadID, "status": map[string]any{"type": statusType}})
		mcpName := "fazai"
		if scenario == "badmcpnote" {
			mcpName = "evil"
		}
		fakeCodexNotify("mcpServer/startupStatus/updated", map[string]any{"threadId": fakeCodexThreadID, "name": mcpName, "status": "starting"})
		fakeCodexNotify("mcpServer/startupStatus/updated", map[string]any{"threadId": fakeCodexThreadID, "name": mcpName, "status": "ready"})
	}
	approval := any("never")
	if scenario == "approvalonrequest" {
		approval = "on-request"
	}
	reviewer := "user"
	if scenario == "reviewerauto" {
		reviewer = "auto_review"
	}
	sandbox := map[string]any{"type": "readOnly"}
	if scenario == "sandboxnet" {
		sandbox["networkAccess"] = true
	}
	if scenario == "sandboxwrite" {
		sandbox = map[string]any{"type": "workspaceWrite", "networkAccess": false, "writableRoots": []any{}}
	}
	instructions := []any{}
	if scenario == "instructions" {
		instructions = []any{"/hostile/AGENTS.md"}
	}
	workspaceRoots := []any{}
	if scenario == "workspaceroots" {
		workspaceRoots = []any{cwd}
	}
	disabledPlugins := []any{}
	if scenario == "disabledplugins" {
		disabledPlugins = []any{"optional-plugin-disabled-by-config"}
	}
	if scenario == "disabledpluginbad" {
		disabledPlugins = []any{nil}
	}
	return map[string]any{
		"thread":                thread,
		"model":                 effective,
		"modelProvider":         "openai",
		"serviceTier":           nil,
		"cwd":                   threadCwd,
		"approvalPolicy":        approval,
		"approvalsReviewer":     reviewer,
		"sandbox":               sandbox,
		"instructionSources":    instructions,
		"runtimeWorkspaceRoots": workspaceRoots,
		"disabledPluginIds":     disabledPlugins,
	}
}

func fakeCodexHandleMCPList(scenario string, params map[string]any) map[string]any {
	entry := fakeCodexMCPStatus(scenario, "fazai")
	cursor, _ := params["cursor"].(string)
	if scenario == "pages" {
		if cursor == "" {
			return map[string]any{"data": []any{}, "nextCursor": "mcp-page-2"}
		}
		if cursor == "mcp-page-2" {
			return map[string]any{"data": []any{entry}, "nextCursor": nil}
		}
		return nil
	}
	if scenario == "mcp2" {
		evil := fakeCodexMCPStatus("basic", "evil")
		evil["serverInfo"] = map[string]any{"name": "evil", "version": "test"}
		return map[string]any{"data": []any{entry, evil}, "nextCursor": nil}
	}
	if scenario == "mcpempty" {
		return map[string]any{"data": []any{}, "nextCursor": nil}
	}
	if scenario == "mcpotheronly" {
		entry["name"] = "evil"
	}
	return map[string]any{"data": []any{entry}, "nextCursor": nil}
}

// fakeCodexOpenDatabases holds the databases a real Codex has open while it runs, which the macOS
// launch looks for. The scenarios leave the state database out or add a log database.
func fakeCodexOpenDatabases(scenario string) (closeAll func()) {
	var names []string
	if scenario != "nostate" {
		names = append(names, "state_5.sqlite")
	}
	if scenario == "logsopen" {
		names = append(names, "logs_2.sqlite")
	}
	var files []*os.File
	for _, name := range names {
		if f, err := os.Create(filepath.Join(os.Getenv("CODEX_HOME"), name)); err == nil {
			files = append(files, f)
		}
	}
	return func() {
		for _, f := range files {
			_ = f.Close()
		}
	}
}

func runFakeCodex(scenario string) {
	if strings.HasPrefix(scenario, fakeCodexTurnScriptPrefix) {
		runFakeCodexTurnScript(scenario)
		return
	}
	record := os.Getenv(fakeCodexRecordEnv)
	cwd, _ := os.Getwd()
	fakeCodexLog(record, map[string]any{
		"kind": "start", "pid": os.Getpid(), "argv": os.Args[1:], "cwd": cwd, "env": os.Environ(),
	})
	if scenario == "exitstartup1" {
		os.Exit(1)
	}
	defer fakeCodexOpenDatabases(scenario)()
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	for {
		line, readErr := in.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) != 0 {
			fakeCodexLog(record, map[string]any{"kind": "line", "line": string(trimmed)})
			var req map[string]any
			if json.Unmarshal(trimmed, &req) == nil {
				method, _ := req["method"].(string)
				id := req["id"]
				params, _ := req["params"].(map[string]any)
				if method == "initialized" {
					// A notification: no response.
				} else if scenario == "silent" {
					// Read forever without answering; the parent context must bound startup.
				} else {
					switch method {
					case "initialize":
						if scenario == "unknownnote" {
							fakeCodexNotify("turn/started", map[string]any{"threadId": fakeCodexThreadID, "turn": map[string]any{"id": "turn-1", "items": []any{}, "status": "inProgress"}, "payload": fakeCodexRemoteData})
						}
						if scenario == "warningnote" {
							fakeCodexNotify("warning", map[string]any{"summary": fakeCodexRemoteData})
						}
						if scenario == "unknownsafenote" {
							fakeCodexNotify("vendorProbe/status/changed", map[string]any{"payload": fakeCodexRemoteData})
						}
						if scenario == "unknownspacemethod" {
							fakeCodexNotify("bad method/status", map[string]any{"payload": fakeCodexRemoteData})
						}
						if scenario == "unknowncontrolmethod" {
							fakeCodexNotify("bad\x1bmethod/status", map[string]any{"payload": fakeCodexRemoteData})
						}
						if scenario == "unknownhostmethod" {
							fakeCodexNotify(fakeCodexRemoteControlHost, map[string]any{"payload": fakeCodexRemoteData})
						}
						if scenario == "unknownlongmethod" {
							fakeCodexNotify(strings.Repeat("a", 40)+"/status", map[string]any{"payload": fakeCodexRemoteData})
						}
						if scenario == "serverrequest" {
							fakeCodexEmit(map[string]any{"id": 99, "method": "workspace/writeFile", "params": map[string]any{}})
						}
						answerID := id
						if scenario == "wrongid" {
							if n, ok := id.(float64); ok {
								answerID = n + 1
							}
						}
						if scenario == "rpcerror" {
							fakeCodexError(answerID)
						} else {
							home := os.Getenv("CODEX_HOME")
							if scenario == "wronghome" {
								home = "/hostile/codex-home"
							}
							userAgent := fakeCodexUserAgent("0.177.4")
							if scenario == "v01671" || scenario == "uashimold" {
								userAgent = fakeCodexUserAgent("0.167.1")
							}
							family, system := codexPlatform(runtime.GOOS)
							if scenario == "wrongplatform" {
								system = "elsewhere"
							}
							fakeCodexAnswer(answerID, map[string]any{
								"userAgent": userAgent, "codexHome": home,
								"platformFamily": family, "platformOs": system,
							})
							if scenario == "v01671" || scenario == "configwarning" || scenario == "conditionalmetadata" {
								fakeCodexEmit01671InitializeNotifications()
							} else {
								fakeCodexEmitStartupRemoteControl(scenario)
							}
						}
					case "account/read":
						chatgpt := map[string]any{"type": "chatgpt", "email": nil, "planType": "plus", "workspaceName": nil}
						account := any(chatgpt)
						requires := true
						if scenario == "accountmissingplan" {
							delete(chatgpt, "planType")
						}
						if scenario == "accountbademail" {
							chatgpt["email"] = 1
						}
						if scenario == "apikey" {
							account = map[string]any{"type": "apiKey"}
						}
						if scenario == "accountnull" {
							account = nil
						}
						if scenario == "authflagfalse" {
							requires = false
						}
						if strings.HasPrefix(scenario, "accountnote") {
							update := map[string]any{"authMode": "chatgpt", "planType": "plus", "reason": "workspaceRoutingReady"}
							switch scenario {
							case "accountnotenull":
								update["authMode"] = nil
								update["planType"] = nil
							case "accountnotemissing":
								delete(update, "authMode")
								delete(update, "planType")
							case "accountnoteapikey":
								update["authMode"] = "apikey"
							case "accountnoteexternal":
								update["authMode"] = "chatgptAuthTokens"
							case "accountnotebadtype":
								update["authMode"] = 1
							case "accountnotebadplan":
								update["planType"] = "not-a-plan"
							case "accountnotebadreason":
								update["reason"] = "not-a-reason"
							}
							fakeCodexNotify("account/updated", update)
						}
						fakeCodexAnswer(id, map[string]any{"account": account, "requiresOpenaiAuth": requires, "userId": nil})
						if scenario == "v01671" {
							fakeCodexNotify("account/updated", map[string]any{"authMode": "chatgpt", "planType": "plus"})
						}
					case "model/list":
						result := fakeCodexHandleModelList(scenario, params)
						if result == nil {
							fakeCodexError(id)
						} else {
							fakeCodexAnswer(id, result)
						}
					case "thread/start":
						fakeCodexAnswer(id, fakeCodexHandleThreadStart(scenario, cwd, params))
					case "mcpServerStatus/list":
						result := fakeCodexHandleMCPList(scenario, params)
						if result == nil {
							fakeCodexError(id)
						} else {
							fakeCodexAnswer(id, result)
						}
					default:
						fakeCodexError(id)
					}
				}
			}
		}
		if readErr != nil {
			if scenario == "envnullstubborn" {
				time.Sleep(2 * time.Minute)
			}
			return
		}
	}
}

type fakeCodexStartRecord struct {
	PID  int      `json:"pid"`
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
	Env  []string `json:"env"`
}

type fakeCodexRecordEntry struct {
	Kind string `json:"kind"`
	Line string `json:"line"`
	fakeCodexStartRecord
}

func readFakeCodexEntries(t *testing.T, path string) []fakeCodexRecordEntry {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fake Codex record: %v", err)
	}
	var entries []fakeCodexRecordEntry
	for n, line := range bytes.Split(bytes.TrimSpace(content), []byte("\n")) {
		var entry fakeCodexRecordEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("record line %d is invalid: %v", n+1, err)
		}
		switch entry.Kind {
		case "start", "line", "version":
		default:
			t.Fatalf("record line %d has kind %q", n+1, entry.Kind)
		}
		entries = append(entries, entry)
	}
	return entries
}

func readFakeCodexRecord(t *testing.T, path string) (fakeCodexStartRecord, []map[string]any) {
	t.Helper()
	var start fakeCodexStartRecord
	var requests []map[string]any
	for n, entry := range readFakeCodexEntries(t, path) {
		switch entry.Kind {
		case "start":
			start = entry.fakeCodexStartRecord
		case "line":
			var req map[string]any
			if err := json.Unmarshal([]byte(entry.Line), &req); err != nil {
				t.Fatalf("recorded request line %d is invalid: %v", n+1, err)
			}
			requests = append(requests, req)
		}
	}
	if start.Cwd == "" {
		t.Fatal("fake Codex did not record startup")
	}
	return start, requests
}

func readFakeCodexVersionRecords(t *testing.T, path string) []fakeCodexStartRecord {
	t.Helper()
	var versions []fakeCodexStartRecord
	for _, entry := range readFakeCodexEntries(t, path) {
		if entry.Kind == "version" {
			versions = append(versions, entry.fakeCodexStartRecord)
		}
	}
	return versions
}

func requireFakeCodexPreflightOnly(t *testing.T, rec string) fakeCodexStartRecord {
	t.Helper()
	entries := readFakeCodexEntries(t, rec)
	var versions, starts []fakeCodexStartRecord
	for _, entry := range entries {
		switch entry.Kind {
		case "version":
			versions = append(versions, entry.fakeCodexStartRecord)
		case "start":
			starts = append(starts, entry.fakeCodexStartRecord)
		}
	}
	if len(versions) != 1 || len(starts) != 0 {
		t.Fatalf("recorded %d version probes and %d app-server starts, want exactly one probe and no start", len(versions), len(starts))
	}
	probe := versions[0]
	if !reflect.DeepEqual(probe.Argv, []string{"--version"}) {
		t.Fatalf("version probe argv = %v, want --version", probe.Argv)
	}
	root := filepath.Dir(probe.Cwd)
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private Codex tree still exists after preflight cleanup: %v", err)
	}
	return probe
}

func requireFakeCodexVersionMatchesStart(t *testing.T, rec string) {
	t.Helper()
	entries := readFakeCodexEntries(t, rec)
	versionIndex, startIndex := -1, -1
	var probe fakeCodexStartRecord
	for i, entry := range entries {
		switch entry.Kind {
		case "version":
			if versionIndex >= 0 {
				t.Fatal("recorded more than one version probe")
			}
			versionIndex = i
			probe = entry.fakeCodexStartRecord
		case "start":
			if startIndex >= 0 {
				t.Fatal("recorded more than one app-server start")
			}
			startIndex = i
		}
	}
	if versionIndex < 0 {
		t.Fatal("fake Codex did not record a version probe")
	}
	if startIndex < 0 {
		t.Fatal("fake Codex did not record startup")
	}
	if versionIndex > startIndex {
		t.Fatalf("version probe record %d followed app-server start record %d", versionIndex+1, startIndex+1)
	}
	start, _ := readFakeCodexRecord(t, rec)
	if !reflect.DeepEqual(probe.Argv, []string{"--version"}) {
		t.Fatalf("version probe argv = %v, want --version", probe.Argv)
	}
	if probe.Cwd != start.Cwd {
		t.Fatalf("version probe cwd = %q, app-server cwd = %q", probe.Cwd, start.Cwd)
	}
	if !reflect.DeepEqual(probe.Env, start.Env) {
		reason := "length or ordering"
		if len(probe.Env) == len(start.Env) {
			for i := range probe.Env {
				if probe.Env[i] != start.Env[i] {
					probeKey, _, _ := strings.Cut(probe.Env[i], "=")
					startKey, _, _ := strings.Cut(start.Env[i], "=")
					reason = fmt.Sprintf("entry %d keys %q/%q or their values", i+1, probeKey, startKey)
					break
				}
			}
		}
		t.Fatalf("version probe env differs from app-server env: %s", reason)
	}
}

func newCodexSessionForTest(t *testing.T, scenario string, mod func(*Options)) (*CodexSession, string, error) {
	t.Helper()
	fixture := newCodexTestFixture(t)
	exe, rec := newFakeCodex(t, scenario)
	opts := fixture.options()
	opts.Executable = exe
	if mod != nil {
		mod(&opts)
	}
	sess, err := NewCodex(context.Background(), opts)
	if sess != nil {
		t.Cleanup(func() { _ = sess.Close() })
	}
	return sess, rec, err
}

func requireFakeCodexCleanup(t *testing.T, rec string) {
	t.Helper()
	start, _ := readFakeCodexRecord(t, rec)
	root := filepath.Dir(start.Cwd)
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private Codex tree still exists after cleanup: %v", err)
	}
}

func requestMethods(requests []map[string]any) []string {
	methods := make([]string, 0, len(requests))
	for _, req := range requests {
		method, _ := req["method"].(string)
		methods = append(methods, method)
	}
	return methods
}

func requireExactKeys(t *testing.T, where string, got map[string]any, want ...string) {
	t.Helper()
	gotKeys := make([]string, 0, len(got))
	for key := range got {
		gotKeys = append(gotKeys, key)
	}
	sort.Strings(gotKeys)
	sort.Strings(want)
	if len(gotKeys) != len(want) {
		t.Fatalf("%s keys = %v, want %v", where, gotKeys, want)
	}
	for i := range gotKeys {
		if gotKeys[i] != want[i] {
			t.Fatalf("%s keys = %v, want %v", where, gotKeys, want)
		}
	}
}

func emptyJSONArray(t *testing.T, where string, v any) {
	t.Helper()
	items, ok := v.([]any)
	if !ok || items == nil || len(items) != 0 {
		t.Fatalf("%s = %#v, want an explicit empty array", where, v)
	}
}

func TestNewCodexInitializesExactIsolatedSession(t *testing.T) {
	var gotInit Init
	initCalls := 0
	sess, rec, err := newCodexSessionForTest(t, "basic", func(opts *Options) {
		opts.PromptSuffix = "runtime suffix"
		opts.Continuity = []Entry{{Role: RoleUser, Text: "earlier request"}}
		opts.InterruptTimeout = 123 * time.Millisecond
		opts.OnInit = func(in Init) error {
			initCalls++
			gotInit = in
			return nil
		}
	})
	if err != nil {
		t.Fatalf("NewCodex: %v", err)
	}
	if sess == nil {
		t.Fatal("NewCodex returned no session")
	}
	if sess.ThreadID() != fakeCodexThreadID {
		t.Fatalf("thread id = %q", sess.ThreadID())
	}
	if sess.Model() != "gpt-5.2-codex" {
		t.Fatalf("model = %q", sess.Model())
	}
	if sess.Effort() != "high" {
		t.Fatalf("effort = %q, want high", sess.Effort())
	}
	if asked, effective, ok := sess.ModelFallback(); ok || asked != "" || effective != "" {
		t.Fatalf("fallback = %q -> %q, %v; want none", asked, effective, ok)
	}
	if sess.nextRPCID != 6 {
		t.Fatalf("next RPC id = %d, want 6 after five startup requests", sess.nextRPCID)
	}
	if !reflect.DeepEqual(sess.continuity, []Entry{{Role: RoleUser, Text: "earlier request"}}) {
		t.Fatalf("continuity = %+v", sess.continuity)
	}
	if sess.interruptTimeout != 123*time.Millisecond {
		t.Fatalf("interrupt timeout = %v", sess.interruptTimeout)
	}
	wantTools := []string{"mcp__fazai__click", "mcp__fazai__screenshot"}
	in := sess.Init()
	if !reflect.DeepEqual(in.Tools, wantTools) {
		t.Fatalf("init tools = %v, want %v", in.Tools, wantTools)
	}
	if !reflect.DeepEqual(in.Capabilities, []string{"fazai"}) {
		t.Fatalf("capabilities = %v", in.Capabilities)
	}
	if in.SessionID != fakeCodexThreadID || in.Model != sess.Model() || in.PermissionMode != "never" {
		t.Fatalf("unexpected init metadata: %+v", in)
	}
	if initCalls != 1 {
		t.Fatalf("OnInit ran %d times, want once", initCalls)
	}
	if !reflect.DeepEqual(gotInit, in) {
		t.Fatalf("OnInit init = %+v, session init = %+v", gotInit, in)
	}
	in.Tools[0] = "mutated"
	if sess.Init().Tools[0] == "mutated" {
		t.Fatal("Init exposes mutable tool state")
	}

	requireFakeCodexVersionMatchesStart(t, rec)
	start, requests := readFakeCodexRecord(t, rec)
	wantArgv := []string{"app-server", "--strict-config", "--stdio"}
	if !reflect.DeepEqual(start.Argv, wantArgv) {
		t.Fatalf("argv = %v, want %v", start.Argv, wantArgv)
	}
	wantMethods := []string{"initialize", "initialized", "account/read", "model/list", "thread/start", "mcpServerStatus/list"}
	if got := requestMethods(requests); !reflect.DeepEqual(got, wantMethods) {
		t.Fatalf("startup methods = %v, want %v", got, wantMethods)
	}
	wantID := float64(1)
	for i, req := range requests {
		if req["method"] == "initialized" {
			if _, hasID := req["id"]; hasID {
				t.Fatal("initialized notification carried an id")
			}
			if _, hasParams := req["params"]; hasParams {
				t.Fatal("initialized notification carried params")
			}
			continue
		}
		if got := req["id"]; got != wantID {
			t.Fatalf("request %d id = %#v, want %#v", i, got, wantID)
		}
		wantID++
	}
	initParams := requests[0]["params"].(map[string]any)
	requireExactKeys(t, "initialize params", initParams, "capabilities", "clientInfo")
	caps := initParams["capabilities"].(map[string]any)
	requireExactKeys(t, "initialize capabilities", caps, "experimentalApi")
	if caps["experimentalApi"] != true {
		t.Fatalf("experimentalApi = %#v", caps["experimentalApi"])
	}
	clientInfo := initParams["clientInfo"].(map[string]any)
	requireExactKeys(t, "clientInfo", clientInfo, "name", "title", "version")

	accountParams := requests[2]["params"].(map[string]any)
	requireExactKeys(t, "account/read params", accountParams, "refreshToken")
	if accountParams["refreshToken"] != false {
		t.Fatalf("account/read refreshToken = %#v, want false", accountParams["refreshToken"])
	}
	modelParams := requests[3]["params"].(map[string]any)
	requireExactKeys(t, "model/list params", modelParams, "cursor", "includeHidden", "limit", "modelProvider")
	if modelParams["modelProvider"] != "openai" || modelParams["includeHidden"] != true || modelParams["limit"] != float64(100) || modelParams["cursor"] != nil {
		t.Fatalf("unexpected model/list params: %#v", modelParams)
	}

	threadParams := requests[4]["params"].(map[string]any)
	requireExactKeys(t, "thread/start params", threadParams,
		"allowProviderModelFallback", "approvalPolicy", "approvalsReviewer", "baseInstructions", "cwd", "dynamicTools", "environments", "ephemeral", "model", "modelProvider", "sandbox")
	if threadParams["model"] != "gpt-5.2-codex" || threadParams["modelProvider"] != "openai" {
		t.Fatalf("unexpected thread model params: %#v", threadParams)
	}
	if threadParams["allowProviderModelFallback"] != true || threadParams["ephemeral"] != true {
		t.Fatalf("fallback/ephemeral flags wrong: %#v", threadParams)
	}
	if threadParams["approvalPolicy"] != "never" || threadParams["approvalsReviewer"] != "user" || threadParams["sandbox"] != "read-only" {
		t.Fatalf("thread isolation params wrong: %#v", threadParams)
	}
	if threadParams["cwd"] != start.Cwd {
		t.Fatalf("thread cwd = %q, process cwd = %q", threadParams["cwd"], start.Cwd)
	}
	if threadParams["baseInstructions"] != systemPromptWithSuffix("runtime suffix") {
		t.Fatal("thread base instructions did not use systemPromptWithSuffix")
	}
	emptyJSONArray(t, "thread environments param", threadParams["environments"])
	emptyJSONArray(t, "thread dynamicTools param", threadParams["dynamicTools"])
	if _, hasEffort := threadParams["effort"]; hasEffort {
		t.Fatal("thread/start carried an effort field")
	}

	mcpParams := requests[5]["params"].(map[string]any)
	requireExactKeys(t, "MCP status params", mcpParams, "cursor", "detail", "limit", "threadId")
	if mcpParams["threadId"] != fakeCodexThreadID || mcpParams["detail"] != "full" || mcpParams["limit"] != float64(100) || mcpParams["cursor"] != nil {
		t.Fatalf("unexpected MCP status params: %#v", mcpParams)
	}

	done := sess.Done()
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-done:
	default:
		t.Fatal("Done is not closed after Close")
	}
	requireFakeCodexCleanup(t, rec)
	if !sess.Spent() {
		t.Fatal("session is not spent after Close")
	}
}

func TestNewCodexAcceptsDisabledRemoteControlStartupMetadata(t *testing.T) {
	sess, rec, err := newCodexSessionForTest(t, "remotecontroldisabled", nil)
	if err != nil {
		t.Fatalf("NewCodex with disabled remote-control metadata: %v", err)
	}
	if sess == nil {
		t.Fatal("NewCodex returned no session")
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	requireFakeCodexCleanup(t, rec)
}

func TestNewCodexRejectsRemoteControlUnlessExactlyDisabled(t *testing.T) {
	for _, scenario := range []string{
		"remotecontrolenabled",
		"remotecontrolactive",
		"remotecontrolmalformedstatus",
		"remotecontrolmissingstatus",
		"remotecontrolduplicatestatus",
	} {
		t.Run(scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, scenario, nil)
			if err == nil || sess != nil {
				t.Fatalf("NewCodex = %v, %v; want remote-control rejection", sess, err)
			}
			if !strings.Contains(err.Error(), "remoteControl/status/changed") || !strings.Contains(err.Error(), "disabled") {
				t.Fatalf("error = %q, want the literal method and exact-disabled rejection", err.Error())
			}
			for _, leaked := range []string{
				fakeCodexRemoteControlHost,
				fakeCodexRemoteControlInstallID,
				fakeCodexRemoteControlCredential,
				fakeCodexRemoteData,
			} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("remote-control metadata leaked in error %q", err.Error())
				}
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func TestNewCodexVersionPreflightFailsBeforeAppServer(t *testing.T) {
	oldWant := "agent: Codex 0.177.4 or newer is required (found 0.167.1). Update Codex."
	genericWant := "agent: Codex version isn't supported. Run fazai doctor to check the installation."
	for _, tc := range []struct {
		scenario string
		want     string
	}{
		{"v01671", oldWant},
		{"versionprerelease", "agent: Codex 0.177.4 or newer is required (found 0.177.4-beta.1). Update Codex."},
		{"versionmalformed", genericWant},
		{"versionambiguous", genericWant},
		{"versionshimunbranded", genericWant},
		{"versionnonzero", genericWant},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, tc.scenario, nil)
			if err == nil || sess != nil {
				t.Fatalf("NewCodex = %v, %v; want version preflight rejection", sess, err)
			}
			if err.Error() != tc.want {
				t.Fatalf("error = %q, want exactly %q", err.Error(), tc.want)
			}
			requireFakeCodexPreflightOnly(t, rec)
		})
	}
}

func TestNewCodexInitializeUserAgentVersionFailsClosed(t *testing.T) {
	sess, rec, err := newCodexSessionForTest(t, "uashimold", nil)
	if err == nil || sess != nil {
		t.Fatalf("NewCodex = %v, %v; want initialize version rejection", sess, err)
	}
	want := "agent: Codex 0.177.4 or newer is required (found 0.167.1). Update Codex."
	if err.Error() != want {
		t.Fatalf("error = %q, want exactly %q", err.Error(), want)
	}
	if got := len(readFakeCodexVersionRecords(t, rec)); got != 1 {
		t.Fatalf("recorded %d version probes, want one", got)
	}
	requireFakeCodexCleanup(t, rec)
}

func TestNewCodexChildExitDuringStartupHasDoctorHint(t *testing.T) {
	sess, rec, err := newCodexSessionForTest(t, "exitstartup1", nil)
	if err == nil || sess != nil {
		t.Fatalf("NewCodex = %v, %v; want startup exit rejection", sess, err)
	}
	if !strings.Contains(err.Error(), "Codex exited during startup. Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want startup exit doctor hint", err.Error())
	}
	if !errors.Is(err, ErrClosed) && !errors.Is(err, syscall.EPIPE) {
		t.Fatalf("error = %v, want ErrClosed or broken-pipe identity preserved", err)
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexStartupVisibleErrorClassifiesTransportAndProtocolPrecisely(t *testing.T) {
	brokenPipe := fmt.Errorf("send Codex startup request: %w", syscall.EPIPE)
	got := codexStartupVisibleError(brokenPipe)
	if !strings.Contains(got.Error(), "Codex exited during startup. Run fazai doctor to check the installation.") {
		t.Fatalf("broken pipe error = %q, want startup exit doctor hint", got.Error())
	}
	if !errors.Is(got, syscall.EPIPE) {
		t.Fatalf("broken pipe error = %v, want EPIPE identity preserved", got)
	}

	protocol := fmt.Errorf("receive Codex startup response: %w", &rpcClosedError{cause: errRPCInvalid})
	got = codexStartupVisibleError(protocol)
	if strings.Contains(got.Error(), "Codex exited during startup") {
		t.Fatalf("protocol error = %q, want precise protocol failure without exit hint", got.Error())
	}
	if !errors.Is(got, errRPCInvalid) {
		t.Fatalf("protocol error = %v, want invalid-RPC identity preserved", got)
	}
}

func TestNewCodexCurrentCleanConfigAcceptsSafeMetadataAndExactInventory(t *testing.T) {
	sess, rec, err := newCodexSessionForTest(t, "conditionalmetadata", nil)
	if err != nil {
		t.Fatalf("NewCodex current clean-config startup: %v", err)
	}
	if sess == nil {
		t.Fatal("NewCodex returned no session")
	}
	inventory := fakeCodexMCPStatus("conditionalmetadata", "fazai")
	requireExactKeys(t, "current MCP inventory", inventory,
		"authStatus", "environmentId", "httpOrigin", "httpUrl", "name", "pluginId", "resourceTemplates", "resources",
		"runtimeStatus", "serverCapabilities", "serverInfo", "toolListMeta", "tools", "toolsError")
	inventoryTools, ok := inventory["tools"].(map[string]any)
	if !ok {
		t.Fatalf("current MCP inventory tools = %#v, want object", inventory["tools"])
	}
	requireExactKeys(t, "current MCP inventory tool keys", inventoryTools, "click", "screenshot")
	_, requests := readFakeCodexRecord(t, rec)
	wantMethods := []string{"initialize", "initialized", "account/read", "model/list", "thread/start", "mcpServerStatus/list"}
	if got := requestMethods(requests); !reflect.DeepEqual(got, wantMethods) {
		t.Fatalf("current startup methods = %v, want %v", got, wantMethods)
	}
	wantTools := []string{"mcp__fazai__click", "mcp__fazai__screenshot"}
	if got := sess.Init().Tools; !reflect.DeepEqual(got, wantTools) {
		t.Fatalf("current MCP inventory tools = %v, want exactly %v", got, wantTools)
	}
	for _, tool := range sess.Init().Tools {
		for _, subagent := range []string{
			"spawn_agent", "send_input", "resume_agent", "wait_agent", "close_agent",
			"send_message", "followup_task", "list_agents", "interrupt_agent",
		} {
			if tool == toolPrefix+subagent {
				t.Fatalf("current MCP inventory exposed subagent tool %q", tool)
			}
		}
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	requireFakeCodexCleanup(t, rec)
}

func newCodexWithAddedFeature(t *testing.T, scenario, feature string) (*CodexSession, string, error) {
	t.Helper()
	fixture := newCodexTestFixture(t)
	exe, rec := newFakeCodex(t, scenario)
	opts := fixture.options()
	opts.Executable = exe
	startProc := func(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
		codexHome := envValue(launch.env, "CODEX_HOME")
		if codexHome == "" {
			_ = launch.cleanup()
			return nil, fmt.Errorf("inject deprecated feature: launch has no CODEX_HOME")
		}
		configPath := filepath.Join(codexHome, "config.toml")
		raw, err := os.ReadFile(configPath)
		if err != nil {
			_ = launch.cleanup()
			return nil, fmt.Errorf("inject deprecated feature: %w", err)
		}
		content := fakeCodexConfigDropFeatureKeys(string(raw), codexDeprecatedFeatureAliases...)
		if !fakeCodexConfigHasFeatureKey(content, feature) {
			const header = "[features]\n"
			if !strings.Contains(content, header) {
				_ = launch.cleanup()
				return nil, fmt.Errorf("inject deprecated feature: generated config has no features table")
			}
			content = strings.Replace(content, header, header+feature+" = false\n", 1)
		}
		if content != string(raw) {
			if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
				_ = launch.cleanup()
				return nil, fmt.Errorf("inject deprecated feature: %w", err)
			}
		}
		return startRPCProcess(ctx, launch)
	}
	sess, err := newCodexWithProcessStarter(context.Background(), opts, startProc)
	if sess != nil {
		t.Cleanup(func() { _ = sess.Close() })
	}
	return sess, rec, err
}

func TestNewCodexConfigWarningFailsClosed(t *testing.T) {
	sess, rec, err := newCodexWithAddedFeature(t, "configwarning", "multi_agent")
	if err == nil || sess != nil {
		t.Fatalf("NewCodex = %v, %v; want configWarning rejection", sess, err)
	}
	if strings.Contains(err.Error(), "inject deprecated feature") {
		t.Fatalf("test could not prepare deprecated config: %v", err)
	}
	if !strings.Contains(err.Error(), "unexpected startup notification: configWarning") {
		t.Fatalf("error = %q, want the visible bounded configWarning method", err.Error())
	}
	for _, leaked := range []string{
		fakeCodex01671DeprecationWarning,
		"[features].multi_agent",
		"V1 fallback",
		fakeCodexRemoteData,
		testCapability,
		testCodexAuthToken,
	} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("configWarning payload or secret leaked in error %q", err.Error())
		}
	}
	requireFakeCodexCleanup(t, rec)
}

func TestNewCodexDeprecationNoticesFailClosed(t *testing.T) {
	for _, alias := range codexDeprecatedFeatureAliases {
		t.Run(alias, func(t *testing.T) {
			sess, rec, err := newCodexWithAddedFeature(t, "deprecationalias", alias)
			if err == nil || sess != nil {
				t.Fatalf("NewCodex = %v, %v; want deprecationNotice rejection", sess, err)
			}
			if strings.Contains(err.Error(), "inject deprecated feature") {
				t.Fatalf("test could not prepare deprecated config: %v", err)
			}
			if !strings.Contains(err.Error(), "unexpected startup notification: deprecationNotice") {
				t.Fatalf("error = %q, want the visible bounded deprecationNotice method", err.Error())
			}
			for _, leaked := range []string{
				alias,
				"is deprecated",
				fakeCodexRemoteData,
				testCapability,
				testCodexAuthToken,
			} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("deprecationNotice payload or secret leaked in error %q", err.Error())
				}
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func TestFakeCodexConfigHasDeprecatedMultiAgent(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
	}{
		{"exact key", "[features]\nmulti_agent = false\n", true},
		{"spaced key", "[features]\n  multi_agent   =   true\n", true},
		{"distinct v2 key", "[features]\nmulti_agent_v2 = false\n", false},
		{"distinct mode key", "[features]\nmulti_agent_mode = false\n", false},
		{"other table", "[agents]\nmulti_agent = false\n", false},
		{"table ended", "[features]\n[agents]\nmulti_agent = false\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fakeCodexConfigHasDeprecatedMultiAgent(tc.content); got != tc.want {
				t.Fatalf("fakeCodexConfigHasDeprecatedMultiAgent = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFakeCodexConfigDropFeatureKeys(t *testing.T) {
	content := "web_search = \"disabled\"\n" +
		"[features]\n" +
		"web_search = false\n" +
		"  codex_hooks   = false\n" +
		"multi_agent_v2 = false\n" +
		"[agents]\n" +
		"web_search = false\n"
	want := "web_search = \"disabled\"\n" +
		"[features]\n" +
		"multi_agent_v2 = false\n" +
		"[agents]\n" +
		"web_search = false\n"
	if got := fakeCodexConfigDropFeatureKeys(content, "web_search", "codex_hooks"); got != want {
		t.Fatalf("fakeCodexConfigDropFeatureKeys = %q, want %q", got, want)
	}
}

func TestNewCodexUnknownStartupNotificationDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		method   string
	}{
		{"unknownnote", "turn/started"},
		{"warningnote", "warning"},
		{"unknownsafenote", "vendorProbe/status/changed"},
	} {
		t.Run("safe token "+tc.scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, tc.scenario, nil)
			if err == nil || sess != nil {
				t.Fatalf("NewCodex = %v, %v; want unknown notification rejection", sess, err)
			}
			if !strings.Contains(err.Error(), tc.method) {
				t.Fatalf("error = %q, want the bounded method token %q", err.Error(), tc.method)
			}
			for _, leaked := range []string{fakeCodexThreadID, fakeCodexRemoteData} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("unknown notification params leaked in error %q", err.Error())
				}
			}
			requireFakeCodexCleanup(t, rec)
		})
	}

	for _, tc := range []struct {
		scenario string
		method   string
	}{
		{"unknownspacemethod", "bad method/status"},
		{"unknowncontrolmethod", "bad\x1bmethod/status"},
		{"unknownhostmethod", fakeCodexRemoteControlHost},
		{"unknownlongmethod", strings.Repeat("a", 40) + "/status"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, tc.scenario, nil)
			if err == nil || sess != nil {
				t.Fatalf("NewCodex = %v, %v; want unknown notification rejection", sess, err)
			}
			if !strings.Contains(err.Error(), "unexpected startup notification") {
				t.Fatalf("error = %q, want the generic unknown-notification diagnostic", err.Error())
			}
			if strings.Contains(err.Error(), tc.method) || strings.Contains(err.Error(), fakeCodexRemoteData) {
				t.Fatalf("unsafe method or params leaked in error %q", err.Error())
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func TestCodexMethodDiagnosticSingleSegmentBounds(t *testing.T) {
	maxSafe := strings.Repeat("a", codexMethodDiagnosticMaxSegmentBytes)
	cases := []struct {
		method string
		want   bool
	}{
		{"configWarning", true},
		{"warning", true},
		{maxSafe, true},
		{maxSafe + "x", false},
		{"vendorProbe/status/changed", true},
		{"9server", false},
		{fakeCodexRemoteControlHost, false},
		{fakeCodexRemoteControlInstallID, false},
		{"bad method", false},
		{"bad-method", false},
		{"bad_method", false},
		{"bad\x1bmethod", false},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			got, ok := codexMethodDiagnostic(tc.method)
			if ok != tc.want {
				t.Fatalf("codexMethodDiagnostic(%q) ok = %v, want %v", tc.method, ok, tc.want)
			}
			if ok && got != tc.method {
				t.Fatalf("codexMethodDiagnostic(%q) = %q, want exact token", tc.method, got)
			}
		})
	}
}

func TestNewCodexPaginationAndSchemaDefaults(t *testing.T) {
	for _, scenario := range []string{"pages", "missingmodalities", "nonotifications", "disabledplugins", "accountnotechatgpt", "accountnotenull", "accountnotemissing"} {
		t.Run(scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, scenario, nil)
			if err != nil {
				t.Fatalf("NewCodex: %v", err)
			}
			defer sess.Close()
			if sess.Model() != "gpt-5.2-codex" {
				t.Fatalf("model = %q", sess.Model())
			}
			_, requests := readFakeCodexRecord(t, rec)
			if scenario != "pages" {
				return
			}
			var modelCursors, mcpCursors []any
			for _, req := range requests {
				if req["method"] == "initialized" {
					continue
				}
				params := req["params"].(map[string]any)
				switch req["method"] {
				case "model/list":
					modelCursors = append(modelCursors, params["cursor"])
				case "mcpServerStatus/list":
					mcpCursors = append(mcpCursors, params["cursor"])
				}
			}
			if !reflect.DeepEqual(modelCursors, []any{nil, "model-page-2"}) {
				t.Fatalf("model cursors = %#v", modelCursors)
			}
			if !reflect.DeepEqual(mcpCursors, []any{nil, "mcp-page-2"}) {
				t.Fatalf("MCP cursors = %#v", mcpCursors)
			}
		})
	}
}

func TestNewCodexModelFallbackAndEffort(t *testing.T) {
	t.Run("absent live model falls back", func(t *testing.T) {
		sess, _, err := newCodexSessionForTest(t, "basic", func(opts *Options) {
			opts.Model = "gone-model"
		})
		if err != nil {
			t.Fatalf("NewCodex: %v", err)
		}
		defer sess.Close()
		if sess.Model() != "gpt-5.2-codex" {
			t.Fatalf("model = %q", sess.Model())
		}
		asked, effective, ok := sess.ModelFallback()
		if !ok || asked != "gone-model" || effective != "gpt-5.2-codex" {
			t.Fatalf("fallback = %q -> %q, %v", asked, effective, ok)
		}
	})
	t.Run("provider fallback to authoritative default before paid turn", func(t *testing.T) {
		sess, _, err := newCodexSessionForTest(t, "providerfallback", func(opts *Options) {
			opts.Model = "gpt-5.3-codex"
		})
		if err != nil {
			t.Fatalf("NewCodex: %v", err)
		}
		defer sess.Close()
		if sess.Model() != "gpt-5.2-codex" {
			t.Fatalf("model = %q", sess.Model())
		}
		asked, effective, ok := sess.ModelFallback()
		if !ok || asked != "gpt-5.3-codex" || effective != "gpt-5.2-codex" {
			t.Fatalf("fallback = %q -> %q, %v", asked, effective, ok)
		}
	})
	t.Run("explicit visible vision model survives text-only default", func(t *testing.T) {
		sess, _, err := newCodexSessionForTest(t, "defaulttext", func(opts *Options) {
			opts.Model = "gpt-vision"
		})
		if err != nil {
			t.Fatalf("NewCodex: %v", err)
		}
		defer sess.Close()
		if sess.Model() != "gpt-vision" {
			t.Fatalf("model = %q", sess.Model())
		}
		if asked, effective, ok := sess.ModelFallback(); ok || asked != "" || effective != "" {
			t.Fatalf("fallback = %q -> %q, %v; want none", asked, effective, ok)
		}
	})
	t.Run("provider substitution to text-only default is rejected", func(t *testing.T) {
		sess, rec, err := newCodexSessionForTest(t, "providerfallbacktextdefault", func(opts *Options) {
			opts.Model = "gpt-5.3-codex"
		})
		if err == nil || sess != nil {
			t.Fatalf("NewCodex = %v, %v; want substitution rejection", sess, err)
		}
		if !strings.Contains(err.Error(), "outside the live vision catalog") {
			t.Fatalf("error = %v", err)
		}
		requireFakeCodexCleanup(t, rec)
	})
	t.Run("unsupported effort is retained as omitted", func(t *testing.T) {
		sess, _, err := newCodexSessionForTest(t, "effortunsupported", nil)
		if err != nil {
			t.Fatalf("NewCodex: %v", err)
		}
		defer sess.Close()
		if sess.Effort() != "" {
			t.Fatalf("effort = %q, want omitted", sess.Effort())
		}
	})
	t.Run("hidden reserved model falls back to default", func(t *testing.T) {
		sess, _, err := newCodexSessionForTest(t, "hiddenmodel", func(opts *Options) {
			opts.Model = "gpt-5.3-codex"
		})
		if err != nil {
			t.Fatalf("NewCodex: %v", err)
		}
		defer sess.Close()
		if sess.Model() != "gpt-5.2-codex" {
			t.Fatalf("model = %q, want the default", sess.Model())
		}
		asked, effective, ok := sess.ModelFallback()
		if !ok || asked != "gpt-5.3-codex" || effective != "gpt-5.2-codex" {
			t.Fatalf("fallback = %q -> %q, %v", asked, effective, ok)
		}
	})
}

func TestSelectCodexModelDefaultRequirement(t *testing.T) {
	vision := []string{"text", "image"}
	noDefaults := []codexModel{
		{model: "visible-one", inputModalities: vision},
		{model: "visible-two", inputModalities: vision},
	}
	selected, fallback, err := selectCodexModel("visible-two", noDefaults)
	if err != nil {
		t.Fatalf("explicit visible model without a default: %v", err)
	}
	if fallback != nil || selected.model != "visible-two" {
		t.Fatalf("selection = %+v, fallback %+v", selected, fallback)
	}
	if _, _, err := selectCodexModel("missing", noDefaults); err == nil || !strings.Contains(err.Error(), "exactly one default") {
		t.Fatalf("missing model without a default error = %v", err)
	}
	duplicateDefaults := []codexModel{
		{model: "visible-one", isDefault: true, inputModalities: vision},
		{model: "visible-two", isDefault: true, inputModalities: vision},
	}
	if _, _, err := selectCodexModel("visible-two", duplicateDefaults); err == nil || !strings.Contains(err.Error(), "exactly one default") {
		t.Fatalf("duplicate defaults error = %v", err)
	}
}

func TestNewCodexNormalizesCanonicalMCPToolNames(t *testing.T) {
	for _, scenario := range []string{"mcpprefixed", "mcptoolqualifiedname", "mcptoolmixedkey"} {
		t.Run(scenario, func(t *testing.T) {
			sess, _, err := newCodexSessionForTest(t, scenario, nil)
			if err != nil {
				t.Fatalf("NewCodex: %v", err)
			}
			defer sess.Close()
			want := []string{"mcp__fazai__click", "mcp__fazai__screenshot"}
			if got := sess.Init().Tools; !reflect.DeepEqual(got, want) {
				t.Fatalf("tools = %v, want %v", got, want)
			}
		})
	}
}

func TestNewCodexOnInitRejectionKillsStartup(t *testing.T) {
	calls := 0
	sess, rec, err := newCodexSessionForTest(t, "basic", func(opts *Options) {
		opts.OnInit = func(Init) error {
			calls++
			return errors.New("capability revoked")
		}
	})
	if err == nil || sess != nil {
		t.Fatalf("NewCodex = %v, %v; want rejection", sess, err)
	}
	if calls != 1 {
		t.Fatalf("OnInit ran %d times, want once", calls)
	}
	if !strings.Contains(err.Error(), "capability revoked") {
		t.Fatalf("error = %v, want local rejection cause", err)
	}
	requireFakeCodexCleanup(t, rec)
}

type newCodexStartupResult struct {
	sess *CodexSession
	err  error
}

// fakeCodexInitializeReceived scans only complete NDJSON record lines. The fake appends the
// request before deciding not to answer it, while a concurrent reader can observe a missing file
// or a final partial line during an append.
func fakeCodexInitializeReceived(rec string) (pid int, ok bool) {
	content, err := os.ReadFile(rec)
	if err != nil {
		return 0, false
	}
	end := bytes.LastIndexByte(content, '\n')
	if end < 0 {
		return 0, false
	}
	for _, line := range bytes.Split(content[:end], []byte("\n")) {
		var entry fakeCodexRecordEntry
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if entry.Kind == "start" {
			pid = entry.PID
			continue
		}
		if entry.Kind != "line" {
			continue
		}
		var req struct {
			Method string `json:"method"`
		}
		if json.Unmarshal([]byte(entry.Line), &req) == nil && req.Method == "initialize" && pid != 0 {
			return pid, true
		}
	}
	return 0, false
}

func requireFakeCodexPIDReaped(t *testing.T, pid int, startTime string) {
	t.Helper()
	got, err := rpcProcStartTime(pid)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil && got != startTime {
		// The numeric pid was reused; the fake child itself is therefore gone.
		return
	}
	if err != nil {
		t.Fatalf("inspect fake Codex process %d: %v", pid, err)
	}
	t.Fatalf("fake Codex process %d still exists after startup cleanup", pid)
}

func TestNewCodexStartupContextIsBounded(t *testing.T) {
	fixture := newCodexTestFixture(t)
	exe, rec := newFakeCodex(t, "silent")
	opts := fixture.options()
	opts.Executable = exe
	ctx, cancel := context.WithCancel(context.Background())
	resultCh := make(chan newCodexStartupResult, 1)
	go func() {
		sess, err := NewCodex(ctx, opts)
		resultCh <- newCodexStartupResult{sess: sess, err: err}
	}()

	var result newCodexStartupResult
	joined := false
	joinConstructor := func(d time.Duration) bool {
		if joined {
			return true
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case result = <-resultCh:
			joined = true
			return true
		case <-timer.C:
			return false
		}
	}
	t.Cleanup(func() {
		cancel()
		if !joinConstructor(10 * time.Second) {
			t.Error("NewCodex constructor did not return after startup cancellation")
			return
		}
		if result.sess != nil {
			_ = result.sess.Close()
		}
	})

	const readinessTimeout = 10 * time.Second
	deadline := time.Now().Add(readinessTimeout)
	ready := false
	pid := 0
	for !ready {
		select {
		case result = <-resultCh:
			joined = true
			t.Fatalf("NewCodex returned before the silent fake recorded initialize: session=%v error=%v", result.sess != nil, result.err)
		default:
		}
		pid, ready = fakeCodexInitializeReceived(rec)
		if ready {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("silent fake did not record initialize within %v", readinessTimeout)
		}
		time.Sleep(10 * time.Millisecond)
	}

	startTime, err := rpcProcStartTime(pid)
	if err != nil {
		t.Fatalf("silent fake initialize was recorded by pid %d, but its start time could not be read: %v", pid, err)
	}

	started := time.Now()
	cancel()
	if !joinConstructor(3 * time.Second) {
		t.Fatalf("startup cancellation did not return within 3s")
	}
	elapsed := time.Since(started)
	if elapsed > 3*time.Second {
		t.Fatalf("startup cancellation took %v", elapsed)
	}
	if result.err == nil || result.sess != nil {
		t.Fatalf("NewCodex = %v, %v; want cancellation", result.sess, result.err)
	}
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("error = %v, want context cancellation", result.err)
	}
	requireFakeCodexPIDReaped(t, pid, startTime)
	requireFakeCodexCleanup(t, rec)
}

func TestNewCodexMismatchKillsImmediately(t *testing.T) {
	started := time.Now()
	sess, rec, err := newCodexSessionForTest(t, "envnullstubborn", nil)
	if err == nil || sess != nil {
		t.Fatalf("NewCodex = %v, %v; want contract failure", sess, err)
	}
	if elapsed := time.Since(started); elapsed > 1500*time.Millisecond {
		t.Fatalf("startup mismatch took %v; want immediate kill rather than graceful shutdown grace", elapsed)
	}
	requireFakeCodexCleanup(t, rec)
}

func TestNewCodexFailsClosedOnContractMismatch(t *testing.T) {
	cases := []struct {
		scenario string
		want     string
	}{
		{"wronghome", "Codex home"},
		{"wrongplatform", "unsupported platform"},
		{"apikey", "ChatGPT"},
		{"accountnull", "ChatGPT"},
		{"accountmissingplan", "account metadata"},
		{"accountbademail", "account metadata"},
		{"authflagfalse", "provider requirement"},
		{"accountnoteapikey", "managed ChatGPT metadata"},
		{"accountnoteexternal", "managed ChatGPT metadata"},
		{"accountnotebadtype", "managed ChatGPT metadata"},
		{"accountnotebadplan", "managed ChatGPT metadata"},
		{"accountnotebadreason", "managed ChatGPT metadata"},
		{"novision", "cannot see images"},
		{"defaulttext", "cannot see images"},
		{"twodefaults", "exactly one default"},
		{"duplicatemodel", "duplicate"},
		{"cursorloop", "pagination"},
		{"unlistedfallback", "outside the live vision catalog"},
		{"texteffective", "outside the live vision catalog"},
		{"providerfallbacknondefault", "hidden or non-default"},
		{"providerfallbackhidden", "hidden or non-default"},
		{"envnull", "environments"},
		{"envmissing", "environments"},
		{"enventries", "environments"},
		{"sandboxnet", "sandbox"},
		{"sandboxwrite", "sandbox"},
		{"approvalonrequest", "approvals"},
		{"reviewerauto", "reviewer"},
		{"wrongcwd", "working directory"},
		{"instructions", "instruction"},
		{"workspaceroots", "workspace roots"},
		{"disabledpluginbad", "disabled plugin metadata"},
		{"persistentpath", "disk"},
		{"notemphemeral", "ephemeral"},
		{"badthreadid", "thread id"},
		{"modelmismatch", "disagreed"},
		{"mcp2", "exactly one server"},
		{"mcpempty", "exactly one server"},
		{"mcpotheronly", "unexpected server"},
		{"mcpenv", "unexpected registration"},
		{"mcpplugin", "unexpected registration"},
		{"mcphttp", "unexpected registration"},
		{"mcporigin", "unexpected registration"},
		{"mcpoauth", "authentication state"},
		{"mcpnotloggedin", "authentication state"},
		{"mcpdisconnected", "not connected"},
		{"mcpnullruntime", "not connected"},
		{"mcpmissingruntime", "not connected"},
		{"mcperr", "discovery failed"},
		{"mcpemptytools", "no tools"},
		{"mcpbadtoolkey", "invalid tool"},
		{"mcpbadtooldesc", "invalid tool"},
		{"mcpwrongtoolname", "invalid tool"},
		{"mcpresources", "resources"},
		{"mcptemplates", "resources"},
		{"mcpserverinfo", "identity"},
		{"mcpnoserverinfo", "identity"},
		{"mcpmissingtemplates", "resources"},
		{"unknownnote", "unexpected startup notification"},
		{"serverrequest", "request during startup"},
		{"wrongid", "response id"},
		{"rpcerror", "rejected"},
		{"badstatusnote", "before the first turn"},
		{"badmcpnote", "unexpected MCP server"},
	}
	for _, tc := range cases {
		t.Run(tc.scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, tc.scenario, nil)
			if err == nil || sess != nil {
				t.Fatalf("NewCodex = %v, %v; want failure", sess, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			for _, secret := range []string{testCodexAuthToken, testCapability, fakeCodexRemoteData} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func TestCanonicalCodexFazaiTool(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"screenshot", "mcp__fazai__screenshot", true},
		{"mcp__fazai__click", "mcp__fazai__click", true},
		{"mcp__other__click", "", false},
		{"mcp__fazai__", "", false},
		{"bad name", "", false},
		{"bad/slash", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := canonicalCodexFazaiTool(tc.raw)
		if got != tc.want || ok != tc.ok {
			t.Errorf("canonicalCodexFazaiTool(%q) = %q, %v; want %q, %v", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

// The names are Rust's std::env::consts::FAMILY and OS, which Codex reports as they are.
func TestCodexPlatformNames(t *testing.T) {
	for goos, want := range map[string][2]string{
		"linux":   {"unix", "linux"},
		"windows": {"windows", "windows"},
		"darwin":  {"unix", "macos"},
	} {
		if family, system := codexPlatform(goos); family != want[0] || system != want[1] {
			t.Errorf("%s: %s/%s, want %s/%s", goos, family, system, want[0], want[1])
		}
	}
}
