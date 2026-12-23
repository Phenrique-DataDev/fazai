package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

func fixedProbe(rs ...health.Result) health.Probe {
	var checks []health.Check
	for _, r := range rs {
		checks = append(checks, r.Check)
	}
	return health.Probe{Checks: checks, Run: func(context.Context) []health.Result { return rs }}
}

func TestDoctorAllWorkingExitsClean(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Claude, Required: true, Status: health.OK, Summary: "Logged in with a Claude subscription"}),
		fixedProbe(health.Result{Check: health.A11y, Status: health.Skipped, Summary: a11ySkippedText}),
	}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &out, ck); err != nil {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	want := "fazai doctor\n\n" +
		"  ok    Claude Code        Logged in with a Claude subscription\n" +
		a11ySkippedLine +
		"\nEverything fazai needs is working.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestDoctorRequiredFailureIsAnError(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Hex, Required: true, Status: health.Failed, Summary: "Hex isn't running", Fix: "Start Hex, then check again.", Detail: "not found"}),
		fixedProbe(health.Result{Check: health.Claude, Required: true, Status: health.Failed, Summary: "Claude Code isn't logged in", Fix: "Run claude auth login and choose your Claude subscription."}),
		fixedProbe(health.Result{Check: health.A11y, Status: health.Failed, Summary: a11yMissingText, Fix: "Optional."}),
	}}
	var out bytes.Buffer
	err := doctor(context.Background(), &out, ck)
	if err == nil || err.Error() != "2 setup problems to fix" {
		t.Fatalf("err %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"  fail  Claude Code        Claude Code isn't logged in\n",
		"                           Run claude auth login and choose your Claude subscription.\n",
		"  fail  Hex                Hex isn't running\n",
		"                           Start Hex, then check again.\n",
		"                           (not found)\n",
		a11yMissingLine,
		"\n2 problems to fix.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "Claude Code ") > strings.Index(got, "  fail  Hex") {
		t.Errorf("checks are not in the canonical order:\n%s", got)
	}
	if strings.Contains(got, "!") {
		t.Errorf("no exclamation marks:\n%s", got)
	}
}

func TestDoctorOptionalFailureAloneIsNotAnError(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.A11y, Status: health.Failed, Summary: a11yMissingText}),
	}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &out, ck); err != nil {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(out.String(), "Everything fazai needs is working.") {
		t.Fatalf("%s", out.String())
	}
}

func TestDoctorSingularProblem(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Capture, Required: true, Status: health.Failed, Summary: "no screencopy"}),
	}}
	var out bytes.Buffer
	err := doctor(context.Background(), &out, ck)
	if err == nil || err.Error() != "1 setup problem to fix" || !strings.Contains(out.String(), "\n1 problem to fix.\n") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
}

func TestDoctorInterruptedReportsNoVerdict(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ck := &health.Checker{Probes: []health.Probe{{Checks: []health.Check{health.Hex}, Run: func(ctx context.Context) []health.Result {
		cancel()
		<-ctx.Done()
		return []health.Result{{Check: health.Hex, Required: true, Status: health.Failed, Summary: "stopped"}}
	}}}}
	var out bytes.Buffer
	err := doctor(ctx, &out, ck)
	if err == nil || !strings.Contains(err.Error(), "canceled") || out.Len() != 0 {
		t.Fatalf("err %v out %q", err, out.String())
	}
}

func TestDoctorRejectsArguments(t *testing.T) {
	if err := runDoctor([]string{"extra"}); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("err %v", err)
	}
	if err := runDoctor([]string{"--nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

type failingWatcher struct{}

func (failingWatcher) Run(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
	report(takeover.Health{Fault: "takeover: no readable keyboard and pointing device"})
	return takeover.ErrNoDevices
}

// With takeover switched off in Settings a watcher failure warns; by default it fails the run.
func TestDoctorTakeoverRequirementFollowsSettings(t *testing.T) {
	only := func(s core.Settings) *health.Checker {
		ck := doctorChecker(s, failingWatcher{})
		var probes []health.Probe
		for _, p := range ck.Probes {
			if len(p.Checks) == 1 && p.Checks[0] == health.Takeover {
				probes = append(probes, p)
			}
		}
		return &health.Checker{Probes: probes}
	}
	required := core.DefaultSettings()
	optional := core.DefaultSettings()
	optional.NeedTakeover = false

	var out bytes.Buffer
	if err := doctor(context.Background(), &out, only(required)); err == nil || !strings.Contains(out.String(), "  fail  Takeover detection") {
		t.Fatalf("required: err %v\n%s", err, out.String())
	}
	out.Reset()
	if err := doctor(context.Background(), &out, only(optional)); err != nil || !strings.Contains(out.String(), "  warn  Takeover detection") {
		t.Fatalf("opt-out: err %v\n%s", err, out.String())
	}
}

func TestDoctorMalformedSettingsIsAContextualError(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	// The store resolves both roles up front; without this, Windows tests (whose profile folders
	// sandbox_windows_test.go neutralizes) would stop at the state folder before reading settings.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// A private fixture, so the store reaches the JSON parse instead of refusing the folder.
	writeSettingsFixture(t, cfg, []byte("{not json"))
	err := runDoctor(nil)
	if err == nil || !strings.Contains(err.Error(), "doctor: settings:") || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("err %v", err)
	}
	// The store got as far as the JSON: a refused folder or file would not be a syntax error.
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) || !strings.Contains(err.Error(), "cannot parse settings") {
		t.Fatalf("err %v, want the settings parse error", err)
	}
}

func TestDoctorShowsSelectedAgentLabel(t *testing.T) {
	cases := []struct{ label, summary string }{
		{"Codex CLI", "Logged in using ChatGPT (codex 0.177.4)"},
		{"OpenCode", "Logged in to OpenCode (2.5.0)"},
	}
	for _, c := range cases {
		ck := &health.Checker{Probes: []health.Probe{
			fixedProbe(health.Result{Check: health.Claude, Label: c.label, Required: true, Status: health.OK, Summary: c.summary}),
		}}
		var out bytes.Buffer
		if err := doctor(context.Background(), &out, ck); err != nil {
			t.Fatalf("%s: err %v\n%s", c.label, err, out.String())
		}
		got := out.String()
		if !strings.Contains(got, "  ok    "+c.label) || !strings.Contains(got, c.summary) {
			t.Fatalf("%s: output lacks selected-agent label/summary:\n%s", c.label, got)
		}
		if strings.Contains(got, "Claude Code") {
			t.Fatalf("%s: output still says Claude Code:\n%s", c.label, got)
		}
	}
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Claude, Label: "Codex CLI", Required: true, Status: health.Failed,
			Summary: "Codex CLI isn't installed", Fix: "Install Codex CLI, then log in with codex login.", Detail: "not found"}),
	}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &out, ck); err == nil {
		t.Fatal("failed selected agent must fail doctor")
	}
	got := out.String()
	for _, want := range []string{"  fail  Codex CLI", "Codex CLI isn't installed", "Install Codex CLI", "(not found)"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestDoctorCheckerUsesSelectedAgentProbe(t *testing.T) {
	cases := []struct {
		name   string
		agent  core.AgentKind
		script string
		label  string
		want   string
	}{
		{
			name: "codex", agent: core.AgentCodex, label: "Codex CLI",
			script: "if [ \"$1\" = \"--version\" ]; then echo \"codex-cli 0.177.4\"; else echo \"Logged in using ChatGPT\" >&2; fi",
			want:   "Logged in using ChatGPT (codex 0.177.4)",
		},
		{
			name: "opencode", agent: core.AgentOpenCode, label: "OpenCode",
			script: "if [ \"$1\" = \"--version\" ]; then echo \"2.5.0\"; else printf '%s\\n' '[{\"id\":\"openai\",\"name\":\"OpenAI\",\"connections\":[{\"type\":\"credential\",\"id\":\"x\",\"label\":\"y\",\"method\":\"key\"}]}]'; fi",
			want:   "Logged in to OpenCode (2.5.0)",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			posixOnly(t) // the fake CLIs are shell scripts
			if err := agent.OpenCodeUnsupported(); err != nil && c.agent == core.AgentOpenCode {
				t.Skip(err)
			}
			bin := t.TempDir()
			p := filepath.Join(bin, string(c.agent))
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			home := t.TempDir()
			t.Setenv("HOME", home)
			codexHome := filepath.Join(home, ".codex")
			dataHome := filepath.Join(home, ".local", "share")
			openCodeDB := filepath.Join(dataHome, "opencode", "opencode.db")
			t.Setenv("CODEX_HOME", codexHome)
			t.Setenv("XDG_DATA_HOME", dataHome)
			t.Setenv("OPENCODE_DB", openCodeDB)
			// The probes fail closed unless the user's file login/database is present; give the
			// fake CLIs real placeholder state in the pinned fixture paths.
			if c.agent == core.AgentCodex {
				if err := os.MkdirAll(codexHome, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.agent == core.AgentOpenCode {
				if err := os.MkdirAll(filepath.Dir(openCodeDB), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(openCodeDB, []byte("placeholder"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := core.DefaultSettings()
			s.Agent = c.agent
			ck := doctorChecker(s, failingWatcher{})
			var probes []health.Probe
			for _, p := range ck.Probes {
				if len(p.Checks) == 1 && p.Checks[0] == health.Claude {
					probes = append(probes, p)
				}
			}
			if len(probes) != 1 {
				t.Fatalf("expected one selected-agent probe, got %d", len(probes))
			}
			var out bytes.Buffer
			if err := doctor(context.Background(), &out, &health.Checker{Probes: probes}); err != nil {
				t.Fatalf("err %v\n%s", err, out.String())
			}
			got := out.String()
			if !strings.Contains(got, "  ok    "+c.label) || !strings.Contains(got, c.want) {
				t.Fatalf("output lacks selected agent %s: %s", c.label, got)
			}
			if strings.Contains(got, "Claude Code") {
				t.Fatalf("output says Claude Code for %s:\n%s", c.agent, got)
			}
		})
	}
}

func TestDoctorProductionProbesCoverEveryCheck(t *testing.T) {
	covered := map[health.Check]bool{}
	for _, p := range doctorChecker(core.DefaultSettings(), failingWatcher{}).Probes {
		for _, c := range p.Checks {
			covered[c] = true
		}
	}
	for _, c := range []health.Check{health.Claude, health.Hex, health.Takeover, health.Input, health.Capture, health.A11y, health.Browser} {
		if !covered[c] {
			t.Errorf("doctor doesn't run the %s check", c)
		}
	}
}

func fakeBrowserStatusIPC(t *testing.T, handler ipc.Handler) string {
	t.Helper()
	sock := testSocket(t)
	srv := &ipc.Server{}
	srv.Handle("browser.status", handler)
	if err := srv.Listen(sock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(waitFor):
			t.Errorf("fake browser status IPC server did not stop")
		}
	})
	return sock
}

func staticBrowserStatus(status string) ipc.Handler {
	return func(context.Context, json.RawMessage) (any, error) {
		return browser.StatusResult{Status: status}, nil
	}
}

func doctorOnlyBrowser(ctx context.Context, socket string) (string, error) {
	var out bytes.Buffer
	ck := &health.Checker{Probes: []health.Probe{browserStatusProbe(socket)}}
	err := doctor(ctx, &out, ck)
	return out.String(), err
}

func TestDoctorBrowserStatusThroughIPCIsOptional(t *testing.T) {
	t.Run("connected", func(t *testing.T) {
		sock := fakeBrowserStatusIPC(t, staticBrowserStatus(""))
		got, err := doctorOnlyBrowser(context.Background(), sock)
		if err != nil {
			t.Fatalf("connected browser made doctor fail: %v\n%s", err, got)
		}
		if !strings.Contains(got, "  ok    Browser extension") || !strings.Contains(got, "Browser extension connected") {
			t.Fatalf("connected output:\n%s", got)
		}
	})

	t.Run("disconnected", func(t *testing.T) {
		sock := fakeBrowserStatusIPC(t, staticBrowserStatus("Browser extension is not connected"))
		got, err := doctorOnlyBrowser(context.Background(), sock)
		if err != nil {
			t.Fatalf("disconnected browser made doctor fail: %v\n%s", err, got)
		}
		for _, want := range []string{"  warn  Browser extension", "Browser extension is not connected", "Everything fazai needs is working."} {
			if !strings.Contains(got, want) {
				t.Errorf("disconnected output lacks %q:\n%s", want, got)
			}
		}
	})

	t.Run("daemon offline", func(t *testing.T) {
		// Nothing listens and the run directory was never made: no daemon on either platform.
		got, err := doctorOnlyBrowser(context.Background(), testSocket(t))
		if err != nil {
			t.Fatalf("offline daemon made doctor fail: %v\n%s", err, got)
		}
		if !strings.Contains(got, "  warn  Browser extension") || !strings.Contains(got, "status is unknown") {
			t.Fatalf("offline output:\n%s", got)
		}
		if strings.Contains(got, "Browser extension is not connected") {
			t.Fatalf("offline daemon was reported as a disconnected extension:\n%s", got)
		}
	})

	t.Run("daemon error", func(t *testing.T) {
		sock := fakeBrowserStatusIPC(t, func(context.Context, json.RawMessage) (any, error) {
			return nil, errors.New("daemon exploded")
		})
		got, err := doctorOnlyBrowser(context.Background(), sock)
		if err != nil {
			t.Fatalf("browser IPC error made doctor fail: %v\n%s", err, got)
		}
		if !strings.Contains(got, "  warn  Browser extension") || !strings.Contains(got, "Couldn't ask fazai") {
			t.Fatalf("daemon error output:\n%s", got)
		}
	})
}

func TestDoctorBrowserStatusMalformedResultIsOptionalWarning(t *testing.T) {
	cases := []struct {
		name   string
		result any
	}{
		{"missing result", nil},
		{"missing status field", map[string]any{}},
		{"null result", json.RawMessage("null")},
		{"null status", map[string]any{"status": nil}},
		{"non-string status", map[string]any{"status": 7}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sock := fakeBrowserStatusIPC(t, func(context.Context, json.RawMessage) (any, error) {
				return c.result, nil
			})
			got, err := doctorOnlyBrowser(context.Background(), sock)
			if err != nil {
				t.Fatalf("malformed browser status made doctor fail: %v\n%s", err, got)
			}
			for _, want := range []string{"  warn  Browser extension", "malformed browser extension status", "Everything fazai needs is working."} {
				if !strings.Contains(got, want) {
					t.Errorf("malformed output lacks %q:\n%s", want, got)
				}
			}
			if strings.Contains(got, "Browser extension connected") {
				t.Fatalf("malformed browser status became a false healthy result:\n%s", got)
			}
		})
	}
}

func TestDoctorBrowserStatusQueryIsBounded(t *testing.T) {
	sock := fakeBrowserStatusIPC(t, func(ctx context.Context, _ json.RawMessage) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ck := &health.Checker{Probes: []health.Probe{browserStatusProbe(sock)}, PerProbe: 40 * time.Millisecond, Total: time.Second}
	start := time.Now()
	var out bytes.Buffer
	err := doctor(context.Background(), &out, ck)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("browser status query took %v with a 40 ms probe budget", elapsed)
	}
	if err != nil {
		t.Fatalf("optional browser timeout made doctor fail: %v\n%s", err, out.String())
	}
	for _, want := range []string{"  warn  Browser extension", "in time", "Everything fazai needs is working."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("timeout output lacks %q:\n%s", want, out.String())
		}
	}
}

// The portable half of TestDoctorCheckerUsesSelectedAgentProbe, run on every platform: doctor
// probes the CLI the settings select, under that CLI's label. PATH holds only an empty folder,
// so no CLI is found and nothing is started on either platform.
func TestDoctorCheckerSelectsAgentWithoutRunningIt(t *testing.T) {
	cases := []struct {
		agent core.AgentKind
		label string
	}{
		{core.AgentClaude, "Claude Code"},
		{core.AgentCodex, "Codex CLI"},
		{core.AgentOpenCode, "OpenCode"},
	}
	for _, c := range cases {
		t.Run(string(c.agent), func(t *testing.T) {
			t.Setenv("PATH", t.TempDir())
			t.Setenv("HOME", t.TempDir()) // the per-user install folders must be empty too
			s := core.DefaultSettings()
			s.Agent = c.agent
			var probes []health.Probe
			for _, p := range doctorChecker(s, failingWatcher{}).Probes {
				if len(p.Checks) == 1 && p.Checks[0] == health.Claude {
					probes = append(probes, p)
				}
			}
			if len(probes) != 1 {
				t.Fatalf("expected one selected-agent probe, got %d", len(probes))
			}
			var out bytes.Buffer
			if err := doctor(context.Background(), &out, &health.Checker{Probes: probes}); err == nil {
				t.Fatalf("a missing %s passed doctor:\n%s", c.label, out.String())
			}
			got, want := out.String(), "isn't installed"
			if c.agent == core.AgentOpenCode && agent.OpenCodeUnsupported() != nil {
				want = "isn't supported"
			}
			if !strings.Contains(got, "  fail  "+c.label) || !strings.Contains(got, want) {
				t.Fatalf("output lacks the missing %s:\n%s", c.label, got)
			}
			if c.agent != core.AgentClaude && strings.Contains(got, "  fail  Claude Code") {
				t.Fatalf("output says Claude Code for %s:\n%s", c.agent, got)
			}
		})
	}
}

// Doctor's probes run in a fixed order on every platform: agent, Hex, takeover, the desktop
// probes, then the browser extension.
func TestDoctorProbeOrder(t *testing.T) {
	var got []string
	for _, p := range doctorChecker(core.DefaultSettings(), failingWatcher{}).Probes {
		var cs []string
		for _, c := range p.Checks {
			cs = append(cs, string(c))
		}
		got = append(got, strings.Join(cs, "+"))
	}
	want := []string{
		string(health.Claude), string(health.Hex), string(health.Takeover),
		string(health.Input) + "+" + string(health.Capture), string(health.A11y), string(health.Browser),
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("doctor probes %v, want %v", got, want)
	}
}
