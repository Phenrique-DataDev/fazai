package agent

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

func TestCodexLaunchBlocksLogs(t *testing.T) {
	f := newCodexTestFixture(t)
	spec, err := prepareCodexLaunch(f.options())
	if err != nil {
		t.Fatal(err)
	}
	defer spec.cleanup()
	codexHome := envValue(spec.env, "CODEX_HOME")
	raw, err := os.ReadFile(filepath.Join(codexHome, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	quoted, err := tomlQuote(spec.logDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := codexTOMLAssignments(t, string(raw), "")["log_dir"]; got != quoted {
		t.Errorf("log_dir = %s, want %s", got, quoted)
	}
	// What Codex does with log_dir: it makes the folder and anything missing above it.
	if err := os.MkdirAll(spec.logDir, 0o700); err == nil {
		t.Error("a log folder could be made")
	}
}

func TestCheckCodexLogsBlocked(t *testing.T) {
	root := testMemoryRoot(t)
	guard, err := blockCodexLogs(root)
	if err != nil {
		t.Fatal(err)
	}
	// holding starts a process in its own group with name open, as Codex holds its databases.
	holding := func(name string) int {
		cmd := exec.Command("/bin/sh", "-c", `exec 3>"$1"; echo ready; exec sleep 30`, "sh", filepath.Join(root, name))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		return cmd.Process.Pid
	}
	state := holding("state_5.sqlite")
	if err := checkCodexLogsBlocked(t.Context(), state, guard); err != nil {
		t.Errorf("a state database was refused: %v", err)
	}
	if checkCodexLogsBlocked(t.Context(), holding("logs_2.sqlite"), guard) == nil {
		t.Error("an open log database was accepted")
	}
	// A wrapper alone, with the real Codex somewhere else: nothing was checked.
	if checkCodexLogsBlocked(t.Context(), holding("other"), guard) == nil {
		t.Error("a process group without Codex's databases was accepted")
	}
	gone := exec.Command("/usr/bin/true")
	gone.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	if checkCodexLogsBlocked(t.Context(), gone.Process.Pid, guard) == nil {
		t.Error("a process group that can't be looked at was accepted")
	}
	if err := os.Remove(guard); err != nil {
		t.Fatal(err)
	}
	if checkCodexLogsBlocked(t.Context(), state, guard) == nil {
		t.Error("a missing guard file was accepted")
	}
}

func TestListModelsRefusesOpenCodeOnMac(t *testing.T) {
	if _, err := ListModels(t.Context(), core.AgentOpenCode); !errors.Is(err, errOpenCodeUnsupported) {
		t.Errorf("ListModels = %v", err)
	}
	if _, err := prepareOpenCodeLaunch(t.Context(), Options{Kind: core.AgentOpenCode}); !errors.Is(err, errOpenCodeUnsupported) {
		t.Errorf("launch = %v", err)
	}
}

func TestCodexVersionLimitOnMac(t *testing.T) {
	for version, want := range map[string]bool{"0.177.3": false, "0.177.4": true, "0.179.9": true, "0.180.0": false, "1.0.0": false} {
		if got := CodexVersionSupported(version); got != want {
			t.Errorf("%s supported = %v, want %v", version, got, want)
		}
	}
}

func TestNewCodexChecksOpenDatabases(t *testing.T) {
	for scenario, want := range map[string]string{
		"logsopen": "opened a log database",
		"nostate":  "couldn't find the databases",
	} {
		t.Run(scenario, func(t *testing.T) {
			sess, rec, err := newCodexSessionForTest(t, scenario, nil)
			if err == nil || sess != nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("NewCodex = %v, %v; want %q", sess, err, want)
			}
			requireFakeCodexCleanup(t, rec)
		})
	}
}

// Codex sends its warning once its first log write fails, which can be during a turn or after one.
func TestCodexTurnAcceptsLogsBlockedWarning(t *testing.T) {
	warning := opNotify("warning", fakeWarningParams(nil, codexLogsBlockedWarning))
	goPath := filepath.Join(t.TempDir(), "go")
	sentPath := filepath.Join(t.TempDir(), "sent")
	first := append([]map[string]any{warning}, fakeTerminalOnlyTurnOps("turn-logs-1")...)
	first = append(first, opWaitFile(goPath), warning, opWriteFile(sentPath))
	sess, _ := newTurnSession(t, turnScriptScenario(t,
		fakeCodexTurnOps{Start: first},
		fakeCodexTurnOps{Start: fakeTerminalOnlyTurnOps("turn-logs-2")},
	), nil)
	if _, err := sess.Turn(turnTestContext(t), "one", nil); err != nil {
		t.Fatalf("during a turn: %v", err)
	}
	if err := os.WriteFile(goPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	requireFileExists(t, sentPath)
	requireQueuedInbound(t, sess, 1)
	if _, err := sess.Turn(turnTestContext(t), "two", nil); err != nil {
		t.Fatalf("between turns: %v", err)
	}
}
