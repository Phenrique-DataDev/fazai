package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// Turn scenarios use a small script embedded in the fake's scenario environment value. The
// script is data, but every byte is test-authored and the fake still speaks only newline JSON on
// stdio; no real Codex binary, network or service is involved.
const fakeCodexTurnScriptPrefix = "turnscript."

type fakeCodexTurnOps struct {
	Start     []map[string]any `json:"start"`
	Interrupt []map[string]any `json:"interrupt,omitempty"`
}

func turnScriptScenario(t *testing.T, turns ...fakeCodexTurnOps) string {
	t.Helper()
	return turnScriptScenarioStartup(t, "basic", turns...)
}

func turnScriptScenarioStartup(t *testing.T, startup string, turns ...fakeCodexTurnOps) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"startup": startup, "turns": turns})
	if err != nil {
		t.Fatal(err)
	}
	return fakeCodexTurnScriptPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func runFakeCodexTurnScript(scenario string) {
	encoded := strings.TrimPrefix(scenario, fakeCodexTurnScriptPrefix)
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return
	}
	var script struct {
		Startup string             `json:"startup"`
		Turns   []fakeCodexTurnOps `json:"turns"`
	}
	if json.Unmarshal(raw, &script) != nil || len(script.Turns) == 0 {
		return
	}
	if script.Startup == "" {
		script.Startup = "basic"
	}

	record := os.Getenv(fakeCodexRecordEnv)
	cwd, _ := os.Getwd()
	fakeCodexLog(record, map[string]any{
		"kind": "start", "pid": os.Getpid(), "argv": os.Args[1:], "cwd": cwd, "env": os.Environ(),
	})
	defer fakeCodexOpenDatabases(script.Startup)()
	in := bufio.NewReaderSize(os.Stdin, 1<<20)
	turnStarts := 0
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
				if method != "initialized" {
					switch method {
					case "initialize":
						family, system := codexPlatform(runtime.GOOS)
						fakeCodexAnswer(id, map[string]any{
							"userAgent": fakeCodexUserAgent("0.177.4"), "codexHome": os.Getenv("CODEX_HOME"),
							"platformFamily": family, "platformOs": system,
						})
					case "account/read":
						fakeCodexAnswer(id, map[string]any{
							"account":            map[string]any{"type": "chatgpt", "email": nil, "planType": "plus", "workspaceName": nil},
							"requiresOpenaiAuth": true, "userId": nil,
						})
					case "model/list":
						fakeCodexAnswer(id, fakeCodexHandleModelList(script.Startup, params))
					case "thread/start":
						fakeCodexAnswer(id, fakeCodexHandleThreadStart(script.Startup, cwd, params))
					case "mcpServerStatus/list":
						fakeCodexAnswer(id, fakeCodexHandleMCPList(script.Startup, params))
					case "turn/start":
						turnStarts++
						idx := turnStarts - 1
						if idx >= len(script.Turns) {
							idx = len(script.Turns) - 1
						}
						if runFakeCodexOps(id, script.Turns[idx].Start) {
							return
						}
					case "turn/interrupt":
						if turnStarts == 0 {
							fakeCodexError(id)
							break
						}
						idx := turnStarts - 1
						if idx >= len(script.Turns) {
							idx = len(script.Turns) - 1
						}
						if runFakeCodexOps(id, script.Turns[idx].Interrupt) {
							return
						}
					default:
						fakeCodexError(id)
					}
				}
			}
		}
		if readErr != nil {
			return
		}
	}
}

// runFakeCodexOps executes one script operation list. It returns true when the fake process must
// exit, simulating child loss exactly at that point in the byte stream.
func runFakeCodexOps(requestID any, ops []map[string]any) bool {
	for _, op := range ops {
		kind, _ := op["op"].(string)
		switch kind {
		case "answer":
			id := requestID
			if explicit, present := op["id"]; present {
				id = explicit
			} else if offset, ok := op["idOffset"].(float64); ok {
				if n, ok := requestID.(float64); ok {
					id = n + offset
				}
			}
			result := op["result"]
			if result == nil {
				result = map[string]any{}
			}
			fakeCodexAnswer(id, result)
		case "errorAnswer":
			id := requestID
			if explicit, present := op["id"]; present {
				id = explicit
			} else if offset, ok := op["idOffset"].(float64); ok {
				if n, ok := requestID.(float64); ok {
					id = n + offset
				}
			}
			fakeCodexError(id)
		case "notify":
			method, _ := op["method"].(string)
			fakeCodexNotify(method, op["params"])
		case "emit":
			if msg, ok := op["message"].(map[string]any); ok {
				fakeCodexEmit(msg)
			}
		case "raw":
			line, _ := op["line"].(string)
			_, _ = os.Stdout.Write([]byte(line + "\n"))
		case "reasoningRange":
			count, _ := op["count"].(float64)
			turnID, _ := op["turnId"].(string)
			prefix, _ := op["prefix"].(string)
			for i := 0; i < int(count); i++ {
				item := map[string]any{"type": "reasoning", "id": fmt.Sprintf("%s%d", prefix, i)}
				fakeCodexNotify("item/started", fakeItemParams("item/started", turnID, item))
			}
		case "sleep":
			ms, _ := op["ms"].(float64)
			if ms > 0 {
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
		case "waitFile":
			path, _ := op["path"].(string)
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := os.Stat(path); err == nil {
					break
				}
				time.Sleep(time.Millisecond)
			}
		case "writeFile":
			path, _ := op["path"].(string)
			_ = os.WriteFile(path, []byte("ready"), 0o600)
		case "exit":
			return true
		}
	}
	return false
}

func fakeTurnObject(id, status string, items ...any) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"id": id, "status": status, "items": items}
}

func fakeTurnParams(turn map[string]any) map[string]any {
	return map[string]any{"threadId": fakeCodexThreadID, "turn": turn}
}

func fakeUserItem(text string) map[string]any {
	return map[string]any{
		"type": "userMessage", "id": "user-1",
		"content": []any{map[string]any{"type": "text", "text": text}},
	}
}

func fakeAgentItem(id, text, phase string) map[string]any {
	item := map[string]any{"type": "agentMessage", "id": id, "text": text}
	if phase != "" {
		item["phase"] = phase
	}
	return item
}

func fakeReasoningItem(id string) map[string]any {
	return map[string]any{"type": "reasoning", "id": id, "content": []string{}, "summary": []string{}}
}

func fakePlanItem(id, text string) map[string]any {
	return map[string]any{"type": "plan", "id": id, "text": text}
}

func fakeMCPItem(id, status, server, tool string, result any) map[string]any {
	item := map[string]any{
		"type": "mcpToolCall", "id": id, "status": status,
		"server": server, "tool": tool, "arguments": map[string]any{},
		"environmentId": nil, "pluginId": nil, "appContext": nil,
		"mcpAppResourceUri": nil, "mcpAppUi": nil, "durationMs": nil, "readOnlyHint": nil,
	}
	if result != nil {
		item["result"] = result
	}
	return item
}

func fakeMCPImageResult() map[string]any {
	return map[string]any{"content": []any{map[string]any{
		"type": "image", "data": fakeCodexRemoteData, "mimeType": "image/png",
	}}}
}

func opAnswer(result any) map[string]any {
	return map[string]any{"op": "answer", "result": result}
}

func opErrorAnswer() map[string]any {
	return map[string]any{"op": "errorAnswer"}
}

func opNotify(method string, params any) map[string]any {
	return map[string]any{"op": "notify", "method": method, "params": params}
}

func opRawNotification(method, rawParams string) map[string]any {
	return map[string]any{"op": "raw", "line": fmt.Sprintf(`{"method":%q,"params":%s}`, method, rawParams)}
}

func opSleep(ms int) map[string]any {
	return map[string]any{"op": "sleep", "ms": ms}
}

func opWaitFile(path string) map[string]any {
	return map[string]any{"op": "waitFile", "path": path}
}

func opWriteFile(path string) map[string]any {
	return map[string]any{"op": "writeFile", "path": path}
}

func fakeItemParams(method, turnID string, item map[string]any) map[string]any {
	key := "startedAtMs"
	if method == "item/completed" {
		key = "completedAtMs"
	}
	return map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "item": item, key: 1}
}

func fakeDeltaParams(turnID, itemID, delta string) map[string]any {
	return map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "itemId": itemID, "delta": delta}
}

const exactCodexCodeModeHostWarning = "Code Mode is unavailable because code-mode host is disabled. Code mode will fail closed; enable `features.code_mode_host` and install `codex-code-mode-host`."

func fakeWarningParams(threadID any, message string) map[string]any {
	out := map[string]any{"message": message}
	if threadID != nil {
		out["threadId"] = threadID
	}
	return out
}

func fakeModerationParams(threadID, turnID string, metadata any) map[string]any {
	return map[string]any{"threadId": threadID, "turnId": turnID, "metadata": metadata}
}

type fakeTokenUsage struct {
	input   int64
	cached  int64
	written int64
	output  int64
}

func fakeUsageBreakdown(u fakeTokenUsage) map[string]any {
	return map[string]any{
		"inputTokens": u.input, "cachedInputTokens": u.cached, "cacheWriteInputTokens": u.written,
		"outputTokens": u.output, "reasoningOutputTokens": 0, "totalTokens": u.input + u.output,
	}
}

func fakeUsageParamsDetailed(turnID string, last, total fakeTokenUsage) map[string]any {
	return map[string]any{
		"threadId": fakeCodexThreadID, "turnId": turnID,
		"tokenUsage": map[string]any{"last": fakeUsageBreakdown(last), "total": fakeUsageBreakdown(total), "modelContextWindow": 1000},
	}
}

func fakeUsageParams(turnID string, input, cached, written, output int64) map[string]any {
	u := fakeTokenUsage{input: input, cached: cached, written: written, output: output}
	return fakeUsageParamsDetailed(turnID, u, u)
}

func fakeSuccessfulTurnOps(turnID, itemID, finalText string) []map[string]any {
	u := fakeTokenUsage{input: 11, cached: 3, written: 2, output: 7}
	return fakeSuccessfulTurnOpsUsage(turnID, itemID, finalText, u, u)
}

func fakeSuccessfulTurnOpsUsage(turnID, itemID, finalText string, last, total fakeTokenUsage) []map[string]any {
	user := fakeUserItem("request")
	agentStarted := fakeAgentItem(itemID, "", "")
	agentDone := fakeAgentItem(itemID, finalText, "final_answer")
	return []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress", user))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress", user)}),
		opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(turnID, last, total)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", user, agentDone))),
	}
}

func newTurnSession(t *testing.T, scenario string, mod func(*Options)) (*CodexSession, string) {
	t.Helper()
	sess, rec, err := newCodexSessionForTest(t, scenario, mod)
	if err != nil {
		t.Fatalf("NewCodex: %v", err)
	}
	if sess == nil {
		t.Fatal("NewCodex returned no session")
	}
	return sess, rec
}

func newTurnSessionWithStarter(t *testing.T, scenario string, startProc func(context.Context, rpcLaunch) (*rpcProcess, error)) (*CodexSession, string) {
	t.Helper()
	fixture := newCodexTestFixture(t)
	exe, rec := newFakeCodex(t, scenario)
	opts := fixture.options()
	opts.Executable = exe
	sess, err := newCodexWithProcessStarter(context.Background(), opts, startProc)
	if err != nil {
		t.Fatalf("NewCodex: %v", err)
	}
	if sess == nil {
		t.Fatal("NewCodex returned no session")
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess, rec
}

func turnTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type turnEvents struct {
	mu  sync.Mutex
	all []Event
}

func (e *turnEvents) fn(ev Event) {
	e.mu.Lock()
	e.all = append(e.all, ev)
	e.mu.Unlock()
}

func (e *turnEvents) snapshot() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Event(nil), e.all...)
}

func eventTypes(evs []Event) []string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, fmt.Sprintf("%T", ev))
	}
	return out
}

func requestsForMethod(requests []map[string]any, method string) []map[string]any {
	out := make([]map[string]any, 0, 1)
	for _, req := range requests {
		if req["method"] == method {
			out = append(out, req)
		}
	}
	return out
}

func requireNoRemoteData(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal inspected value: %v", err)
	}
	if bytes.Contains(b, []byte(fakeCodexRemoteData)) {
		t.Fatalf("remote-controlled payload leaked into inspected value: %s", b)
	}
}

func TestCodexTurnExactRequestAndTwoWarmTurns(t *testing.T) {
	turn1 := fakeSuccessfulTurnOps("turn-1", "agent-1", "first answer")
	last2 := fakeTokenUsage{input: 11, cached: 3, written: 2, output: 7}
	total2 := fakeTokenUsage{input: 22, cached: 6, written: 4, output: 14}
	turn2 := fakeSuccessfulTurnOpsUsage("turn-2", "agent-2", "second answer", last2, total2)
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: turn1}, fakeCodexTurnOps{Start: turn2})
	sess, rec := newTurnSession(t, scenario, func(opts *Options) {
		opts.Continuity = []Entry{{Role: RoleUser, Text: "earlier request"}, {Role: RoleAssistant, Text: "earlier answer"}}
	})

	var evs1, evs2 turnEvents
	res1, err := sess.Turn(turnTestContext(t), "first request", evs1.fn)
	if err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	res2, err := sess.Turn(turnTestContext(t), "second request", evs2.fn)
	if err != nil {
		t.Fatalf("second Turn: %v", err)
	}
	if res1.SessionID != fakeCodexThreadID || res2.SessionID != fakeCodexThreadID {
		t.Fatalf("session ids = %q, %q", res1.SessionID, res2.SessionID)
	}
	if res1.Model != "gpt-5.2-codex" || res2.Model != "gpt-5.2-codex" {
		t.Fatalf("models = %q, %q", res1.Model, res2.Model)
	}
	wantUsage := Usage{InputTokens: 6, CacheReadInputTokens: 3, CacheCreationInputTokens: 2, OutputTokens: 7, Turns: 1}
	if res1.Usage != wantUsage || res2.Usage != wantUsage {
		t.Fatalf("usage = %+v, %+v; want %+v", res1.Usage, res2.Usage, wantUsage)
	}
	if sess.Spent() {
		t.Fatal("session spent after two terminal turns")
	}

	start, requests := readFakeCodexRecord(t, rec)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) != 2 {
		t.Fatalf("turn/start count = %d", len(starts))
	}
	for i, req := range starts {
		if got, want := req["id"], float64(6+i); got != want {
			t.Fatalf("turn %d RPC id = %#v, want %#v", i+1, got, want)
		}
		params := req["params"].(map[string]any)
		requireExactKeys(t, "turn/start params", params, "approvalPolicy", "cwd", "environments", "input", "model", "sandboxPolicy", "threadId", "effort")
		if params["cwd"] != start.Cwd {
			t.Fatalf("turn cwd = %#v, want recorded private cwd %q", params["cwd"], start.Cwd)
		}
		if params["threadId"] != fakeCodexThreadID || params["model"] != "gpt-5.2-codex" || params["effort"] != "high" {
			t.Fatalf("turn correlation/model params wrong: %#v", params)
		}
		if params["approvalPolicy"] != "never" {
			t.Fatalf("approvalPolicy = %#v", params["approvalPolicy"])
		}
		if !reflect.DeepEqual(params["sandboxPolicy"], map[string]any{"type": "readOnly", "networkAccess": false}) {
			t.Fatalf("sandboxPolicy = %#v", params["sandboxPolicy"])
		}
		emptyJSONArray(t, "turn environments", params["environments"])
		input, ok := params["input"].([]any)
		if !ok || len(input) != 1 {
			t.Fatalf("input = %#v", params["input"])
		}
		part := input[0].(map[string]any)
		requireExactKeys(t, "text input", part, "type", "text")
		if part["type"] != "text" {
			t.Fatalf("input type = %#v", part["type"])
		}
		if i == 0 {
			text, _ := part["text"].(string)
			if !strings.Contains(text, "earlier request") || !strings.Contains(text, "earlier answer") || !strings.HasSuffix(text, "first request") {
				t.Fatalf("first turn did not carry text-only continuity: %q", text)
			}
		} else if part["text"] != "second request" {
			t.Fatalf("second turn text = %#v", part["text"])
		}
	}

	wantFirst := []string{"agent.Init", "agent.Delta", "agent.AssistantText"}
	if got := eventTypes(evs1.snapshot()); !reflect.DeepEqual(got, wantFirst) {
		t.Fatalf("first event types = %v, want %v", got, wantFirst)
	}
	wantLater := []string{"agent.Delta", "agent.AssistantText"}
	if got := eventTypes(evs2.snapshot()); !reflect.DeepEqual(got, wantLater) {
		t.Fatalf("second event types = %v, want %v", got, wantLater)
	}
	for n, evs := range [][]Event{evs1.snapshot(), evs2.snapshot()} {
		final, ok := evs[len(evs)-1].(AssistantText)
		if !ok {
			t.Fatalf("turn %d final event = %T", n+1, evs[len(evs)-1])
		}
		wantText := []string{"first answer", "second answer"}[n]
		if final.Text != wantText || final.Replace {
			t.Fatalf("turn %d final = %+v, want %q without replace", n+1, final, wantText)
		}
	}
	initCount, fallbackCount := 0, 0
	for _, ev := range append(evs1.snapshot(), evs2.snapshot()...) {
		switch ev.(type) {
		case Init:
			initCount++
		case ModelFallback:
			fallbackCount++
		}
	}
	if initCount != 1 || fallbackCount != 0 {
		t.Fatalf("session init/fallback count = %d/%d, want exactly one init and no fallback", initCount, fallbackCount)
	}
	requireNoRemoteData(t, evs1.snapshot())
	requireNoRemoteData(t, evs2.snapshot())
}

func TestCodexTurnDeltaFinalReconciliation(t *testing.T) {
	turnID := "turn-reconcile"
	itemID := "agent-reconcile"
	user := fakeUserItem("request")
	started := fakeAgentItem(itemID, "", "")
	final := fakeAgentItem(itemID, "hello streamed world", "final_answer")
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress", user))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress", user)}),
		opNotify("item/started", fakeItemParams("item/started", turnID, started)),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "hello ")),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "streamed")),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", user, final))),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	if _, err := sess.Turn(turnTestContext(t), "request", evs.fn); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	got := evs.snapshot()
	wantTypes := []string{"agent.Init", "agent.Delta", "agent.Delta", "agent.Delta", "agent.AssistantText"}
	if !reflect.DeepEqual(eventTypes(got), wantTypes) {
		t.Fatalf("event types = %v, want %v", eventTypes(got), wantTypes)
	}
	var streamed strings.Builder
	for _, ev := range got {
		if d, ok := ev.(Delta); ok {
			streamed.WriteString(d.Text)
		}
	}
	if streamed.String() != "hello streamed world" {
		t.Fatalf("concatenated deltas = %q", streamed.String())
	}
	finalEvent := got[len(got)-1].(AssistantText)
	if finalEvent.ID != itemID || finalEvent.Text != "hello streamed world" || finalEvent.Replace {
		t.Fatalf("final reconciliation = %+v", finalEvent)
	}
}

func TestCodexTurnContradictoryFinalUsesReplace(t *testing.T) {
	turnID := "turn-replace"
	itemID := "agent-replace"
	started := fakeAgentItem(itemID, "", "")
	final := fakeAgentItem(itemID, "correct final", "final_answer")
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("item/started", fakeItemParams("item/started", turnID, started)),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "wrong partial")),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	if _, err := sess.Turn(turnTestContext(t), "request", evs.fn); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	got := evs.snapshot()
	finalEvent, ok := got[len(got)-1].(AssistantText)
	if !ok || !finalEvent.Replace || finalEvent.Text != "correct final" {
		t.Fatalf("final event = %#v (%T)", got[len(got)-1], got[len(got)-1])
	}
}

func TestCodexTurnAllowedMCPMetadataAndImageResultDiscarded(t *testing.T) {
	turnID := "turn-tool"
	toolStarted := fakeMCPItem("tool-1", "inProgress", "fazai", "screenshot", nil)
	toolDone := fakeMCPItem("tool-1", "completed", "fazai", "screenshot", fakeMCPImageResult())
	agent := fakeAgentItem("agent-tool", "done", "final_answer")
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("item/started", fakeItemParams("item/started", turnID, toolStarted)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, toolDone)),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-tool", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agent)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", toolDone, agent))),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	if _, err := sess.Turn(turnTestContext(t), "request", evs.fn); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	got := evs.snapshot()
	var tools []ToolUse
	for _, ev := range got {
		if tool, ok := ev.(ToolUse); ok {
			tools = append(tools, tool)
		}
	}
	if len(tools) != 1 {
		t.Fatalf("ToolUse count = %d, events %v", len(tools), eventTypes(got))
	}
	if tools[0].ID != "tool-1" || tools[0].Name != "mcp__fazai__screenshot" || len(tools[0].Input) != 0 {
		t.Fatalf("ToolUse = %+v", tools[0])
	}
	requireNoRemoteData(t, got)
}

func TestCodexTurnStartedAndItemsMayPrecedeStartResponse(t *testing.T) {
	turnID := "turn-early"
	itemID := "agent-early"
	final := fakeAgentItem(itemID, "early answer", "final_answer")
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem(itemID, "", ""))),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "early ")),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	if _, err := sess.Turn(turnTestContext(t), "request", evs.fn); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	finalEvent, ok := evs.snapshot()[len(evs.snapshot())-1].(AssistantText)
	if !ok || finalEvent.Text != "early answer" {
		t.Fatalf("final event = %#v", evs.snapshot()[len(evs.snapshot())-1])
	}
}

func TestCodexTurnModelFallbackExactlyOnceAcrossWarmTurns(t *testing.T) {
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: fakeSuccessfulTurnOps("turn-fallback-1", "agent-fallback-1", "one")},
		fakeCodexTurnOps{Start: fakeSuccessfulTurnOps("turn-fallback-2", "agent-fallback-2", "two")},
	)
	sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.Model = "gone-model" })
	var evs1, evs2 turnEvents
	if _, err := sess.Turn(turnTestContext(t), "one", evs1.fn); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if _, err := sess.Turn(turnTestContext(t), "two", evs2.fn); err != nil {
		t.Fatalf("second Turn: %v", err)
	}
	fallbacks := 0
	var fallback ModelFallback
	for _, ev := range append(evs1.snapshot(), evs2.snapshot()...) {
		if fb, ok := ev.(ModelFallback); ok {
			fallbacks++
			fallback = fb
		}
	}
	if fallbacks != 1 || fallback.Requested != "gone-model" || fallback.Effective != "gpt-5.2-codex" {
		t.Fatalf("fallback events = %d, last %+v", fallbacks, fallback)
	}
	_, requests := readFakeCodexRecord(t, rec)
	for _, req := range requestsForMethod(requests, "turn/start") {
		if req["params"].(map[string]any)["model"] != "gpt-5.2-codex" {
			t.Fatalf("turn did not use effective fallback model: %#v", req["params"])
		}
	}
}

func TestCodexTurnUnsupportedEffortIsOmitted(t *testing.T) {
	scenario := turnScriptScenarioStartup(t, "effortunsupported", fakeCodexTurnOps{Start: fakeSuccessfulTurnOps("turn-effort", "agent-effort", "done")})
	sess, rec := newTurnSession(t, scenario, nil)
	if sess.Effort() != "" {
		t.Fatalf("effective effort = %q, want omitted", sess.Effort())
	}
	if _, err := sess.Turn(turnTestContext(t), "request", nil); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	_, requests := readFakeCodexRecord(t, rec)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) != 1 {
		t.Fatalf("turn/start count = %d", len(starts))
	}
	params := starts[0]["params"].(map[string]any)
	requireExactKeys(t, "turn/start params without unsupported effort", params, "approvalPolicy", "cwd", "environments", "input", "model", "sandboxPolicy", "threadId")
	if _, present := params["effort"]; present {
		t.Fatalf("unsupported effort was sent: %#v", params["effort"])
	}
}

func fakeTerminalFailureTurn(turnID, status, kind string) map[string]any {
	turn := fakeTurnObject(turnID, status)
	if kind != "" {
		turn["error"] = map[string]any{"message": "remote detail " + fakeCodexRemoteData, "codexErrorInfo": kind}
	}
	return turn
}

func fakeErrorNoteParams(turnID, kind string, willRetry bool) map[string]any {
	turnErr := map[string]any{"message": "remote detail " + fakeCodexRemoteData}
	if kind != "" {
		turnErr["codexErrorInfo"] = kind
	}
	return map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "willRetry": willRetry, "error": turnErr}
}

func TestCodexTurnAdvisoryErrorNotificationsAwaitAuthoritativeTerminal(t *testing.T) {
	t.Run("retry notice then success", func(t *testing.T) {
		turnID := "turn-advisory-retry"
		agentDone := fakeAgentItem("agent-advisory-retry", "done", "final_answer")
		ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("error", fakeErrorNoteParams(turnID, "serverOverloaded", true)),
			opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-advisory-retry", "", ""))),
			opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
			opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", agentDone))),
		)
		sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
		if _, err := sess.Turn(turnTestContext(t), "request", nil); err != nil {
			t.Fatalf("Turn after advisory retry notice: %v", err)
		}
	})

	t.Run("nonretry model notice then failed model terminal", func(t *testing.T) {
		turnID := "turn-advisory-model"
		ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("error", fakeErrorNoteParams(turnID, "modelNotFound", false)),
			opNotify("turn/completed", fakeTurnParams(fakeTerminalFailureTurn(turnID, "failed", "modelNotFound"))),
		)
		sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
		_, err := sess.Turn(turnTestContext(t), "request", nil)
		if !errors.Is(err, ErrModelUnavailable) {
			t.Fatalf("terminal model error = %v, want ErrModelUnavailable", err)
		}
	})

	t.Run("model notice does not type a different terminal", func(t *testing.T) {
		turnID := "turn-advisory-not-authoritative"
		ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("error", fakeErrorNoteParams(turnID, "modelNotFound", false)),
			opNotify("turn/completed", fakeTurnParams(fakeTerminalFailureTurn(turnID, "failed", "rateLimitExceeded"))),
		)
		sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
		_, err := sess.Turn(turnTestContext(t), "request", nil)
		if err == nil {
			t.Fatal("failed terminal succeeded")
		}
		if errors.Is(err, ErrModelUnavailable) {
			t.Fatalf("advisory model note typed a rate-limit terminal: %v", err)
		}
		var turnErr *TurnError
		if !errors.As(err, &turnErr) || turnErr.Message != "rate limited" {
			t.Fatalf("terminal error = %T %+v, want rate-limit TurnError", err, turnErr)
		}
	})
}

func TestCodexTurnAdvisoryErrorNotificationScopeAndShapeFailClosed(t *testing.T) {
	turnID := "turn-advisory-shape"
	for _, tc := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"wrong thread", func(p map[string]any) { p["threadId"] = "thread-other" }},
		{"wrong turn", func(p map[string]any) { p["turnId"] = "turn-other" }},
		{"error is not object", func(p map[string]any) { p["error"] = "remote detail" }},
		{"missing message", func(p map[string]any) { p["error"] = map[string]any{"codexErrorInfo": "serverOverloaded"} }},
		{"missing willRetry", func(p map[string]any) { delete(p, "willRetry") }},
		{"willRetry is not bool", func(p map[string]any) { p["willRetry"] = "false" }},
		{"numeric error info", func(p map[string]any) { p["error"].(map[string]any)["codexErrorInfo"] = 1 }},
		{"array error info", func(p map[string]any) { p["error"].(map[string]any)["codexErrorInfo"] = []any{"serverOverloaded"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := fakeErrorNoteParams(turnID, "serverOverloaded", false)
			tc.mutate(params)
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("error", params))
			err := requireProtocolTurnFailure(t, ops)
			if err == nil {
				t.Fatal("malformed or mis-scoped advisory error succeeded")
			}
		})
	}
}

func TestCodexTurnAdvisoryObjectErrorInfoIsAcceptedOnlyAsAdvisory(t *testing.T) {
	turnID := "turn-advisory-object-info"
	params := fakeErrorNoteParams(turnID, "", true)
	params["error"].(map[string]any)["codexErrorInfo"] = map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 500}}
	agentDone := fakeAgentItem("agent-advisory-object", "done", "final_answer")
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("error", params),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-advisory-object", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", agentDone))),
	)
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	if _, err := sess.Turn(turnTestContext(t), "request", nil); err != nil {
		t.Fatalf("Turn after object-info advisory notice: %v", err)
	}
}

func TestCodexTurnTerminalFailuresAreTypedWithRequiredRetirement(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      string
		kind        string
		wantSubtype string
		wantMessage string
		model       bool
	}{
		{"rate limit", "failed", "rateLimitExceeded", "failed", "rate limited", false},
		{"model not found", "failed", "modelNotFound", "failed", "the selected model isn't available", true},
		{"interrupted by server", "interrupted", "", "interrupted", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terminal := fakeTerminalFailureTurn("turn-failure", tc.status, tc.kind)
			ops := []map[string]any{
				opNotify("turn/started", fakeTurnParams(fakeTurnObject("turn-failure", "inProgress"))),
				opAnswer(map[string]any{"turn": fakeTurnObject("turn-failure", "inProgress")}),
				opNotify("turn/completed", fakeTurnParams(terminal)),
			}
			sess, rec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
			res, err := sess.Turn(turnTestContext(t), "request", nil)
			if err == nil {
				t.Fatal("Turn succeeded")
			}
			var turnErr *TurnError
			if !errors.As(err, &turnErr) {
				t.Fatalf("error = %T %v, want TurnError", err, err)
			}
			if turnErr.Subtype != tc.wantSubtype || turnErr.Message != tc.wantMessage {
				t.Fatalf("TurnError = %+v", turnErr)
			}
			if errors.Is(err, ErrModelUnavailable) != tc.model {
				t.Fatalf("model unavailable match = %v, error %v", errors.Is(err, ErrModelUnavailable), err)
			}
			if turnErr.Result.Usage.Turns != 1 || turnErr.Result.SessionID != fakeCodexThreadID {
				t.Fatalf("result embedded in TurnError = %+v", turnErr.Result)
			}
			if res.Usage.Turns != 1 || res.SessionID != fakeCodexThreadID {
				t.Fatalf("direct result = %+v", res)
			}
			if tc.model {
				if !sess.Spent() {
					t.Fatal("model terminal failure left the retired session warm")
				}
				select {
				case <-sess.Done():
				default:
					t.Fatal("model terminal failure returned before synchronous reap")
				}
				requireFakeCodexCleanup(t, rec)
			} else if sess.Spent() {
				t.Fatal("ordinary terminal turn failure spent the warm session")
			}
			if strings.Contains(err.Error(), fakeCodexRemoteData) {
				t.Fatalf("remote diagnostic leaked: %q", err.Error())
			}
		})
	}
}

func TestCodexTurnStartRejectedIsFixedErrorAndSessionStaysWarm(t *testing.T) {
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: []map[string]any{opErrorAnswer()}},
		fakeCodexTurnOps{Start: fakeSuccessfulTurnOps("turn-after-reject", "agent-after-reject", "recovered")},
	)
	sess, rec := newTurnSession(t, scenario, func(opts *Options) {
		opts.Continuity = []Entry{{Role: RoleUser, Text: "continuity before rejection"}}
	})
	_, err := sess.Turn(turnTestContext(t), "reject", nil)
	if err == nil || err.Error() != "Codex couldn't start the turn" {
		t.Fatalf("start rejection error = %v", err)
	}
	if strings.Contains(err.Error(), fakeCodexRemoteData) {
		t.Fatalf("RPC error detail leaked: %q", err.Error())
	}
	if sess.Spent() {
		t.Fatal("correlated start rejection spent the session")
	}
	if _, err := sess.Turn(turnTestContext(t), "recover", nil); err != nil {
		t.Fatalf("warm follow-up Turn: %v", err)
	}
	_, requests := readFakeCodexRecord(t, rec)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) != 2 {
		t.Fatalf("turn/start count = %d", len(starts))
	}
	input := starts[1]["params"].(map[string]any)["input"].([]any)[0].(map[string]any)
	text, _ := input["text"].(string)
	if !strings.Contains(text, "continuity before rejection") || !strings.HasSuffix(text, "recover") {
		t.Fatalf("rejection consumed first-turn continuity: %q", text)
	}
}

func TestCodexTurnHarmlessItemsAndLateAccountMetadata(t *testing.T) {
	turnID := "turn-harmless"
	reasoning := fakeReasoningItem("reasoning-1")
	plan := fakePlanItem("plan-1", "step")
	compaction := map[string]any{"type": "contextCompaction", "id": "compact-1"}
	agentStarted := fakeAgentItem("agent-harmless", "", "")
	agentDone := fakeAgentItem("agent-harmless", "done", "final_answer")
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("account/updated", map[string]any{"authMode": "chatgpt", "planType": "plus", "reason": "workspaceRoutingReady"}),
		opNotify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{}}),
		opNotify("item/started", fakeItemParams("item/started", turnID, reasoning)),
		opNotify("item/reasoning/textDelta", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "itemId": "reasoning-1", "delta": "hidden", "contentIndex": 0}),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, reasoning)),
		opNotify("item/started", fakeItemParams("item/started", turnID, plan)),
		opNotify("item/plan/delta", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "itemId": "plan-1", "delta": "hidden"}),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, plan)),
		opNotify("turn/plan/updated", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "explanation": nil, "plan": []any{map[string]any{"status": "completed", "step": "step"}}}),
		opNotify("thread/compacted", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID}),
		opNotify("item/started", fakeItemParams("item/started", turnID, compaction)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, compaction)),
		opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", reasoning, plan, compaction, agentDone))),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	if _, err := sess.Turn(turnTestContext(t), "request", evs.fn); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	want := []string{"agent.Init", "agent.Delta", "agent.AssistantText"}
	if got := eventTypes(evs.snapshot()); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %v, want only assistant text events %v", got, want)
	}
	requireNoRemoteData(t, evs.snapshot())
}

func TestCodexTurnReal1774WarningAndModerationSequence(t *testing.T) {
	turnID := "turn-real-1774"
	itemID := "agent-real-1774"
	user := fakeUserItem("Reply with OK")
	userStarted := fakeUserItem("Reply with OK")
	userDone := fakeUserItem("Reply with OK")
	agentStarted := fakeAgentItem(itemID, "", "")
	agentDone := fakeAgentItem(itemID, "OK", "final_answer")
	ops := []map[string]any{
		opNotify("warning", fakeWarningParams(fakeCodexThreadID, exactCodexCodeModeHostWarning)),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress", user)}),
		opNotify("thread/status/changed", map[string]any{"threadId": fakeCodexThreadID, "status": map[string]any{"type": "active", "activeFlags": []any{}}}),
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress", user))),
		opNotify("account/updated", map[string]any{"authMode": "chatgpt", "planType": "plus", "reason": "workspaceRoutingReady"}),
		opNotify("item/started", fakeItemParams("item/started", turnID, userStarted)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, userDone)),
		opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "O")),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "K")),
		opNotify("turn/moderationMetadata", fakeModerationParams(fakeCodexThreadID, turnID, map[string]any{"presentation": fakeCodexRemoteData})),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
		opNotify("thread/tokenUsage/updated", fakeUsageParams(turnID, 11, 3, 2, 7)),
		opNotify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{}}),
		opNotify("thread/status/changed", map[string]any{"threadId": fakeCodexThreadID, "status": map[string]any{"type": "idle"}}),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", user, agentDone))),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	res, err := sess.Turn(turnTestContext(t), "Reply with OK", evs.fn)
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Cancelled || res.SessionID != fakeCodexThreadID || res.Usage.Turns != 1 {
		t.Fatalf("terminal result = %+v", res)
	}
	got := evs.snapshot()
	want := []string{"agent.Init", "agent.Delta", "agent.Delta", "agent.AssistantText"}
	if !reflect.DeepEqual(eventTypes(got), want) {
		t.Fatalf("events = %v, want %v", eventTypes(got), want)
	}
	final := got[len(got)-1].(AssistantText)
	if final.Text != "OK" || final.Replace {
		t.Fatalf("final assistant event = %+v, want OK", final)
	}
	requireNoRemoteData(t, got)
}

func TestCodexTurnExactCodeModeWarningCorrelationAccepted(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"thread scoped", fakeWarningParams(fakeCodexThreadID, exactCodexCodeModeHostWarning)},
		{"thread omitted", fakeWarningParams(nil, exactCodexCodeModeHostWarning)},
		{"thread null", map[string]any{"message": exactCodexCodeModeHostWarning, "threadId": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnID := "turn-warning-" + strings.ReplaceAll(tc.name, " ", "-")
			ops := append([]map[string]any{opNotify("warning", tc.params)}, fakeTerminalOnlyTurnOps(turnID)...)
			sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
			if _, err := sess.Turn(turnTestContext(t), "request", nil); err != nil {
				t.Fatalf("exact warning before start ack rejected: %v", err)
			}
		})
	}
}

func TestCodexTurnWarningValidationFailsClosed(t *testing.T) {
	turnID := "turn-warning-invalid"
	cases := []struct {
		name   string
		params map[string]any
	}{
		{"different message", fakeWarningParams(fakeCodexThreadID, "untrusted warning "+fakeCodexRemoteData)},
		{"wrong thread", fakeWarningParams("other-thread", exactCodexCodeModeHostWarning)},
		{"numeric thread", map[string]any{"message": exactCodexCodeModeHostWarning, "threadId": 7}},
		{"missing message", map[string]any{"threadId": fakeCodexThreadID}},
		{"null message", map[string]any{"message": nil, "threadId": fakeCodexThreadID}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("warning", tc.params))
			err := requireProtocolTurnFailure(t, ops)
			if !strings.Contains(err.Error(), "warning") {
				t.Fatalf("warning error = %q, want a fixed warning rejection", err.Error())
			}
		})
	}
}

func TestCodexTurnWarningDuplicateKeysFailClosed(t *testing.T) {
	turnID := "turn-warning-duplicate"
	cases := []struct {
		name      string
		rawParams string
	}{
		{"duplicate message", fmt.Sprintf(`{"message":%q,"message":%q,"threadId":%q}`, exactCodexCodeModeHostWarning, exactCodexCodeModeHostWarning, fakeCodexThreadID)},
		{"duplicate thread", fmt.Sprintf(`{"message":%q,"threadId":%q,"threadId":%q}`, exactCodexCodeModeHostWarning, fakeCodexThreadID, fakeCodexThreadID)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opRawNotification("warning", tc.rawParams))
			ops = append(ops, opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed"))))
			err := requireProtocolTurnFailure(t, ops)
			if !strings.Contains(err.Error(), "warning notification was malformed") {
				t.Fatalf("duplicate warning error = %q", err.Error())
			}
		})
	}
}

func TestCodexTurnModerationMetadataValidationFailsClosed(t *testing.T) {
	turnID := "turn-moderation-invalid"
	cases := []struct {
		name   string
		params map[string]any
	}{
		{"missing metadata", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID}},
		{"missing thread", map[string]any{"turnId": turnID, "metadata": map[string]any{}}},
		{"numeric thread", map[string]any{"threadId": 7, "turnId": turnID, "metadata": map[string]any{}}},
		{"numeric turn", map[string]any{"threadId": fakeCodexThreadID, "turnId": 7, "metadata": map[string]any{}}},
		{"wrong thread", fakeModerationParams("other-thread", turnID, map[string]any{"presentation": fakeCodexRemoteData})},
		{"wrong turn", fakeModerationParams(fakeCodexThreadID, "other-turn", map[string]any{"presentation": fakeCodexRemoteData})},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/moderationMetadata", tc.params))
			err := requireProtocolTurnFailure(t, ops)
			if !strings.Contains(err.Error(), "Codex turn protocol violation") {
				t.Fatalf("moderation error = %q, want fixed protocol violation", err.Error())
			}
		})
	}
}

func TestCodexTurnModerationMetadataDuplicateKeysFailClosed(t *testing.T) {
	turnID := "turn-moderation-duplicate"
	cases := []struct {
		name      string
		rawParams string
	}{
		{"duplicate thread", fmt.Sprintf(`{"threadId":%q,"threadId":%q,"turnId":%q,"metadata":{}}`, fakeCodexThreadID, fakeCodexThreadID, turnID)},
		{"duplicate turn", fmt.Sprintf(`{"threadId":%q,"turnId":%q,"turnId":%q,"metadata":{}}`, fakeCodexThreadID, turnID, turnID)},
		{"duplicate metadata", fmt.Sprintf(`{"threadId":%q,"turnId":%q,"metadata":{},"metadata":{}}`, fakeCodexThreadID, turnID)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opRawNotification("turn/moderationMetadata", tc.rawParams))
			ops = append(ops, opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed"))))
			err := requireProtocolTurnFailure(t, ops)
			if !strings.Contains(err.Error(), "turn/moderationMetadata was malformed") {
				t.Fatalf("duplicate moderation metadata error = %q", err.Error())
			}
		})
	}
}

func TestCodexTurnModerationMetadataBeforeKnownTurnFailsClosed(t *testing.T) {
	turnID := "turn-moderation-prestart"
	ops := []map[string]any{
		opNotify("turn/moderationMetadata", fakeModerationParams(fakeCodexThreadID, turnID, map[string]any{"presentation": fakeCodexRemoteData})),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
	}
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "before its turn was known") {
		t.Fatalf("pre-start moderation error = %q", err.Error())
	}
}

func TestCodexTurnModerationMetadataAfterTerminalFailsClosed(t *testing.T) {
	turnID := "turn-moderation-postterminal"
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed"))),
		opNotify("turn/moderationMetadata", fakeModerationParams(fakeCodexThreadID, turnID, map[string]any{"presentation": fakeCodexRemoteData})),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
	}
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "turn/moderationMetadata arrived after the terminal turn") {
		t.Fatalf("post-terminal moderation error = %q", err.Error())
	}
}

func TestCodexTurnMalformedParamsDiagnosticIncludesSafeMethod(t *testing.T) {
	turnID := "turn-malformed-params"
	safeMethod := "vendorProbe/status/changed"
	unsafeMethod := "unsafe method " + fakeCodexRemoteData
	for _, tc := range []struct {
		name    string
		method  string
		wantErr string
	}{
		{"safe method", safeMethod, "Codex turn protocol violation: notification was malformed: " + safeMethod},
		{"unsafe method", unsafeMethod, "Codex turn protocol violation: notification was malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
				opNotify(tc.method, []any{fakeCodexRemoteData}),
			)
			err := requireProtocolTurnFailure(t, ops)
			if err.Error() != tc.wantErr {
				t.Fatalf("malformed-params error = %q, want %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestCodexTurnUnexpectedNotificationDiagnosticIsBounded(t *testing.T) {
	turnID := "turn-unknown-method"
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("vendorProbe/status/changed", map[string]any{"payload": fakeCodexRemoteData}),
	)
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "vendorProbe/status/changed") {
		t.Fatalf("bounded unknown-method error = %q, want safe method token", err.Error())
	}
}

func TestCodexTurnUnexpectedNotificationDiagnosticOmitsUnsafeMethod(t *testing.T) {
	turnID := "turn-unsafe-method"
	method := "unsafe method " + fakeCodexRemoteData
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify(method, map[string]any{"payload": "payload"}),
	)
	err := requireProtocolTurnFailure(t, ops)
	if strings.Contains(err.Error(), "unsafe method") {
		t.Fatalf("unsafe server method leaked in error %q", err.Error())
	}
}

func TestCodexTurnMalformedOrOverlongMethodDiagnosticFailsClosed(t *testing.T) {
	turnID := "turn-malformed-method"
	overlongTotal := strings.Repeat("aa/", 43) + "aa"
	cases := []struct {
		name    string
		op      map[string]any
		method  string
		wantErr string
	}{
		{"missing method", map[string]any{"op": "raw", "line": `{"params":{}}`}, "", "agent process is closed: agent process sent invalid JSON-RPC: neither method nor response id"},
		{"overlong method", opNotify(overlongTotal, map[string]any{}), overlongTotal, "Codex turn protocol violation: server sent an unexpected notification"},
		{"overlong segment", opNotify("a"+strings.Repeat("b", 32), map[string]any{}), "a" + strings.Repeat("b", 32), "Codex turn protocol violation: server sent an unexpected notification"},
		{"digit leading segment", opNotify("1bad/status", map[string]any{}), "1bad/status", "Codex turn protocol violation: server sent an unexpected notification"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), tc.op)
			err := requireProtocolTurnFailure(t, ops)
			if err.Error() != tc.wantErr {
				t.Fatalf("malformed-method error = %q, want fixed %q", err.Error(), tc.wantErr)
			}
			if tc.method != "" && strings.Contains(err.Error(), tc.method) {
				t.Fatalf("malformed server method leaked in error %q", err.Error())
			}
		})
	}
}

func TestCodexTurnUnexpectedAuthUpdateFailsClosed(t *testing.T) {
	turnID := "turn-auth"
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("account/updated", map[string]any{"authMode": "apikey", "planType": "plus", "reason": "workspaceRoutingReady"}),
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if err == nil {
		t.Fatal("Turn succeeded after auth mode changed")
	}
	if !sess.Spent() {
		t.Fatal("session was not spent after unexpected auth update")
	}
}

func requireForbiddenTurn(t *testing.T, ops []map[string]any) (events []Event, err error) {
	t.Helper()
	sess, rec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	_, err = sess.Turn(turnTestContext(t), "request", evs.fn)
	if !errors.Is(err, ErrForbiddenTool) {
		t.Fatalf("Turn error = %v, want ErrForbiddenTool", err)
	}
	if err.Error() != "agent: forbidden tool activity was stopped" {
		t.Fatalf("forbidden error text = %q", err.Error())
	}
	if !sess.Spent() {
		t.Fatal("forbidden activity did not spend the session")
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("forbidden activity returned before the process was reaped")
	}
	requireFakeCodexCleanup(t, rec)
	got := evs.snapshot()
	if len(got) == 0 {
		t.Fatal("no events emitted")
	}
	if _, ok := got[len(got)-1].(ForbiddenTool); !ok {
		t.Fatalf("last event = %T, want empty ForbiddenTool; types %v", got[len(got)-1], eventTypes(got))
	}
	for _, ev := range got {
		if tool, ok := ev.(ToolUse); ok {
			t.Fatalf("forbidden activity emitted ToolUse metadata: %+v", tool)
		}
	}
	requireNoRemoteData(t, got)
	return got, err
}

func forbiddenTurnOps(item map[string]any) []map[string]any {
	turnID := "turn-forbidden"
	return []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("item/started", fakeItemParams("item/started", turnID, item)),
	}
}

func TestCodexTurnForbiddenItemTypesFailClosed(t *testing.T) {
	types := []string{
		"hookPrompt", "functionCallOutput", "commandExecution", "fileChange", "dynamicToolCall",
		"collabAgentToolCall", "subAgentActivity", "webSearch", "imageView", "sleep",
		"imageGeneration", "enteredReviewMode", "exitedReviewMode", "typeNotInSchema",
	}
	for _, typ := range types {
		t.Run(typ, func(t *testing.T) {
			requireForbiddenTurn(t, forbiddenTurnOps(map[string]any{"type": typ, "id": "bad-1"}))
		})
	}
}

func TestCodexTurnServerRequestIsForbidden(t *testing.T) {
	turnID := "turn-server-request"
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		{"op": "emit", "message": map[string]any{"id": 99, "method": "workspace/writeFile", "params": map[string]any{"path": "/tmp/x", "content": fakeCodexRemoteData}}},
	}
	events, _ := requireForbiddenTurn(t, ops)
	if len(events) != 2 {
		t.Fatalf("events = %v, want init then forbidden only", eventTypes(events))
	}
	if _, ok := events[0].(Init); !ok {
		t.Fatalf("first event = %T, want Init", events[0])
	}
}

func TestCodexTurnMCPToolIdentityFailuresAreForbidden(t *testing.T) {
	for _, tc := range []struct {
		name   string
		server string
		tool   string
	}{
		{"other server", "evil", "click"},
		{"native name on fazai server", "fazai", "bash"},
		{"other MCP namespace", "fazai", "mcp__other__click"},
		{"unadvertised fazai tool", "fazai", "type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := fakeMCPItem("bad-tool", "inProgress", tc.server, tc.tool, nil)
			requireForbiddenTurn(t, forbiddenTurnOps(item))
		})
	}
}

func TestCodexTurnMalformedMCPToolItemIsForbidden(t *testing.T) {
	item := map[string]any{"type": "mcpToolCall", "id": "bad-tool", "server": "fazai", "status": "inProgress", "arguments": map[string]any{}}
	requireForbiddenTurn(t, forbiddenTurnOps(item))
}

func requireProtocolTurnFailure(t *testing.T, ops []map[string]any) error {
	t.Helper()
	sess, rec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if err == nil {
		t.Fatal("Turn succeeded after a protocol violation")
	}
	if errors.Is(err, ErrForbiddenTool) {
		t.Fatalf("protocol violation was reported as forbidden: %v", err)
	}
	if !sess.Spent() {
		t.Fatalf("session not spent after protocol error %v", err)
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("protocol failure returned before process cleanup")
	}
	requireFakeCodexCleanup(t, rec)
	if strings.Contains(err.Error(), fakeCodexRemoteData) {
		t.Fatalf("remote-controlled detail leaked in error: %q", err.Error())
	}
	return err
}

func validTurnPrefix(turnID string) []map[string]any {
	return []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
	}
}

func TestCodexTurnProtocolViolationsFailClosed(t *testing.T) {
	turnID := "turn-protocol"
	agentStarted := fakeAgentItem("agent-protocol", "", "")
	agentDone := fakeAgentItem("agent-protocol", "done", "final_answer")
	wrongThreadStarted := fakeTurnParams(fakeTurnObject(turnID, "inProgress"))
	wrongThreadStarted["threadId"] = "other-thread"
	wrongThreadCompletion := fakeTurnParams(fakeTurnObject(turnID, "completed"))
	wrongThreadCompletion["threadId"] = "other-thread"

	cases := []struct {
		name string
		ops  []map[string]any
	}{
		{"wrong start response id", []map[string]any{{"op": "answer", "idOffset": 1, "result": map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}}}},
		{"malformed start response", []map[string]any{opAnswer(map[string]any{})}},
		{"terminal start response", []map[string]any{opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "completed")})}},
		{"wrong thread in started", []map[string]any{opNotify("turn/started", wrongThreadStarted), opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")})}},
		{"started and response name different turns", []map[string]any{
			opNotify("turn/started", fakeTurnParams(fakeTurnObject("turn-a", "inProgress"))),
			opAnswer(map[string]any{"turn": fakeTurnObject("turn-b", "inProgress")}),
		}},
		{"duplicate turn started", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))))},
		{"delta before item start", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, "agent-protocol", "bad")))},
		{"completion before item start", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)))},
		{"duplicate item start", append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
			opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
		)},
		{"overlapping assistant messages", append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
			opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-other", "", ""))),
		)},
		{"item completion missing timestamp", append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
			opNotify("item/completed", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "item": agentDone}),
		)},
		{"completion is not terminal", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))))},
		{"completion names another turn", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/completed", fakeTurnParams(fakeTurnObject("turn-other", "completed"))))},
		{"completion names another thread", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/completed", wrongThreadCompletion))},
		{"usage names another turn", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("thread/tokenUsage/updated", fakeUsageParams("turn-other", 1, 0, 0, 1)))},
		{"unexpected notification", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/diff/updated", map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "diff": fakeCodexRemoteData}))},
		{"approval wait", append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("thread/status/changed", map[string]any{"threadId": fakeCodexThreadID, "status": map[string]any{"type": "active", "activeFlags": []any{"waitingOnApproval"}}}))},
		{"terminal assistant text changed", append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
			opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
			opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", fakeAgentItem("agent-protocol", "different", "final_answer")))),
		)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := requireProtocolTurnFailure(t, tc.ops)
			if !strings.Contains(err.Error(), "Codex turn protocol violation") {
				t.Fatalf("error = %q, want fixed protocol violation", err.Error())
			}
		})
	}
}

func TestCodexTurnMalformedJSONDiesAsClosed(t *testing.T) {
	ops := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject("turn-raw", "inProgress"))),
		{"op": "raw", "line": "not-json"},
	}
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("Turn error = %v, want ErrClosed", err)
	}
	if !sess.Spent() {
		t.Fatal("malformed JSON did not spend session")
	}
}

type asyncTurnOutcome struct {
	res Result
	err error
}

func waitForRecordedRequest(t *testing.T, rec, method string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		content, err := os.ReadFile(rec)
		if err == nil && bytes.Contains(content, []byte(method)) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for recorded %s request", method)
}

func runCancellableTurn(t *testing.T, sess *CodexSession, rec string, cancelAfterRecord bool) (<-chan asyncTurnOutcome, context.CancelFunc, *turnEvents) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	evs := &turnEvents{}
	out := make(chan asyncTurnOutcome, 1)
	go func() {
		res, err := sess.Turn(ctx, "cancel me", evs.fn)
		out <- asyncTurnOutcome{res: res, err: err}
	}()
	if cancelAfterRecord {
		waitForRecordedRequest(t, rec, "turn/start")
	}
	return out, cancel, evs
}

func interruptedTerminalOps(turnID string, ackFirst bool) []map[string]any {
	terminal := opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "interrupted")))
	agentDone := fakeAgentItem("agent-cancelled", "late text", "final_answer")
	suppressed := []map[string]any{
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-cancelled", "", ""))),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, "agent-cancelled", "late ")),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
	}
	ack := opAnswer(map[string]any{})
	var ops []map[string]any
	if ackFirst {
		ops = append(ops, ack)
	}
	ops = append(ops, suppressed...)
	ops = append(ops, terminal)
	if !ackFirst {
		ops = append(ops, ack)
	}
	return ops
}

func TestCodexTurnCancelAckAndTerminalKeepsSessionWarm(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ackFirst bool
	}{
		{"ack then terminal", true},
		{"terminal then ack", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnID := "turn-cancel-" + map[bool]string{true: "ack", false: "late"}[tc.ackFirst]
			startOps := []map[string]any{
				opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
				opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
			}
			scenario := turnScriptScenario(t,
				fakeCodexTurnOps{Start: startOps, Interrupt: interruptedTerminalOps(turnID, tc.ackFirst)},
				fakeCodexTurnOps{Start: fakeSuccessfulTurnOps("turn-after-cancel", "agent-after-cancel", "warm")},
			)
			sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.InterruptTimeout = 500 * time.Millisecond })
			out, cancel, evs := runCancellableTurn(t, sess, rec, true)
			time.Sleep(20 * time.Millisecond)
			cancel()
			select {
			case got := <-out:
				if got.err != nil {
					t.Fatalf("cancelled Turn error: %v", got.err)
				}
				if !got.res.Cancelled || got.res.SessionID != fakeCodexThreadID || got.res.Usage.Turns != 1 {
					t.Fatalf("cancelled result = %+v", got.res)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancelled Turn did not return")
			}
			if sess.Spent() {
				t.Fatal("acknowledged interrupt with terminal proof spent the session")
			}
			for _, ev := range evs.snapshot() {
				switch ev.(type) {
				case Delta, AssistantText, ToolUse:
					t.Fatalf("event emitted after cancellation: %T %+v", ev, ev)
				}
			}

			_, requests := readFakeCodexRecord(t, rec)
			interrupts := requestsForMethod(requests, "turn/interrupt")
			if len(interrupts) != 1 {
				t.Fatalf("interrupt count = %d", len(interrupts))
			}
			if interrupts[0]["id"] != float64(7) {
				t.Fatalf("interrupt RPC id = %#v, want 7 after turn/start id 6", interrupts[0]["id"])
			}
			params := interrupts[0]["params"].(map[string]any)
			requireExactKeys(t, "turn/interrupt params", params, "threadId", "turnId")
			if params["threadId"] != fakeCodexThreadID || params["turnId"] != turnID {
				t.Fatalf("interrupt params = %#v", params)
			}
			if _, err := sess.Turn(turnTestContext(t), "warm follow-up", nil); err != nil {
				t.Fatalf("warm follow-up after cancellation: %v", err)
			}
		})
	}
}

func TestCodexTurnCancelBeforeKnownTurnIDWaitsForStartAckWithinBudget(t *testing.T) {
	turnID := "turn-cancel-before-ack"
	startOps := []map[string]any{
		opSleep(100),
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
	}
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: startOps, Interrupt: interruptedTerminalOps(turnID, true)})
	sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.InterruptTimeout = 500 * time.Millisecond })
	out, cancel, _ := runCancellableTurn(t, sess, rec, true)
	cancel()
	select {
	case got := <-out:
		if got.err != nil {
			t.Fatalf("cancel-before-ack Turn error: %v", got.err)
		}
		if !got.res.Cancelled {
			t.Fatalf("result = %+v, want cancelled", got.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel-before-ack Turn did not return")
	}
	if sess.Spent() {
		t.Fatal("safe cancel before acknowledgement spent the session")
	}
	_, requests := readFakeCodexRecord(t, rec)
	if len(requestsForMethod(requests, "turn/interrupt")) != 1 {
		t.Fatal("cancel before acknowledgement did not send a correlated interrupt after the start ack")
	}
}

func TestCodexTurnCancelTimeoutKillsAndReaps(t *testing.T) {
	for _, tc := range []struct {
		name         string
		interruptOps []map[string]any
	}{
		{"no interrupt ack", nil},
		{"ack without terminal proof", []map[string]any{opAnswer(map[string]any{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			turnID := "turn-cancel-timeout"
			startOps := []map[string]any{
				opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
				opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
			}
			scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: startOps, Interrupt: tc.interruptOps})
			sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.InterruptTimeout = 60 * time.Millisecond })
			out, cancel, _ := runCancellableTurn(t, sess, rec, true)
			time.Sleep(20 * time.Millisecond)
			cancel()
			select {
			case got := <-out:
				if got.err != nil {
					t.Fatalf("interrupt timeout returned error: %v", got.err)
				}
				if !got.res.Cancelled {
					t.Fatalf("result = %+v, want cancelled", got.res)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("interrupt timeout did not return")
			}
			if !sess.Spent() {
				t.Fatal("interrupt timeout did not spend session")
			}
			select {
			case <-sess.Done():
			default:
				t.Fatal("interrupt timeout returned before process reaping and cleanup")
			}
			requireFakeCodexCleanup(t, rec)
			_, requests := readFakeCodexRecord(t, rec)
			if len(requestsForMethod(requests, "turn/interrupt")) != 1 {
				t.Fatal("interrupt request was not recorded")
			}
		})
	}
}

func TestCodexTurnRejectedInterruptFailsClosed(t *testing.T) {
	turnID := "turn-interrupt-rejected"
	startOps := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
	}
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: startOps, Interrupt: []map[string]any{opErrorAnswer()}})
	sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.InterruptTimeout = 500 * time.Millisecond })
	out, cancel, _ := runCancellableTurn(t, sess, rec, true)
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case got := <-out:
		if got.err == nil {
			t.Fatal("rejected interrupt returned nil error")
		}
		if strings.Contains(got.err.Error(), fakeCodexRemoteData) {
			t.Fatalf("interrupt rejection leaked remote detail: %q", got.err.Error())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("rejected interrupt did not return")
	}
	if !sess.Spent() {
		t.Fatal("rejected interrupt did not spend session")
	}
}

func TestCodexTurnProcessLossIsClosedAndReplacementUsesTextContinuity(t *testing.T) {
	turnID := "turn-process-loss"
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), map[string]any{"op": "exit"})
	sess, rec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("process loss error = %v, want ErrClosed", err)
	}
	if !sess.Spent() {
		t.Fatal("process loss did not spend session")
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("process loss returned before reaping")
	}
	requireFakeCodexCleanup(t, rec)

	replacementOps := fakeSuccessfulTurnOps("turn-replacement", "agent-replacement", "replacement")
	replacement, replacementRec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: replacementOps}), func(opts *Options) {
		opts.Continuity = []Entry{{Role: RoleUser, Text: "old user text"}, {Role: RoleStep, Text: "old step text"}, {Role: RoleAssistant, Text: "old assistant text"}}
	})
	if _, err := replacement.Turn(turnTestContext(t), "new request", nil); err != nil {
		t.Fatalf("replacement Turn: %v", err)
	}
	_, requests := readFakeCodexRecord(t, replacementRec)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) != 1 {
		t.Fatalf("replacement turn/start count = %d", len(starts))
	}
	input := starts[0]["params"].(map[string]any)["input"].([]any)[0].(map[string]any)
	text, _ := input["text"].(string)
	for _, want := range []string{"old user text", "old step text", "old assistant text", "new request"} {
		if !strings.Contains(text, want) {
			t.Fatalf("replacement continuity text missing %q: %q", want, text)
		}
	}
}

func TestCodexTurnBusyAndEmptyOrPrecanceledInput(t *testing.T) {
	turnID := "turn-busy"
	startOps := validTurnPrefix(turnID)
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: startOps, Interrupt: interruptedTerminalOps(turnID, true)})
	sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.InterruptTimeout = 500 * time.Millisecond })
	out, cancel, _ := runCancellableTurn(t, sess, rec, true)
	if _, err := sess.Turn(turnTestContext(t), "concurrent", nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent Turn error = %v, want ErrBusy", err)
	}
	cancel()
	select {
	case got := <-out:
		if got.err != nil || !got.res.Cancelled {
			t.Fatalf("first cancelled outcome = %+v, %v", got.res, got.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first turn did not finish after cancellation")
	}

	if _, err := sess.Turn(turnTestContext(t), " \t\n", nil); err == nil || err.Error() != "Codex needs a non-empty message" {
		t.Fatalf("empty message error = %v", err)
	}
	ctx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	res, err := sess.Turn(ctx, "not sent", nil)
	if err != nil || !res.Cancelled {
		t.Fatalf("pre-cancelled outcome = %+v, %v", res, err)
	}
	_, requests := readFakeCodexRecord(t, rec)
	if len(requestsForMethod(requests, "turn/start")) != 1 {
		t.Fatalf("turn/start count = %d, want only the busy first turn", len(requestsForMethod(requests, "turn/start")))
	}
}

func TestCodexTurnTerminalSnapshotSuppliesFinalText(t *testing.T) {
	turnID := "turn-terminal-snapshot"
	final := fakeAgentItem("agent-terminal-snapshot", "snapshot answer", "final_answer")
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	)
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	var evs turnEvents
	if _, err := sess.Turn(turnTestContext(t), "request", evs.fn); err != nil {
		t.Fatalf("Turn: %v", err)
	}
	got := evs.snapshot()
	want := []string{"agent.Init", "agent.Delta", "agent.AssistantText"}
	if !reflect.DeepEqual(eventTypes(got), want) {
		t.Fatalf("events = %v, want %v", eventTypes(got), want)
	}
	if got[len(got)-1].(AssistantText).Text != "snapshot answer" {
		t.Fatalf("final snapshot event = %+v", got[len(got)-1])
	}
}

func TestCodexTurnLatePreviousUsageIsScopedAndCurrentUsageIsVerified(t *testing.T) {
	first := fakeSuccessfulTurnOps("turn-usage-1", "agent-usage-1", "one")
	lateLast := fakeTokenUsage{input: 99, cached: 0, written: 0, output: 1}
	lateTotal := fakeTokenUsage{input: 110, cached: 3, written: 2, output: 8}
	currentLast := fakeTokenUsage{input: 7, cached: 1, written: 1, output: 2}
	currentTotal := fakeTokenUsage{input: 117, cached: 4, written: 3, output: 10}
	second := append(append([]map[string]any{},
		opNotify("turn/started", fakeTurnParams(fakeTurnObject("turn-usage-2", "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject("turn-usage-2", "inProgress")}),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed("turn-usage-1", lateLast, lateTotal)),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed("turn-usage-2", currentLast, currentTotal)),
	),
		opNotify("item/started", fakeItemParams("item/started", "turn-usage-2", fakeAgentItem("agent-usage-2", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", "turn-usage-2", fakeAgentItem("agent-usage-2", "two", "final_answer"))),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject("turn-usage-2", "completed", fakeAgentItem("agent-usage-2", "two", "final_answer")))),
	)
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: first}, fakeCodexTurnOps{Start: second})
	sess, _ := newTurnSession(t, scenario, nil)
	res1, err := sess.Turn(turnTestContext(t), "one", nil)
	if err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	res2, err := sess.Turn(turnTestContext(t), "two", nil)
	if err != nil {
		t.Fatalf("second Turn with late previous usage: %v", err)
	}
	if res1.Usage.InputTokens != 6 || res1.Usage.CacheReadInputTokens != 3 || res1.Usage.CacheCreationInputTokens != 2 {
		t.Fatalf("first usage = %+v", res1.Usage)
	}
	want2 := Usage{InputTokens: 5, CacheReadInputTokens: 1, CacheCreationInputTokens: 1, OutputTokens: 2, Turns: 1}
	if res2.Usage != want2 {
		t.Fatalf("second usage = %+v, want only current turn increments %+v", res2.Usage, want2)
	}
}

func TestCodexTurnMalformedUsageFailsClosed(t *testing.T) {
	turnID := "turn-bad-usage"
	badUsage := fakeUsageParams(turnID, 1, 0, 0, 1)
	usage := badUsage["tokenUsage"].(map[string]any)
	usage["last"].(map[string]any)["inputTokens"] = -1
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("thread/tokenUsage/updated", badUsage))
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "token usage") {
		t.Fatalf("usage error = %q", err.Error())
	}
}

func TestCodexTurnCancellationFromMetadataCallbackBeforeWrite(t *testing.T) {
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: fakeSuccessfulTurnOps("turn-prewrite", "agent-prewrite", "sent later")})
	sess, rec := newTurnSession(t, scenario, func(opts *Options) {
		opts.Continuity = []Entry{{Role: RoleUser, Text: "pre-write continuity"}}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var evs turnEvents
	cancelledInit := false
	fn := func(ev Event) {
		if _, ok := ev.(Init); ok {
			cancelledInit = true
			cancel()
		}
		evs.fn(ev)
	}
	started := time.Now()
	res, err := sess.Turn(ctx, "not written", fn)
	if err != nil {
		t.Fatalf("pre-write cancellation error: %v", err)
	}
	if !cancelledInit || !res.Cancelled {
		t.Fatalf("pre-write cancellation outcome = %+v, init cancel %v", res, cancelledInit)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("pre-write cancellation waited %v for a live warm process", elapsed)
	}
	if sess.Spent() {
		t.Fatal("pre-write cancellation spent a process that received no bytes")
	}
	_, requests := readFakeCodexRecord(t, rec)
	if len(requestsForMethod(requests, "turn/start")) != 0 {
		t.Fatal("pre-write cancellation sent turn/start")
	}

	if _, err := sess.Turn(turnTestContext(t), "written later", nil); err != nil {
		t.Fatalf("warm follow-up after pre-write cancellation: %v", err)
	}
	_, requests = readFakeCodexRecord(t, rec)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) != 1 {
		t.Fatalf("follow-up turn/start count = %d", len(starts))
	}
	input := starts[0]["params"].(map[string]any)["input"].([]any)[0].(map[string]any)
	text, _ := input["text"].(string)
	if !strings.Contains(text, "pre-write continuity") || !strings.HasSuffix(text, "written later") {
		t.Fatalf("pre-write cancellation consumed continuity: %q", text)
	}
}

func requireFileExists(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

func requireQueuedInbound(t *testing.T, sess *CodexSession, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(sess.proc.inbound) >= want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d queued inbound frames, have %d", want, len(sess.proc.inbound))
}

func requirePreflightForbiddenBeforeStart(t *testing.T, frameOp map[string]any) {
	t.Helper()
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	sentPath := filepath.Join(dir, "sent")
	first := append(fakeTerminalOnlyTurnOps("turn-preflight-1"),
		opWaitFile(goPath),
		frameOp,
		opWriteFile(sentPath),
	)
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: first},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-preflight-2")},
	)
	// Keep the fake alive after the client tries to kill its group. stdin still closes, so the
	// fake drains any turn/start bytes the client wrongly wrote before EOF and records them
	// deterministically instead of losing the race with the group kill.
	startProc := func(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
		return startRPCProcessWithKill(ctx, launch, func(*procGroup) error { return nil })
	}
	sess, rec := newTurnSessionWithStarter(t, scenario, startProc)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if err := os.WriteFile(goPath, []byte("go"), 0o600); err != nil {
		t.Fatalf("release fake gate: %v", err)
	}
	requireFileExists(t, sentPath)
	requireQueuedInbound(t, sess, 1)

	_, err := sess.Turn(turnTestContext(t), "two", nil)
	if !errors.Is(err, ErrForbiddenTool) {
		t.Fatalf("preflight forbidden error = %v, want ErrForbiddenTool", err)
	}
	if !sess.Spent() {
		t.Fatal("queued forbidden frame did not spend the session")
	}
	_, requests := readFakeCodexRecord(t, rec)
	if got := len(requestsForMethod(requests, "turn/start")); got != 1 {
		t.Fatalf("turn/start count after queued forbidden frame = %d, want 1", got)
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnPreflightDrainsQueuedForbiddenFrameBeforeStart(t *testing.T) {
	nativeItem := map[string]any{"type": "commandExecution", "id": "native-preflight"}
	unapprovedMCP := fakeMCPItem("unapproved-preflight", "inProgress", "evil", "click", nil)
	for _, tc := range []struct {
		name string
		op   map[string]any
	}{
		{"native item notification", opNotify("item/commandExecution/outputDelta", map[string]any{})},
		{"server request", map[string]any{"op": "emit", "message": map[string]any{"id": 99, "method": "workspace/writeFile", "params": map[string]any{"path": "/tmp/x", "content": fakeCodexRemoteData}}}},
		{"native item started", opNotify("item/started", fakeItemParams("item/started", "turn-preflight-1", nativeItem))},
		{"native item completed", opNotify("item/completed", fakeItemParams("item/completed", "turn-preflight-1", nativeItem))},
		{"unapproved MCP item started", opNotify("item/started", fakeItemParams("item/started", "turn-preflight-1", unapprovedMCP))},
		{"unapproved MCP item completed", opNotify("item/completed", fakeItemParams("item/completed", "turn-preflight-1", unapprovedMCP))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requirePreflightForbiddenBeforeStart(t, tc.op)
		})
	}
}

func TestCodexTurnPreflightFullDrainWithPendingQueueFailsBeforeStart(t *testing.T) {
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-preflight-full")})
	sess, rec := newTurnSession(t, scenario, nil)
	params, _ := json.Marshal(map[string]any{"rateLimits": map[string]any{}})
	frame := rpcMessage{Method: "account/rateLimits/updated", Params: params}
	queue := make(chan rpcMessage, inboundBuffer+1)
	for i := 0; i < inboundBuffer+1; i++ {
		queue <- frame
	}
	run := &codexTurnRun{
		session:    sess,
		fn:         func(Event) {},
		ctx:        turnTestContext(t),
		startedAt:  time.Now(),
		items:      map[string]*codexTurnItemState{},
		emitEvents: true,
	}

	drainErr := run.drainQueuedBeforeStart(queue)
	if drainErr == nil {
		t.Fatal("preflight accepted a queue with inbound frames still pending")
	}
	if errors.Is(drainErr, ErrForbiddenTool) {
		t.Fatalf("full preflight queue was misclassified as forbidden: %v", drainErr)
	}
	if !strings.Contains(drainErr.Error(), "inbound activity remained queued before turn start") {
		t.Fatalf("full preflight queue error = %v, want the residual-queue guard", drainErr)
	}
	if got := len(queue); got != 1 {
		t.Fatalf("pending frames after bounded preflight drain = %d, want 1", got)
	}
	_, err := run.handleFailure(drainErr)
	if err == nil || err.Error() != drainErr.Error() {
		t.Fatalf("handleFailure error = %v, want residual-queue preflight error %v", err, drainErr)
	}
	_, requests := readFakeCodexRecord(t, rec)
	if got := len(requestsForMethod(requests, "turn/start")); got != 0 {
		t.Fatalf("turn/start count with a still-full preflight queue = %d, want 0", got)
	}
	if !sess.Spent() {
		t.Fatal("still-full preflight queue did not spend the session")
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnPreflightAcceptsBenignMetadataAndLateUsage(t *testing.T) {
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	sentPath := filepath.Join(dir, "sent")
	firstID := "turn-preflight-benign-1"
	secondID := "turn-preflight-benign-2"
	lateLast := fakeTokenUsage{input: 1, cached: 0, written: 0, output: 1}
	lateTotal := fakeTokenUsage{input: 12, cached: 3, written: 2, output: 8}
	first := append(fakeSuccessfulTurnOps(firstID, "agent-preflight-benign-1", "one"),
		opWaitFile(goPath),
		opNotify("account/updated", map[string]any{"authMode": "chatgpt", "planType": "plus", "reason": "workspaceRoutingReady"}),
		opNotify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{}}),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(firstID, lateLast, lateTotal)),
		opNotify("thread/status/changed", map[string]any{"threadId": fakeCodexThreadID, "status": map[string]any{"type": "idle"}}),
		opWriteFile(sentPath),
	)
	second := fakeTerminalOnlyTurnOps(secondID)
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: first}, fakeCodexTurnOps{Start: second})
	sess, rec := newTurnSession(t, scenario, nil)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if err := os.WriteFile(goPath, []byte("go"), 0o600); err != nil {
		t.Fatalf("release fake gate: %v", err)
	}
	requireFileExists(t, sentPath)
	requireQueuedInbound(t, sess, 4)
	if _, err := sess.Turn(turnTestContext(t), "two", nil); err != nil {
		t.Fatalf("second Turn after benign preflight frames: %v", err)
	}
	_, requests := readFakeCodexRecord(t, rec)
	if got := len(requestsForMethod(requests, "turn/start")); got != 2 {
		t.Fatalf("turn/start count after benign preflight = %d, want 2", got)
	}
}

func TestCodexTurnPreflightAcceptsDisabledRemoteControlBeforeSecondPrompt(t *testing.T) {
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	sentPath := filepath.Join(dir, "sent")
	first := append(fakeTerminalOnlyTurnOps("turn-preflight-remote-ok-1"),
		opWaitFile(goPath),
		opNotify("remoteControl/status/changed", fakeCodexRemoteControlParams("disabled")),
		opWriteFile(sentPath),
	)
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: first},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-preflight-remote-ok-2")},
	)
	sess, rec := newTurnSession(t, scenario, nil)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if err := os.WriteFile(goPath, []byte("go"), 0o600); err != nil {
		t.Fatalf("release fake gate: %v", err)
	}
	requireFileExists(t, sentPath)
	requireQueuedInbound(t, sess, 1)
	if _, err := sess.Turn(turnTestContext(t), "two", nil); err != nil {
		t.Fatalf("second Turn after disabled remote-control metadata: %v", err)
	}
	_, requests := readFakeCodexRecord(t, rec)
	if got := len(requestsForMethod(requests, "turn/start")); got != 2 {
		t.Fatalf("turn/start count after disabled remote-control metadata = %d, want 2", got)
	}
}

func TestCodexTurnPreflightRejectsRemoteControlUnlessExactlyDisabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   map[string]any
	}{
		{"enabled", opNotify("remoteControl/status/changed", fakeCodexRemoteControlParams("enabled"))},
		{"active", opNotify("remoteControl/status/changed", fakeCodexRemoteControlParams("active"))},
		{"malformed status type", opNotify("remoteControl/status/changed", fakeCodexRemoteControlParams("malformedstatus"))},
		{"missing status", opNotify("remoteControl/status/changed", fakeCodexRemoteControlParams("missingstatus"))},
		{"duplicate status", map[string]any{"op": "raw", "line": fakeCodexDuplicateRemoteControlStatusLine()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			goPath := filepath.Join(dir, "go")
			sentPath := filepath.Join(dir, "sent")
			first := append(fakeTerminalOnlyTurnOps("turn-preflight-remote-1"),
				opWaitFile(goPath),
				tc.op,
				opWriteFile(sentPath),
			)
			scenario := turnScriptScenario(t,
				fakeCodexTurnOps{Start: first},
				fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-preflight-remote-2")},
			)
			sess, rec := newTurnSession(t, scenario, nil)
			if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
				t.Fatalf("first Turn: %v", err)
			}
			if err := os.WriteFile(goPath, []byte("go"), 0o600); err != nil {
				t.Fatalf("release fake gate: %v", err)
			}
			requireFileExists(t, sentPath)
			requireQueuedInbound(t, sess, 1)

			_, err := sess.Turn(turnTestContext(t), "two", nil)
			if err == nil {
				t.Fatal("second Turn accepted unsafe remote-control metadata")
			}
			if errors.Is(err, ErrForbiddenTool) {
				t.Fatalf("unsafe remote-control metadata was misclassified as forbidden: %v", err)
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
			if !sess.Spent() {
				t.Fatal("unsafe remote-control metadata did not spend the session")
			}
			_, requests := readFakeCodexRecord(t, rec)
			if got := len(requestsForMethod(requests, "turn/start")); got != 1 {
				t.Fatalf("turn/start count after unsafe remote-control metadata = %d, want 1", got)
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func requirePreflightStaleBeforeStart(t *testing.T, frameOp map[string]any) {
	t.Helper()
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	sentPath := filepath.Join(dir, "sent")
	firstID := "turn-preflight-stale-1"
	first := append(fakeTerminalOnlyTurnOps(firstID),
		opWaitFile(goPath),
		frameOp,
		opWriteFile(sentPath),
	)
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: first},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-preflight-stale-2")},
	)
	sess, rec := newTurnSession(t, scenario, nil)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if err := os.WriteFile(goPath, []byte("go"), 0o600); err != nil {
		t.Fatalf("release fake gate: %v", err)
	}
	requireFileExists(t, sentPath)
	requireQueuedInbound(t, sess, 1)
	_, err := sess.Turn(turnTestContext(t), "two", nil)
	if err == nil {
		t.Fatal("stale turn activity before start succeeded")
	}
	if errors.Is(err, ErrForbiddenTool) {
		t.Fatalf("ordinary stale turn activity was misclassified as forbidden: %v", err)
	}
	_, requests := readFakeCodexRecord(t, rec)
	if got := len(requestsForMethod(requests, "turn/start")); got != 1 {
		t.Fatalf("turn/start count after stale preflight activity = %d, want 1", got)
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnPreflightRejectsStaleTurnActivityBeforeStart(t *testing.T) {
	staleItem := fakeAgentItem("agent-stale-preflight", "", "")
	for _, tc := range []struct {
		name string
		op   map[string]any
	}{
		{"item activity", opNotify("item/started", fakeItemParams("item/started", "turn-preflight-stale-1", staleItem))},
		{"fresh turn started", opNotify("turn/started", fakeTurnParams(fakeTurnObject("turn-preflight-unowned", "inProgress")))},
		{"exact warning", opNotify("warning", fakeWarningParams(fakeCodexThreadID, exactCodexCodeModeHostWarning))},
		{"moderation metadata", opNotify("turn/moderationMetadata", fakeModerationParams(fakeCodexThreadID, "turn-preflight-stale-1", map[string]any{"presentation": fakeCodexRemoteData}))},
		{"unsolicited id zero response", map[string]any{"op": "emit", "message": map[string]any{"id": 0, "result": map[string]any{"turn": fakeTurnObject("turn-preflight-response", "inProgress")}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requirePreflightStaleBeforeStart(t, tc.op)
		})
	}
}

func TestCodexTurnPreviousTurnIDReplayFailsClosed(t *testing.T) {
	turnID := "turn-replayed"
	first := fakeSuccessfulTurnOps(turnID, "agent-replay-1", "one")
	replay := []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
	}
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: first}, fakeCodexTurnOps{Start: replay})
	sess, rec := newTurnSession(t, scenario, nil)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	_, err := sess.Turn(turnTestContext(t), "two", nil)
	if err == nil {
		t.Fatal("replayed previous turn id succeeded")
	}
	if !strings.Contains(err.Error(), "reused a previous turn id") {
		t.Fatalf("replay error = %q", err.Error())
	}
	if !sess.Spent() {
		t.Fatal("turn id replay did not spend the session")
	}
	requireFakeCodexCleanup(t, rec)
}

func fakeTerminalOnlyTurnOps(turnID string) []map[string]any {
	return []map[string]any{
		opNotify("turn/started", fakeTurnParams(fakeTurnObject(turnID, "inProgress"))),
		opAnswer(map[string]any{"turn": fakeTurnObject(turnID, "inProgress")}),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed"))),
	}
}

func TestCodexTurnFirstTurnIDReplayOnThirdTurnFailsClosed(t *testing.T) {
	turnID := "turn-replay-first"
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps(turnID)},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-replay-middle")},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps(turnID)},
	)
	sess, rec := newTurnSession(t, scenario, nil)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if _, err := sess.Turn(turnTestContext(t), "two", nil); err != nil {
		t.Fatalf("second Turn: %v", err)
	}
	_, err := sess.Turn(turnTestContext(t), "three", nil)
	if err == nil {
		t.Fatal("third-turn replay of the first turn id succeeded")
	}
	if !strings.Contains(err.Error(), "reused a previous turn id") {
		t.Fatalf("third-turn replay error = %q", err.Error())
	}
	if !sess.Spent() {
		t.Fatal("non-immediate turn id replay did not spend the session")
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnOversizeTurnIDFailsClosed(t *testing.T) {
	turnID := strings.Repeat("t", 257)
	ops := fakeTerminalOnlyTurnOps(turnID)
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "turn id") {
		t.Fatalf("oversize turn id error = %q", err.Error())
	}
}

func TestCodexTurnSeenTurnIDCapacityRetiresBeforeNewStart(t *testing.T) {
	scenario := turnScriptScenario(t,
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-capacity-1")},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-capacity-2")},
	)
	sess, rec := newTurnSession(t, scenario, nil)
	sess.maxSeenTurnIDs = 1
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	_, err := sess.Turn(turnTestContext(t), "two", nil)
	if err == nil {
		t.Fatal("turn beyond the seen-id capacity succeeded")
	}
	_, requests := readFakeCodexRecord(t, rec)
	if got := len(requestsForMethod(requests, "turn/start")); got != 1 {
		t.Fatalf("turn/start count after capacity retirement = %d, want 1", got)
	}
	if !strings.Contains(err.Error(), "turn-id tracking limit") {
		t.Fatalf("capacity error = %q", err.Error())
	}
	if !sess.Spent() {
		t.Fatal("capacity exhaustion did not retire the session")
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("capacity exhaustion returned before synchronous reap")
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnAssistantTextBudgetSpansFinalOnlyMessages(t *testing.T) {
	turnID := "turn-assistant-budget"
	first := fakeAgentItem("agent-budget-1", "123456", "final_answer")
	second := fakeAgentItem("agent-budget-2", "789", "final_answer")
	third := fakeAgentItem("agent-budget-3", "ab", "final_answer")
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-budget-1", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, first)),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-budget-2", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, second)),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-budget-3", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, third)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", first, second, third))),
	)
	sess, rec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	sess.assistantTextLimit = 10
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if err == nil {
		t.Fatal("assistant text beyond the turn budget succeeded")
	}
	if !strings.Contains(err.Error(), "assistant text") {
		t.Fatalf("assistant budget error = %q", err.Error())
	}
	if !sess.Spent() {
		t.Fatal("assistant budget failure did not spend the session")
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnAssistantBudgetCountsUniqueStreamedTextOnce(t *testing.T) {
	turnID := "turn-assistant-budget-overlap"
	final := fakeAgentItem("agent-budget-overlap", "hello world", "final_answer")
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-budget-overlap", "", ""))),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, "agent-budget-overlap", "hello ")),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	)
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	sess.assistantTextLimit = 11
	if _, err := sess.Turn(turnTestContext(t), "request", nil); err != nil {
		t.Fatalf("overlapping delta/final assistant text was double-counted: %v", err)
	}
}

func TestCodexTurnAssistantBudgetCountsContradictoryReplacement(t *testing.T) {
	turnID := "turn-assistant-budget-replace"
	final := fakeAgentItem("agent-budget-replace", "replace", "final_answer")
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-budget-replace", "", ""))),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, "agent-budget-replace", "wrong")),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	)
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	sess.assistantTextLimit = 11
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if err == nil {
		t.Fatal("contradictory replacement escaped the assistant text budget")
	}
	if !strings.Contains(err.Error(), "assistant text") {
		t.Fatalf("replacement budget error = %q", err.Error())
	}
}

func TestCodexTurnCompletedTerminalCannotLeaveIncompleteTool(t *testing.T) {
	turnID := "turn-incomplete-tool"
	tool := fakeMCPItem("tool-incomplete", "inProgress", "fazai", "screenshot", nil)
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("item/started", fakeItemParams("item/started", turnID, tool)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed"))),
	)
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "left tool or assistant items active") {
		t.Fatalf("incomplete terminal error = %q", err.Error())
	}
}

func TestCodexTurnCancelWithIncompleteToolRetiresProcess(t *testing.T) {
	turnID := "turn-cancel-incomplete-tool"
	tool := fakeMCPItem("tool-cancel-incomplete", "inProgress", "fazai", "screenshot", nil)
	startOps := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("item/started", fakeItemParams("item/started", turnID, tool)),
	)
	interruptOps := []map[string]any{
		opAnswer(map[string]any{}),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "interrupted"))),
	}
	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: startOps, Interrupt: interruptOps})
	sess, rec := newTurnSession(t, scenario, func(opts *Options) { opts.InterruptTimeout = 500 * time.Millisecond })
	out, cancel, _ := runCancellableTurn(t, sess, rec, true)
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case got := <-out:
		if got.err != nil {
			t.Fatalf("cancelled incomplete-tool Turn error: %v", got.err)
		}
		if !got.res.Cancelled {
			t.Fatalf("result = %+v, want cancelled", got.res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled incomplete-tool Turn did not return")
	}
	if !sess.Spent() {
		t.Fatal("interrupted terminal with an incomplete tool stayed warm")
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("incomplete-tool retirement returned before reaping")
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnFailedTerminalWithIncompleteAssistantRetiresProcess(t *testing.T) {
	turnID := "turn-failed-incomplete"
	started := fakeAgentItem("agent-failed-incomplete", "", "")
	terminal := fakeTerminalFailureTurn(turnID, "failed", "rateLimitExceeded")
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("item/started", fakeItemParams("item/started", turnID, started)),
		opNotify("turn/completed", fakeTurnParams(terminal)),
	)
	sess, rec := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if err == nil {
		t.Fatal("failed terminal succeeded")
	}
	var turnErr *TurnError
	if !errors.As(err, &turnErr) {
		t.Fatalf("error = %T %v, want TurnError", err, err)
	}
	if turnErr.Subtype != "failed" || turnErr.Message != "rate limited" {
		t.Fatalf("TurnError = %+v", turnErr)
	}
	if !sess.Spent() {
		t.Fatal("failed terminal with incomplete assistant stayed warm")
	}
	requireFakeCodexCleanup(t, rec)
}

func TestCodexTurnFailureCloseErrorsArePreserved(t *testing.T) {
	killSentinel := errors.New("injected group kill failure")
	cleanupSentinel := errors.New("injected cleanup failure")
	for _, tc := range []struct {
		name    string
		group   bool
		cleanup bool
	}{
		{"group kill failure", true, false},
		{"cleanup failure", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startProc := func(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
				if tc.cleanup {
					original := launch.cleanup
					launch.cleanup = func() error {
						err := original()
						if err != nil {
							return errors.Join(err, cleanupSentinel)
						}
						return cleanupSentinel
					}
				}
				if !tc.group {
					return startRPCProcess(ctx, launch)
				}
				failed := false
				return startRPCProcessWithKill(ctx, launch, func(group *procGroup) error {
					if !failed {
						failed = true
						return killSentinel
					}
					return defaultRPCKillGroup(group)
				})
			}
			item := fakeMCPItem("bad-tool-close-error", "inProgress", "evil", "click", nil)
			scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: forbiddenTurnOps(item)})
			sess, rec := newTurnSessionWithStarter(t, scenario, startProc)
			_, err := sess.Turn(turnTestContext(t), "request", nil)
			if !errors.Is(err, ErrForbiddenTool) {
				t.Fatalf("error = %v, want forbidden sentinel to survive close errors", err)
			}
			if tc.group {
				var groupErr *tools.GroupKillError
				if !errors.As(err, &groupErr) {
					t.Fatalf("error = %T %v, want typed GroupKillError", err, err)
				}
				if !errors.Is(err, killSentinel) {
					t.Fatalf("error = %v, want injected kill cause", err)
				}
			}
			if tc.cleanup && !errors.Is(err, cleanupSentinel) {
				t.Fatalf("error = %v, want injected cleanup cause", err)
			}
			select {
			case <-sess.Done():
			default:
				t.Fatal("failure with close error returned before reaping")
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func TestCodexTurnModelUnavailableIsNotRetriedWhenRetirementCloseFails(t *testing.T) {
	killSentinel := errors.New("injected model retirement group kill failure")
	cleanupSentinel := errors.New("injected model retirement cleanup failure")
	for _, tc := range []struct {
		name       string
		group      bool
		cleanup    bool
		incomplete bool
	}{
		{"clean terminal group kill failure", true, false, false},
		{"clean terminal cleanup failure", false, true, false},
		{"incomplete item group kill failure", true, false, true},
		{"incomplete item cleanup failure", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startProc := func(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
				if tc.cleanup {
					original := launch.cleanup
					launch.cleanup = func() error {
						err := original()
						if err != nil {
							return errors.Join(err, cleanupSentinel)
						}
						return cleanupSentinel
					}
				}
				if !tc.group {
					return startRPCProcess(ctx, launch)
				}
				failed := false
				return startRPCProcessWithKill(ctx, launch, func(group *procGroup) error {
					if !failed {
						failed = true
						return killSentinel
					}
					return defaultRPCKillGroup(group)
				})
			}
			turnID := "turn-model-retire-close-failure"
			terminal := fakeTerminalFailureTurn(turnID, "failed", "modelNotFound")
			ops := append([]map[string]any{}, validTurnPrefix(turnID)...)
			if tc.incomplete {
				tool := fakeMCPItem("tool-model-retire", "inProgress", "fazai", "screenshot", nil)
				ops = append(ops, opNotify("item/started", fakeItemParams("item/started", turnID, tool)))
			}
			ops = append(ops, opNotify("turn/completed", fakeTurnParams(terminal)))
			scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: ops})
			sess, rec := newTurnSessionWithStarter(t, scenario, startProc)
			_, err := sess.Turn(turnTestContext(t), "request", nil)
			if err == nil {
				t.Fatal("failed terminal succeeded")
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Fatalf("unproven retirement retained retryable model sentinel: %v", err)
			}
			var turnErr *TurnError
			if !errors.As(err, &turnErr) || turnErr.Subtype != "failed" || turnErr.Message != "the selected model isn't available" {
				t.Fatalf("error = %T %v, want ordinary failed TurnError joined with cleanup", err, err)
			}
			if tc.group {
				var groupErr *tools.GroupKillError
				if !errors.As(err, &groupErr) || !errors.Is(err, killSentinel) {
					t.Fatalf("error = %T %v, want typed group kill cause", err, err)
				}
			}
			if tc.cleanup && !errors.Is(err, cleanupSentinel) {
				t.Fatalf("error = %v, want cleanup cause", err)
			}
			select {
			case <-sess.Done():
			default:
				t.Fatal("model retirement close failure returned before reaping")
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

func TestCodexTurnNativeItemNotificationsAreForbidden(t *testing.T) {
	for _, method := range []string{
		"item/commandExecution/outputDelta",
		"item/commandExecution/terminalInteraction",
		"item/fileChange/outputDelta",
		"item/fileChange/patchUpdated",
		"item/mcpToolCall/progress",
		"item/autoApprovalReview/started",
		"item/autoApprovalReview/completed",
	} {
		t.Run(method, func(t *testing.T) {
			turnID := "turn-native-notification"
			params := map[string]any{"threadId": fakeCodexThreadID, "turnId": turnID, "itemId": "native-1", "delta": fakeCodexRemoteData}
			ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify(method, params))
			requireForbiddenTurn(t, ops)
		})
	}
}

func TestCodexTurnItemIDsAndCountAreBounded(t *testing.T) {
	t.Run("long item id", func(t *testing.T) {
		turnID := "turn-long-item-id"
		item := fakeReasoningItem(strings.Repeat("x", codexMaxItemIDBytes+1))
		ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
			opNotify("item/started", fakeItemParams("item/started", turnID, item)),
		)
		err := requireProtocolTurnFailure(t, ops)
		if !strings.Contains(err.Error(), "item was malformed") {
			t.Fatalf("long item id error = %q", err.Error())
		}
	})

	t.Run("item count", func(t *testing.T) {
		turnID := "turn-too-many-items"
		ops := append([]map[string]any{}, validTurnPrefix(turnID)...)
		ops = append(ops,
			map[string]any{"op": "reasoningRange", "count": codexMaxTurnItems, "turnId": turnID, "prefix": "reasoning-"},
			opNotify("item/started", fakeItemParams("item/started", turnID, fakeReasoningItem("reasoning-overflow"))),
		)
		err := requireProtocolTurnFailure(t, ops)
		if !strings.Contains(err.Error(), "too many items") {
			t.Fatalf("item count error = %q", err.Error())
		}
	})
}

func TestCodexTurnUsageSumsModelRequestIncrements(t *testing.T) {
	turnID := "turn-usage-multi"
	final := fakeAgentItem("agent-usage-multi", "done", "final_answer")
	firstLast := fakeTokenUsage{input: 11, cached: 3, written: 2, output: 7}
	firstTotal := firstLast
	secondLast := fakeTokenUsage{input: 5, cached: 1, written: 1, output: 2}
	secondTotal := fakeTokenUsage{input: 16, cached: 4, written: 3, output: 9}
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(turnID, firstLast, firstTotal)),
		// Rate-limit-only and estimate refreshes repeat the same last/total snapshot; they are
		// not another model-request increment and must not be billed a second time.
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(turnID, firstLast, firstTotal)),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(turnID, secondLast, secondTotal)),
		opNotify("item/started", fakeItemParams("item/started", turnID, fakeAgentItem("agent-usage-multi", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	)
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	res, err := sess.Turn(turnTestContext(t), "request", nil)
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	want := Usage{InputTokens: 9, CacheReadInputTokens: 4, CacheCreationInputTokens: 3, OutputTokens: 9, Turns: 1}
	if res.Usage != want {
		t.Fatalf("usage = %+v, want summed request increments %+v", res.Usage, want)
	}
}

func TestCodexTurnContextWindowUsageResetDoesNotBillSyntheticFill(t *testing.T) {
	usageParams := func(turnID string, last, total map[string]any) map[string]any {
		return map[string]any{
			"threadId": fakeCodexThreadID, "turnId": turnID,
			"tokenUsage": map[string]any{"last": last, "total": total, "modelContextWindow": 1000},
		}
	}
	firstID := "turn-usage-reset-1"
	firstUsage := fakeTokenUsage{input: 11, cached: 3, written: 2, output: 7}
	fillLast := fakeUsageBreakdown(fakeTokenUsage{})
	fillLast["totalTokens"] = int64(989)
	fillTotal := fakeUsageBreakdown(fakeTokenUsage{})
	fillTotal["totalTokens"] = int64(1000)
	first := append(append([]map[string]any{}, validTurnPrefix(firstID)...),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(firstID, firstUsage, firstUsage)),
		opNotify("thread/tokenUsage/updated", usageParams(firstID, fillLast, fillTotal)),
		opNotify("turn/completed", fakeTurnParams(fakeTerminalFailureTurn(firstID, "failed", "contextWindowExceeded"))),
	)

	secondID := "turn-usage-reset-2"
	secondLast := fakeUsageBreakdown(fakeTokenUsage{input: 5, cached: 1, written: 1, output: 2})
	secondTotal := fakeUsageBreakdown(fakeTokenUsage{input: 5, cached: 1, written: 1, output: 2})
	// The next real response is appended to the synthetic full-window totalTokens marker, while
	// its measured input/output components restart from the reset zero baseline.
	secondTotal["totalTokens"] = int64(1007)
	agentDone := fakeAgentItem("agent-usage-reset-2", "two", "final_answer")
	second := append(append([]map[string]any{}, validTurnPrefix(secondID)...),
		opNotify("thread/tokenUsage/updated", usageParams(secondID, secondLast, secondTotal)),
		opNotify("item/started", fakeItemParams("item/started", secondID, fakeAgentItem("agent-usage-reset-2", "", ""))),
		opNotify("item/completed", fakeItemParams("item/completed", secondID, agentDone)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(secondID, "completed", agentDone))),
	)

	scenario := turnScriptScenario(t, fakeCodexTurnOps{Start: first}, fakeCodexTurnOps{Start: second})
	sess, _ := newTurnSession(t, scenario, nil)
	res1, err := sess.Turn(turnTestContext(t), "one", nil)
	if err == nil {
		t.Fatal("context-window terminal succeeded")
	}
	want1 := Usage{InputTokens: 6, CacheReadInputTokens: 3, CacheCreationInputTokens: 2, OutputTokens: 7, Turns: 1}
	if res1.Usage != want1 {
		t.Fatalf("first usage = %+v, want real usage without synthetic fill %+v", res1.Usage, want1)
	}
	res2, err := sess.Turn(turnTestContext(t), "two", nil)
	if err != nil {
		t.Fatalf("second Turn after usage reset: %v", err)
	}
	want2 := Usage{InputTokens: 3, CacheReadInputTokens: 1, CacheCreationInputTokens: 1, OutputTokens: 2, Turns: 1}
	if res2.Usage != want2 {
		t.Fatalf("second usage = %+v, want post-reset increment %+v", res2.Usage, want2)
	}
}

func TestCodexTurnCacheUsageExceedingInputFailsClosed(t *testing.T) {
	turnID := "turn-cache-overflow-usage"
	badUsage := fakeUsageParams(turnID, 10, 6, 5, 1)
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("thread/tokenUsage/updated", badUsage))
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "token usage") {
		t.Fatalf("cache usage error = %q", err.Error())
	}
}

func TestCodexTurnRegressingCumulativeUsageFailsClosed(t *testing.T) {
	turnID := "turn-regressing-usage"
	first := fakeTokenUsage{input: 10, cached: 2, written: 1, output: 4}
	regressed := fakeTokenUsage{input: 9, cached: 2, written: 1, output: 4}
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(turnID, first, first)),
		opNotify("thread/tokenUsage/updated", fakeUsageParamsDetailed(turnID, regressed, regressed)),
	)
	err := requireProtocolTurnFailure(t, ops)
	if !strings.Contains(err.Error(), "token usage") {
		t.Fatalf("regressing usage error = %q", err.Error())
	}
}

func TestCodexTurnNonFailedTurnCarryingErrorFailsClosed(t *testing.T) {
	t.Run("start response inProgress error", func(t *testing.T) {
		turnID := "turn-start-error-inconsistent"
		turn := fakeTerminalFailureTurn(turnID, "inProgress", "modelNotFound")
		ops := []map[string]any{opAnswer(map[string]any{"turn": turn})}
		err := requireProtocolTurnFailure(t, ops)
		if !strings.Contains(err.Error(), "did not start exactly one active turn") {
			t.Fatalf("inProgress error rejection = %q", err.Error())
		}
	})
	t.Run("completed terminal error", func(t *testing.T) {
		turnID := "turn-completed-error-inconsistent"
		terminal := fakeTerminalFailureTurn(turnID, "completed", "modelNotFound")
		ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/completed", fakeTurnParams(terminal)))
		err := requireProtocolTurnFailure(t, ops)
		if !strings.Contains(err.Error(), "turn completed notification was malformed") {
			t.Fatalf("completed error rejection = %q", err.Error())
		}
	})
}

func TestCodexTurnObjectErrorInfoIsNotModelFallback(t *testing.T) {
	turnID := "turn-object-error-info"
	terminal := fakeTurnObject(turnID, "failed")
	terminal["error"] = map[string]any{
		"message":        "remote detail " + fakeCodexRemoteData,
		"codexErrorInfo": map[string]any{"type": "httpConnectionFailed", "status": 500},
	}
	ops := append(append([]map[string]any{}, validTurnPrefix(turnID)...), opNotify("turn/completed", fakeTurnParams(terminal)))
	sess, _ := newTurnSession(t, turnScriptScenario(t, fakeCodexTurnOps{Start: ops}), nil)
	_, err := sess.Turn(turnTestContext(t), "request", nil)
	if err == nil {
		t.Fatal("failed terminal succeeded")
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("object codexErrorInfo was typed as model fallback: %v", err)
	}
	var turnErr *TurnError
	if !errors.As(err, &turnErr) || turnErr.Subtype != "failed" || turnErr.Message != "" {
		t.Fatalf("error = %T %+v, want untyped failed TurnError", err, turnErr)
	}
	if sess.Spent() {
		t.Fatal("object error-info terminal without incomplete items spent the session")
	}
	if strings.Contains(err.Error(), fakeCodexRemoteData) {
		t.Fatalf("remote diagnostic leaked: %q", err.Error())
	}
}
