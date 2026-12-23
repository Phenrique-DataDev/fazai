//go:build !windows

// POSIX paths, symlinked logins and XDG homes; the Windows behavior has its own tests.

package health

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

const openCodeStoredJSON = `[
  {
    "id": "openai",
    "name": "OpenAI Account",
    "connections": [
      {"type": "credential", "id": "cred-secret-id", "label": "someone@example.invalid", "method": "key"},
      {"type": "env", "name": "OPENAI_API_KEY"}
    ]
  },
  {"id": "anthropic", "name": "Anthropic", "connections": [{"type": "env", "name": "ANTHROPIC_API_KEY"}]}
]`

const openCodeEnvOnlyJSON = `[
  {"id": "openai", "name": "OpenAI", "connections": [{"type": "env", "name": "OPENAI_API_KEY"}]}
]`

func createOpenCodeSourceDB(t *testing.T, userHome string) string {
	t.Helper()
	p := filepath.Join(userHome, ".local", "share", "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("placeholder, never read by the health check"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func decodePolicyActions(t *testing.T, env []string) map[string]string {
	t.Helper()
	configDir := envValue(env, "OPENCODE_CONFIG_DIR")
	if configDir == "" {
		t.Fatal("OPENCODE_CONFIG_DIR missing")
	}
	data, err := os.ReadFile(filepath.Join(configDir, "opencode.json"))
	if err != nil {
		t.Fatalf("isolated config unreadable: %v", err)
	}
	for _, absent := range []string{"integration.use", "integration.connect"} {
		if strings.Contains(string(data), absent) {
			t.Fatalf("read-only isolated config must not use %s wildcard policy:\n%s", absent, data)
		}
	}
	var cfg struct {
		Policies []struct {
			Action   string `json:"action"`
			Resource string `json:"resource"`
			Effect   string `json:"effect"`
		} `json:"policies"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("isolated config is not JSON: %v", err)
	}
	got := map[string]string{}
	for _, p := range cfg.Policies {
		if p.Effect != "deny" {
			t.Fatalf("isolated config policy effect = %q, want deny: %s", p.Effect, data)
		}
		if _, dup := got[p.Action]; dup {
			t.Fatalf("duplicate policy action %q: %s", p.Action, data)
		}
		got[p.Action] = p.Resource
	}
	for _, want := range []string{"tool.use", "plugin.use", "skill.use", "mcp.use", "websearch.use"} {
		if got[want] != "*" {
			t.Fatalf("policy %s deny wildcard missing: %v", want, got)
		}
	}
	if len(got) != 5 {
		t.Fatalf("isolated config deny actions = %v, want exactly tool/plugin/skill/mcp/websearch", got)
	}
	return got
}

func TestOpenCodeStoredLoginPassesWithIsolatedConfig(t *testing.T) {
	userHome := t.TempDir()
	sourceDB := createOpenCodeSourceDB(t, userHome)
	baseEnv := []string{
		"PATH=/usr/bin:/bin", "HOME=" + userHome,
		"OPENAI_API_KEY=sk-openai-injected", "ANTHROPIC_API_KEY=sk-ant-injected",
		"AWS_SECRET_ACCESS_KEY=aws-secret", "SECRET_TOKEN=secret-token",
		"CLAUDE_CODE_OAUTH_TOKEN=claude-secret-token", "CLAUDE_CONFIG_DIR=/secret/.claude",
	}
	var sawSecretEnv, sawConfig, sawEmptyCwd, sawPrivateHome, sawPrivateXDG bool
	var sourceDBSeen string
	fake := &fakeCapture{fn: func(ctx context.Context, _ string, args, env []string, dir string) ([]byte, []byte, error) {
		for _, bad := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "AWS_SECRET_ACCESS_KEY", "SECRET_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR"} {
			if envContainsKey(env, bad) {
				sawSecretEnv = true
			}
		}
		if !envHas(env, "PATH", "/usr/bin:/bin") {
			t.Errorf("allowed PATH was dropped: %v", env)
		}
		home := envValue(env, "HOME")
		if home != userHome && strings.Contains(home, "fazai-health-") {
			sawPrivateHome = true
		}
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
			v := envValue(env, key)
			if v == "" || !strings.Contains(v, "fazai-health-") {
				t.Errorf("%s not private: %q", key, v)
			}
		}
		if sawPrivateHome {
			sawPrivateXDG = true
		}
		if envValue(env, "OPENCODE_DISABLE_PROJECT_CONFIG") == "1" &&
			envValue(env, "OPENCODE_DISABLE_CLAUDE_CODE") == "1" &&
			envValue(env, "OPENCODE_DISABLE_AUTOUPDATE") == "1" &&
			envValue(env, "OPENCODE_DISABLE_MODELS_FETCH") == "1" {
			sawConfig = true
		}
		actions := decodePolicyActions(t, env)
		if len(actions) != 5 {
			t.Errorf("read-only policy set changed: %v", actions)
		}
		sourceDBSeen = envValue(env, "OPENCODE_DB")
		if ents, err := os.ReadDir(dir); err == nil && len(ents) == 0 {
			sawEmptyCwd = true
		}
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.5.0\n"), nil, nil
		}
		return []byte(openCodeStoredJSON), nil, nil
	}}
	o := OpenCodeOptions{
		LookPath: func(name string) (string, error) {
			if name != "opencode" {
				t.Fatalf("looked up %q", name)
			}
			return "/fake/bin/opencode", nil
		},
		Env:  baseEnv,
		Exec: fake.run,
	}
	r := checkOpenCode(context.Background(), o)
	if r.Status != OK || !r.Required || r.Check != Claude || r.Label != "OpenCode" {
		t.Fatalf("%+v", r)
	}
	if r.Summary != "Logged in to OpenCode (2.5.0)" {
		t.Fatalf("summary %q", r.Summary)
	}
	noLeakAny(t, r, []string{"someone@example.invalid", "cred-secret-id", "OpenAI Account", "ANTHROPIC_API_KEY", "OPENAI_API_KEY", "sk-openai-injected", "sk-ant-injected"})
	if sawSecretEnv {
		t.Fatal("API key env reached OpenCode")
	}
	if !sawPrivateHome || !sawPrivateXDG || !sawEmptyCwd || !sawConfig {
		t.Fatalf("isolation missing: home=%v xdg=%v cwd=%v flags=%v", sawPrivateHome, sawPrivateXDG, sawEmptyCwd, sawConfig)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("calls %+v", fake.calls)
	}
	if !slices.Equal(fake.calls[0].args, []string{"--version"}) {
		t.Fatalf("version args %v", fake.calls[0].args)
	}
	if !slices.Equal(fake.calls[1].args, []string{"auth", "list", "--format", "json", "--standalone", "--log-level", "none"}) {
		t.Fatalf("auth args %v", fake.calls[1].args)
	}
	if sourceDBSeen != sourceDB {
		t.Fatalf("OPENCODE_DB = %q, want source %q", sourceDBSeen, sourceDB)
	}
	root := filepath.Dir(envValue(fake.calls[0].env, "OPENCODE_CONFIG_DIR"))
	if _, err := os.Stat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("private root %s was not removed: %v", root, err)
	}
}

func TestOpenCodeEnvironmentOnlyFails(t *testing.T) {
	userHome := t.TempDir()
	// Give the fixture a real placeholder source DB so this test fails on the environment-only
	// classification itself, not merely on the missing-source guard.
	sourceDB := createOpenCodeSourceDB(t, userHome)
	var sawAuthCall, sawConfig bool
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, env []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.5.0\n"), nil, nil
		}
		if got := envValue(env, "OPENCODE_DB"); got != sourceDB {
			t.Errorf("OPENCODE_DB = %q, want source placeholder %q", got, sourceDB)
		}
		actions := decodePolicyActions(t, env)
		if len(actions) != 5 {
			t.Errorf("read-only policy set changed: %v", actions)
		}
		sawConfig = true
		sawAuthCall = true
		return []byte(openCodeEnvOnlyJSON), nil, nil
	}}
	o := OpenCodeOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + userHome, "OPENAI_API_KEY=sk-injected-secret"},
		Exec:     fake.run,
	}
	r := checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "environment") || strings.Contains(r.Summary, "Logged in") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Fix, "opencode auth login") || r.Detail != "" {
		t.Fatalf("fix %q detail %q", r.Fix, r.Detail)
	}
	if !sawAuthCall || !sawConfig {
		t.Fatalf("auth list isolation not exercised: auth=%v config=%v", sawAuthCall, sawConfig)
	}
	noLeakAny(t, r, []string{"OPENAI_API_KEY", "sk-injected-secret", "OpenAI"})
}

func TestOpenCodeCredentialMethods(t *testing.T) {
	for _, tc := range []struct {
		method string
		ok     bool
	}{
		{method: "key", ok: true},
		{method: "oauth", ok: true},
		{method: "external", ok: false},
	} {
		t.Run(tc.method, func(t *testing.T) {
			userHome := t.TempDir()
			sourceDB := createOpenCodeSourceDB(t, userHome)
			answer := `[{"id":"provider","name":"Provider","connections":[{"type":"credential","id":"cred-id-secret","label":"secret-label","method":"` + tc.method + `"}]}]`
			fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, env []string, _ string) ([]byte, []byte, error) {
				if slices.Equal(args, []string{"--version"}) {
					return []byte("2.5.0\n"), nil, nil
				}
				if got := envValue(env, "OPENCODE_DB"); got != sourceDB {
					t.Errorf("OPENCODE_DB = %q, want %q", got, sourceDB)
				}
				decodePolicyActions(t, env)
				return []byte(answer), nil, nil
			}}
			o := OpenCodeOptions{
				LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
				Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + userHome},
				Exec:     fake.run,
			}
			r := checkOpenCode(context.Background(), o)
			noLeakAny(t, r, []string{"provider", "Provider", "cred-id-secret", "secret-label", tc.method})
			if tc.ok {
				if r.Status != OK || r.Summary != "Logged in to OpenCode (2.5.0)" {
					t.Fatalf("%+v", r)
				}
				return
			}
			if r.Status != Failed || r.Summary == "" || strings.Contains(r.Summary, "Logged in") || strings.Contains(r.Summary, "environment") {
				t.Fatalf("%+v", r)
			}
			if !strings.Contains(r.Fix, "opencode auth login") || !strings.Contains(r.Fix, "API key or OAuth") {
				t.Fatalf("actionable fix %q", r.Fix)
			}
			if strings.TrimSpace(r.Detail) == "" {
				t.Fatalf("nonempty reason missing: %+v", r)
			}
		})
	}
}

func TestOpenCodeVersionGateRunsBeforePolicyDependentCommand(t *testing.T) {
	for _, c := range []struct {
		version string
		want    string
	}{
		{"2.2.5", "too old"},
		{"2.2.7-beta", "isn't supported"},
		{"2.2.6.1", "isn't supported"},
	} {
		fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte(c.version + "\n"), nil, nil
			}
			t.Fatal("auth list must not run when version is older than 2.2.6 or not a stable release")
			return nil, nil, nil
		}}
		o := OpenCodeOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkOpenCode(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, c.want) || !strings.Contains(r.Fix, "2.2.6") {
			t.Errorf("version %q: %+v", c.version, r)
		}
		if len(fake.calls) != 1 {
			t.Errorf("version %q: %d calls, want 1", c.version, len(fake.calls))
		}
	}
}

func TestOpenCodeMinimumVersionPasses(t *testing.T) {
	userHome := t.TempDir()
	createOpenCodeSourceDB(t, userHome)
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.2.6\n"), nil, nil
		}
		return []byte(openCodeStoredJSON), nil, nil
	}}
	o := OpenCodeOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + userHome},
		Exec:     fake.run,
	}
	if r := checkOpenCode(context.Background(), o); r.Status != OK {
		t.Fatalf("%+v", r)
	}
}

func TestOpenCodeStoredWithoutSourceDBFailsClosed(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.5.0\n"), nil, nil
		}
		return []byte(openCodeStoredJSON), nil, nil
	}}
	o := OpenCodeOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "login list didn't match the source account database" {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.Summary, "Logged in to") {
		t.Fatalf("stored list without source DB must not pass: %+v", r)
	}
}

func TestOpenCodeSourceDBErrorsAndRelativePath(t *testing.T) {
	t.Run("special file", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".local", "share", "opencode", "opencode.db"), 0o700); err != nil {
			t.Fatal(err)
		}
		fake := &fakeCapture{}
		o := OpenCodeOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkOpenCode(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "isn't a regular file") {
			t.Fatalf("%+v", r)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("must fail before running opencode: %+v", fake.calls)
		}
	})
	t.Run("permission", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permission checks don't fail as root")
		}
		home := t.TempDir()
		dbDir := filepath.Join(home, ".local", "share", "opencode")
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dbDir, "opencode.db"), []byte("placeholder"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dbDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dbDir, 0o700) })
		fake := &fakeCapture{}
		o := OpenCodeOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkOpenCode(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't read OpenCode login state") {
			t.Fatalf("%+v", r)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("permission error must not fall through to logged out: %+v", fake.calls)
		}
	})
	t.Run("relative paths absolute", func(t *testing.T) {
		dir := t.TempDir()
		t.Chdir(dir)
		relDB := filepath.Join("reldata", "opencode", "opencode.db")
		if err := os.MkdirAll(filepath.Dir(relDB), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(relDB, []byte("placeholder"), 0o600); err != nil {
			t.Fatal(err)
		}
		var gotExe, gotDB string
		fake := &fakeCapture{fn: func(_ context.Context, exe string, args []string, env []string, _ string) ([]byte, []byte, error) {
			gotExe = exe
			gotDB = envValue(env, "OPENCODE_DB")
			if slices.Equal(args, []string{"--version"}) {
				return []byte("2.5.0\n"), nil, nil
			}
			return []byte(openCodeStoredJSON), nil, nil
		}}
		o := OpenCodeOptions{
			LookPath: func(string) (string, error) { return filepath.Join("relbin", "opencode"), nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "XDG_DATA_HOME=reldata"},
			Exec:     fake.run,
		}
		r := checkOpenCode(context.Background(), o)
		if r.Status != OK {
			t.Fatalf("%+v", r)
		}
		wantExe, _ := filepath.Abs(filepath.Join("relbin", "opencode"))
		if !filepath.IsAbs(gotExe) || gotExe != wantExe {
			t.Fatalf("exe = %q, want absolute %q", gotExe, wantExe)
		}
		wantDB, _ := filepath.Abs(relDB)
		if !filepath.IsAbs(gotDB) || gotDB != wantDB {
			t.Fatalf("OPENCODE_DB = %q, want absolute %q", gotDB, wantDB)
		}
	})
}

func TestOpenCodeMissingAndNotExecutable(t *testing.T) {
	o := OpenCodeOptions{LookPath: func(string) (string, error) { return "", &exec.Error{Name: "opencode", Err: exec.ErrNotFound} }}
	r := checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't installed") || !strings.Contains(r.Fix, "opencode auth login") {
		t.Fatalf("%+v", r)
	}
	o = OpenCodeOptions{LookPath: func(string) (string, error) {
		return "", &fs.PathError{Op: "stat", Path: "/x/opencode", Err: fs.ErrPermission}
	}}
	r = checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "can't be run") {
		t.Fatalf("%+v", r)
	}
}

func TestOpenCodeNotLoggedInAndMalformedAnswers(t *testing.T) {
	cases := []struct {
		name   string
		stdout string
		err    error
		want   string
	}{
		{"empty list", "[]\n", nil, "isn't logged in"},
		{"null", "null\n", nil, "unexpected answer"},
		{"object", "{}\n", nil, "unexpected answer"},
		{"garbage", "secret someone@example.invalid", nil, "unexpected answer"},
		{"bad connections", `[{"id":"x","name":"X","connections":"oops"}]`, nil, "unexpected answer"},
		{"null integration", `[null]`, nil, "unexpected answer"},
		{"missing integration id", `[{"name":"X","connections":[]}]`, nil, "unexpected answer"},
		{"missing integration name", `[{"id":"x","connections":[]}]`, nil, "unexpected answer"},
		{"missing connections", `[{"id":"x","name":"X"}]`, nil, "unexpected answer"},
		{"null connections", `[{"id":"x","name":"X","connections":null}]`, nil, "unexpected answer"},
		{"null connection", `[{"id":"x","name":"X","connections":[null]}]`, nil, "unexpected answer"},
		{"unknown connection type", `[{"id":"x","name":"X","connections":[{"type":"mystery"}]}]`, nil, "unexpected answer"},
		{"legacy environment connection type", `[{"id":"x","name":"X","connections":[{"type":"environment","name":"OPENAI_API_KEY"}]}]`, nil, "unexpected answer"},
		{"unknown connection alongside stored", `[{"id":"x","name":"X","connections":[{"type":"credential","id":"c","label":"L","method":"key"},{"type":"mystery"}]}]`, nil, "unexpected answer"},
		{"credential missing id", `[{"id":"x","name":"X","connections":[{"type":"credential","label":"L","method":"key"}]}]`, nil, "unexpected answer"},
		{"credential missing label", `[{"id":"x","name":"X","connections":[{"type":"credential","id":"c","method":"key"}]}]`, nil, "unexpected answer"},
		{"credential missing method", `[{"id":"x","name":"X","connections":[{"type":"credential","id":"c","label":"L"}]}]`, nil, "unexpected answer"},
		{"credential unknown method", `[{"id":"x","name":"X","connections":[{"type":"credential","id":"c","label":"L","method":"environment"}]}]`, nil, "unexpected answer"},
		{"env missing name", `[{"id":"x","name":"X","connections":[{"type":"env"}]}]`, nil, "unexpected answer"},
		{"env empty name", `[{"id":"x","name":"X","connections":[{"type":"env","name":""}]}]`, nil, "unexpected answer"},
		{"nonzero", openCodeStoredJSON, &ExitStatusError{Code: 2}, "unexpected answer"},
		{"empty output", "", nil, "unexpected answer"},
	}
	for _, c := range cases {
		fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte("2.5.0\n"), nil, nil
			}
			return []byte(c.stdout), []byte("stderr secret"), c.err
		}}
		o := OpenCodeOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkOpenCode(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, c.want) {
			t.Errorf("%s: %+v", c.name, r)
		}
		if strings.Contains(r.Summary, "Logged in") || strings.Contains(r.Summary, "environment") {
			t.Errorf("%s: unexpected pass-like summary: %+v", c.name, r)
		}
		noLeakAny(t, r, []string{"someone@example.invalid", "stderr secret", "oops", "cred-secret-id", "OPENAI_API_KEY", "mystery"})
		if c.err != nil && r.Detail != "exit status 2" {
			t.Errorf("%s: detail %q, want exit status", c.name, r.Detail)
		}
	}
}

func TestOpenCodeVersionFailures(t *testing.T) {
	cases := []struct {
		name string
		out  []byte
		err  error
		want string
	}{
		{"garbage", []byte("not a version"), nil, "unexpected answer to --version"},
		{"nonzero", []byte("2.5.0"), &ExitStatusError{Code: 1}, "unexpected answer to --version"},
		{"incomplete", []byte("2.5.0"), ErrOutputIncomplete, "Can't confirm the OpenCode version"},
	}
	for _, c := range cases {
		fake := &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
			return c.out, nil, c.err
		}}
		o := OpenCodeOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkOpenCode(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, c.want) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestOpenCodeTimeoutIncompleteAndFailedKill(t *testing.T) {
	o := OpenCodeOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
	}
	fake := &fakeCapture{fn: func(ctx context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.5.0\n"), nil, nil
		}
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}}
	o.Exec = fake.run
	// Simulated time: on a slow machine a real deadline can end during the version check.
	var r Result
	synctest.Test(t, func(*testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		r = checkOpenCode(ctx, o)
	})
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't answer in time") || !strings.Contains(r.Fix, "opencode auth list") {
		t.Fatalf("timeout: %+v", r)
	}

	fake = &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.5.0\n"), nil, nil
		}
		return []byte(openCodeStoredJSON), nil, ErrOutputIncomplete
	}}
	o.Exec = fake.run
	r = checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "its answer was incomplete" {
		t.Fatalf("incomplete: %+v", r)
	}
	noLeakAny(t, r, []string{"someone@example.invalid", "cred-secret-id"})

	killErr := errors.Join(context.DeadlineExceeded, &tools.GroupKillError{Err: errors.New("operation not permitted")})
	fake = &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
		return []byte("2.5.0"), nil, killErr
	}}
	o.Exec = fake.run
	r = checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't stop") {
		t.Fatalf("kill: %+v", r)
	}
}

func TestOpenCodeMissingSourceDBUsesPrivateDataDir(t *testing.T) {
	userHome := t.TempDir()
	var dbPath string
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args, env []string, _ string) ([]byte, []byte, error) {
		dbPath = envValue(env, "OPENCODE_DB")
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.5.0\n"), nil, nil
		}
		return []byte("[]\n"), nil, nil
	}}
	o := OpenCodeOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/opencode", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + userHome},
		Exec:     fake.run,
	}
	r := checkOpenCode(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't logged in") {
		t.Fatalf("%+v", r)
	}
	if strings.HasPrefix(dbPath, userHome) || !strings.Contains(dbPath, "data-home") {
		t.Fatalf("OPENCODE_DB = %q, want private data dir when source DB is absent", dbPath)
	}
	if _, err := os.Stat(filepath.Join(userHome, ".local", "share", "opencode", "opencode.db")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("health check created a source DB: %v", err)
	}
}

func TestOpenCodeSourceDBResolution(t *testing.T) {
	home := "/home/someone"
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"home", []string{"HOME=" + home}, home + "/.local/share/opencode/opencode.db"},
		{"xdg", []string{"HOME=/x", "XDG_DATA_HOME=/data"}, "/data/opencode/opencode.db"},
		{"absolute db", []string{"HOME=" + home, "OPENCODE_DB=/custom/a.db"}, "/custom/a.db"},
		{"relative db", []string{"HOME=" + home, "OPENCODE_DB=sub/a.db"}, home + "/.local/share/opencode/sub/a.db"},
		{"memory", []string{"HOME=" + home, "OPENCODE_DB=:memory:"}, ":memory:"},
	}
	for _, c := range cases {
		if got := openCodeSourceDB(c.env); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	// Relative XDG_DATA_HOME and OPENCODE_DB resolve against the process cwd.
	relWant1, _ := filepath.Abs("reldata/opencode/opencode.db")
	if got := openCodeSourceDB([]string{"HOME=/x", "XDG_DATA_HOME=reldata"}); got != relWant1 {
		t.Errorf("relative xdg: got %q want %q", got, relWant1)
	}
	relWant2, _ := filepath.Abs("reldata/opencode/rel.db")
	if got := openCodeSourceDB([]string{"HOME=/x", "XDG_DATA_HOME=reldata", "OPENCODE_DB=rel.db"}); got != relWant2 {
		t.Errorf("relative db: got %q want %q", got, relWant2)
	}
}
