//go:build !windows

// POSIX paths, symlinked logins and XDG homes; the Windows behavior has its own tests.

package health

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

func noLeakAny(t *testing.T, r Result, secrets []string) {
	t.Helper()
	all := r.Summary + "|" + r.Fix + "|" + r.Detail
	for _, s := range secrets {
		if s != "" && strings.Contains(all, s) {
			t.Fatalf("result leaks %q: %+v", s, r)
		}
	}
}

func TestCodexLoggedInUsesChatGPTAndIsolatedHome(t *testing.T) {
	userHome := t.TempDir()
	sourceCodex := filepath.Join(userHome, ".codex")
	if err := os.MkdirAll(sourceCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceAuth := filepath.Join(sourceCodex, "auth.json")
	cred := `{"tokens":{"access_token":"secret-token-value"}}`
	if err := os.WriteFile(sourceAuth, []byte(cred), 0o600); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{
		"PATH=/usr/bin:/bin", "HOME=" + userHome, "CODEX_HOME=" + sourceCodex,
		"OPENAI_API_KEY=sk-proj-injected-secret", "CODEX_API_KEY=sk-codex-injected",
		"CODEX_ACCESS_TOKEN=codex-access-injected", "OPENAI_BASE_URL=https://evil.invalid",
		"ANTHROPIC_API_KEY=sk-ant-injected", "AWS_SECRET_ACCESS_KEY=aws-secret",
		"CLAUDE_CODE_OAUTH_TOKEN=claude-secret-token", "CLAUDE_CONFIG_DIR=/secret/.claude",
		"FAZAI_SOCKET=/secret/fazai.sock", "FAZAI_MCP_SESSION=evil-capability",
		"MCP_TOOL_TIMEOUT=1", "DISABLE_AUTOUPDATER=0",
	}
	var sawSymlink, sawPrivateHome, sawPrivateCwd bool
	var sawSecretEnv bool
	var codexHomeSeen string
	fake := &fakeCapture{fn: func(ctx context.Context, exe string, args, env []string, dir string) ([]byte, []byte, error) {
		for _, bad := range []string{
			"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL",
			"ANTHROPIC_API_KEY", "AWS_SECRET_ACCESS_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR",
			"FAZAI_SOCKET", "FAZAI_MCP_SESSION", "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER",
		} {
			if envContainsKey(env, bad) {
				sawSecretEnv = true
			}
		}
		home := envValue(env, "HOME")
		codexHome := envValue(env, "CODEX_HOME")
		if home == "" || home == userHome || filepath.Base(home) != "home" {
			t.Errorf("HOME not isolated in the runtime layout: %q", home)
			return nil, nil, errors.New("bad HOME")
		}
		root := filepath.Dir(home)
		wantDirs := map[string]string{
			"HOME":            "home",
			"XDG_CONFIG_HOME": "config",
			"XDG_DATA_HOME":   "data",
			"XDG_STATE_HOME":  "state",
			"XDG_CACHE_HOME":  "cache",
			"XDG_RUNTIME_DIR": "runtime",
			"TMPDIR":          "tmp",
			"CODEX_HOME":      "codex",
		}
		for key, suffix := range wantDirs {
			if got, want := envValue(env, key), filepath.Join(root, suffix); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		if want := filepath.Join(root, "cwd"); dir != want {
			t.Errorf("cwd = %q, want %q", dir, want)
		}
		if got := envValue(env, "PATH"); got != "/usr/bin:/bin" {
			t.Errorf("PATH = %q, want the base PATH for shim-aware child processes", got)
		}
		if want := agent.CodexIsolatedEnv(baseEnv, root); !slices.Equal(env, want) {
			t.Errorf("env differs from CodexIsolatedEnv(base, root)\ngot  %q\nwant %q", env, want)
		}
		if codexHome != sourceCodex {
			sawPrivateHome = true
			if target, err := os.Readlink(filepath.Join(codexHome, "auth.json")); err == nil && target == sourceAuth {
				sawSymlink = true
			}
		}
		codexHomeSeen = codexHome
		if ents, err := os.ReadDir(dir); err == nil && len(ents) == 0 {
			sawPrivateCwd = true
		}
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(name string) (string, error) {
			if name != "codex" {
				t.Fatalf("looked up %q", name)
			}
			return "/fake/bin/codex", nil
		},
		Env:  baseEnv,
		Exec: fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK || !r.Required || r.Check != Claude || r.Label != "Codex CLI" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Summary, "Logged in using ChatGPT") || !strings.Contains(r.Summary, "0.177.4") {
		t.Fatalf("summary %q", r.Summary)
	}
	noLeakAny(t, r, []string{"secret-token-value", "sk-proj-injected-secret", "evil-capability", "/secret/fazai.sock"})
	if sawSecretEnv {
		t.Fatal("provider/API key env reached Codex")
	}
	if !sawSymlink {
		t.Fatal("private CODEX_HOME/auth.json was not a symlink to the source auth file")
	}
	if !sawPrivateHome || !sawPrivateCwd {
		t.Fatalf("expected private home/cwd: home=%v cwd=%v", sawPrivateHome, sawPrivateCwd)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("calls %+v", fake.calls)
	}
	if !slices.Equal(fake.calls[0].args, []string{"--version"}) {
		t.Fatalf("version args %v", fake.calls[0].args)
	}
	wantStatus := []string{"login", "status", "-c", `cli_auth_credentials_store="file"`}
	if !slices.Equal(fake.calls[1].args, wantStatus) {
		t.Fatalf("status args %v, want %v", fake.calls[1].args, wantStatus)
	}
	if !slices.Equal(fake.calls[0].env, fake.calls[1].env) || fake.calls[0].dir != fake.calls[1].dir {
		t.Fatalf("version and login checks used different isolated state: %+v", fake.calls)
	}
	got, err := os.ReadFile(sourceAuth)
	if err != nil || string(got) != cred {
		t.Fatalf("source auth changed: %q err %v", got, err)
	}
	if _, err := os.Stat(filepath.Dir(codexHomeSeen)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("private home was not removed: %v", err)
	}
}

func TestCodexNotInstalledAndNotExecutable(t *testing.T) {
	o := CodexOptions{LookPath: func(string) (string, error) { return "", &exec.Error{Name: "codex", Err: exec.ErrNotFound} }}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't installed") || !strings.Contains(r.Fix, "codex login") {
		t.Fatalf("%+v", r)
	}
	o = CodexOptions{LookPath: func(string) (string, error) {
		return "", &fs.PathError{Op: "stat", Path: "/x/codex", Err: fs.ErrPermission}
	}}
	r = checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "can't be run") {
		t.Fatalf("%+v", r)
	}
}

func TestCodexLoggedOutIsReported(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Not logged in\n"), &ExitStatusError{Code: 1}
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't logged in") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Fix, "codex login") || !strings.Contains(r.Fix, "Keyring-only") {
		t.Fatalf("fix %q should mention login and unsupported keyring-only login", r.Fix)
	}
}

func TestCodexAPIKeyOnlyFailsAndNeverLeaks(t *testing.T) {
	const masked = "sk-proj-abc***ABCDE"
	const email = "someone@example.invalid"
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("API key configured - " + masked + " for " + email + "\nAuthentication is checked when you send a request.\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "OPENAI_API_KEY=sk-proj-injected-secret"},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "API key") || strings.Contains(r.Summary, "Logged in using") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Fix, "codex login") {
		t.Fatalf("fix %q", r.Fix)
	}
	noLeakAny(t, r, []string{masked, "sk-proj", email, "ABCDE", "Authentication is checked"})
}

func TestCodexOtherLoginMethodsDoNotPass(t *testing.T) {
	for _, line := range []string{
		"Logged in using access token",
		"Logged in using personal access token",
		"Logged in using Amazon Bedrock API key",
		"Logged in using Amazon Bedrock AWS access keys",
		"Logged in using workload identity\nAccount email: someone@example.invalid",
	} {
		fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte("codex-cli 0.177.4\n"), nil, nil
			}
			return nil, []byte(line + "\n"), nil
		}}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") {
			t.Errorf("%q: %+v", line, r)
		}
		noLeakAny(t, r, []string{"someone@example.invalid"})
	}
}

func TestCodexUnexpectedAnswerNeverQuotesOutput(t *testing.T) {
	const secret = "sk-ant-abcdef123456"
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return []byte("email someone@example.invalid"), []byte("Error for someone@example.invalid " + secret + "\n"), &ExitStatusError{Code: 2}
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "unexpected answer") || r.Detail != "exit status 2" {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{secret, "someone@example.invalid"})
}

func TestCodexVersionFailures(t *testing.T) {
	cases := []struct {
		name string
		out  []byte
		err  error
		want string
	}{
		{"garbage", []byte("not a version"), nil, "unexpected answer to --version"},
		{"nonzero", []byte("codex-cli 0.177.4"), &ExitStatusError{Code: 1}, "unexpected answer to --version"},
		{"incomplete", []byte("codex-cli 0.177.4"), ErrOutputIncomplete, "Can't confirm the Codex CLI version"},
	}
	for _, c := range cases {
		fake := &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
			return c.out, nil, c.err
		}}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, c.want) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestCodexTimeoutIsReported(t *testing.T) {
	fake := &fakeCapture{fn: func(ctx context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	// Simulated time: on a slow machine a real deadline can end during the version check.
	var r Result
	synctest.Test(t, func(*testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		r = checkCodex(ctx, o)
	})
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't answer in time") || !strings.Contains(r.Fix, "codex login status") {
		t.Fatalf("%+v", r)
	}
}

func TestCodexStatusWithoutFileAuthFailsClosed(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "login status didn't match the linked auth file" {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.Summary, "Logged in using ChatGPT") {
		t.Fatalf("unlinked ChatGPT status must not pass: %+v", r)
	}
}

func TestCodexWarningBeforeChatGPTStatus(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const secret = "sk-ant-warning-secret"
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Warning: profile alias ignored for someone@example.invalid " + secret + "\nLogged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK || !strings.Contains(r.Summary, "Logged in using ChatGPT") {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{secret, "someone@example.invalid", "Warning"})
}

func TestCodexConflictingStatusesFailClosed(t *testing.T) {
	for _, c := range []struct {
		name           string
		stdout, stderr string
	}{
		{"stderr chatgpt and api key", "", "Logged in using ChatGPT\nAPI key configured - sk-proj-abc***ABCDE\n"},
		{"stdout chatgpt and stderr not logged in", "Logged in using ChatGPT\n", "Not logged in\n"},
		{"stderr error and chatgpt", "", "Error checking login status: Permission denied\nLogged in using ChatGPT\n"},
	} {
		home := t.TempDir()
		dir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte("codex-cli 0.177.4\n"), nil, nil
			}
			return []byte(c.stdout), []byte(c.stderr), nil
		}}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "conflicting login statuses" {
			t.Errorf("%s: %+v", c.name, r)
		}
		noLeakAny(t, r, []string{"sk-proj-abc", "ABCDE", "Permission denied"})
	}
}

func TestCodexVersionContractExactFloor(t *testing.T) {
	for _, c := range []struct {
		name    string
		version string
		ok      bool
		want    string
		wantFix string
		calls   int
	}{
		{"exact strict floor", "0.177.4", true, "Logged in using ChatGPT", "", 2},
		{"stable one patch newer", "0.177.5", true, "Logged in using ChatGPT", "", 2},
		{"stable next minor", "0.178.0", true, "Logged in using ChatGPT", "", 2},
		{"old config floor", "0.167.1", false, "too old", "", 1},
		{"one patch below strict floor", "0.177.3", false, "too old", "", 1},
		{"older minor", "0.176.99", false, "too old", "", 1},
		{"floor prerelease", "0.177.4-rc.1", false, "isn't supported", "", 1},
		{"floor build metadata", "0.177.4+build.1", false, "isn't supported", "", 1},
		{"missing patch", "0.177", false, "unexpected answer to --version", "codex --version", 1},
		{"newer prerelease", "0.178.0-rc.1", false, "isn't supported", "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".codex")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
				if slices.Equal(args, []string{"--version"}) {
					return []byte("codex-cli " + c.version + "\n"), nil, nil
				}
				return nil, []byte("Logged in using ChatGPT\n"), nil
			}}
			o := CodexOptions{
				LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
				Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
				Exec:     fake.run,
			}
			r := checkCodex(context.Background(), o)
			if c.ok {
				if r.Status != OK || !strings.Contains(r.Summary, c.want) || !strings.Contains(r.Summary, c.version) {
					t.Fatalf("version %q: got %+v, want an OK summary containing %q and the version", c.version, r, c.want)
				}
			} else {
				if r.Status != Failed || !strings.Contains(r.Summary, c.want) {
					t.Fatalf("version %q: got %+v, want a failed summary containing %q", c.version, r, c.want)
				}
				wantFix := c.wantFix
				if wantFix == "" {
					wantFix = "0.177.4 or newer"
				}
				if !strings.Contains(r.Fix, wantFix) {
					t.Fatalf("version %q: fix %q does not contain %q", c.version, r.Fix, wantFix)
				}
			}
			if len(fake.calls) != c.calls {
				t.Fatalf("version %q: %d calls, want %d", c.version, len(fake.calls), c.calls)
			}
		})
	}
}

func TestCodexBrandedVersionLineRequired(t *testing.T) {
	for _, c := range []struct {
		name           string
		stdout, stderr string
		ok             bool
		calls          int
	}{
		{
			name:   "shim warning ignored",
			stdout: "codex-cli 0.177.4\n",
			stderr: "mise shim warning: version 99.88.77 selected\n",
			ok:     true,
			calls:  2,
		},
		{
			name:   "unbranded version only rejected",
			stdout: "version 0.177.4\n",
			ok:     false,
			calls:  1,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".codex")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
				if slices.Equal(args, []string{"--version"}) {
					return []byte(c.stdout), []byte(c.stderr), nil
				}
				return nil, []byte("Logged in using ChatGPT\n"), nil
			}}
			o := CodexOptions{
				LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
				Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
				Exec:     fake.run,
			}
			r := checkCodex(context.Background(), o)
			if c.ok {
				if r.Status != OK || !strings.Contains(r.Summary, "codex 0.177.4") {
					t.Fatalf("%+v", r)
				}
			} else if r.Status != Failed || !strings.Contains(r.Summary, "unexpected answer to --version") {
				t.Fatalf("%+v", r)
			}
			if len(fake.calls) != c.calls {
				t.Fatalf("%d calls, want %d: %+v", len(fake.calls), c.calls, fake.calls)
			}
		})
	}
}

func TestCodexAmbiguousVersionTokensFailClosed(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), []byte("codex-cli 0.178.0\n"), nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "unexpected answer to --version") {
		t.Fatalf("%+v", r)
	}
	if len(fake.calls) != 1 {
		t.Fatalf("ambiguous version must stop before login status: %+v", fake.calls)
	}
}

func TestCodexProductionResolverUsesPATHBeforePrivateCwd(t *testing.T) {
	bin := t.TempDir()
	exe := filepath.Join(bin, "codex")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	home := t.TempDir()
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotExe, gotDir, gotHome string
	fake := &fakeCapture{fn: func(_ context.Context, exe string, args []string, env []string, dir string) ([]byte, []byte, error) {
		gotExe = exe
		gotDir = dir
		gotHome = envValue(env, "HOME")
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		Env:  []string{"PATH=" + bin, "HOME=" + home},
		Exec: fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK {
		t.Fatalf("%+v", r)
	}
	if gotExe != exe {
		t.Fatalf("exe = %q, want PATH resolution %q", gotExe, exe)
	}
	if want := filepath.Join(filepath.Dir(gotHome), "cwd"); gotDir != want {
		t.Fatalf("cwd = %q, want private runtime cwd %q", gotDir, want)
	}
}

func TestCodexResolvesExecutableAndAuthPathsAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	relHome := "relhome"
	if err := os.MkdirAll(relHome, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceAuth := filepath.Join(relHome, "auth.json")
	if err := os.WriteFile(sourceAuth, []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotExe, gotAuthTarget string
	fake := &fakeCapture{fn: func(_ context.Context, exe string, args []string, env []string, _ string) ([]byte, []byte, error) {
		gotExe = exe
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		gotAuthTarget, _ = os.Readlink(filepath.Join(envValue(env, "CODEX_HOME"), "auth.json"))
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return filepath.Join("relbin", "codex"), nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "CODEX_HOME=relhome"},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK {
		t.Fatalf("%+v", r)
	}
	wantExe, _ := filepath.Abs(filepath.Join("relbin", "codex"))
	if !filepath.IsAbs(gotExe) || gotExe != wantExe {
		t.Fatalf("exe = %q, want absolute %q", gotExe, wantExe)
	}
	wantAuth, _ := filepath.Abs(sourceAuth)
	if !filepath.IsAbs(gotAuthTarget) || gotAuthTarget != wantAuth {
		t.Fatalf("auth symlink = %q, want absolute %q", gotAuthTarget, wantAuth)
	}
}

func TestCodexSourceAuthSpecialAndPermissionErrors(t *testing.T) {
	t.Run("special file", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".codex", "auth.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		fake := &fakeCapture{}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "isn't a regular file") {
			t.Fatalf("%+v", r)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("must fail before running codex: %+v", fake.calls)
		}
	})
	t.Run("permission", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permission checks don't fail as root")
		}
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(codexDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(codexDir, 0o700) })
		fake := &fakeCapture{}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't read Codex login state") {
			t.Fatalf("%+v", r)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("permission error must not fall through to logged out: %+v", fake.calls)
		}
	})
}

func TestCodexAuthLinkFailureIsReported(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	sourceAuth := filepath.Join(home, ".codex", "auth.json")
	if err := os.WriteFile(sourceAuth, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "codex", "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	fake := &fakeCapture{}
	o := CodexOptions{
		LookPath:  func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:       []string{"PATH=/usr/bin:/bin", "HOME=" + home},
		Exec:      fake.run,
		MkdirTemp: func(string, string) (string, error) { return root, nil },
	}
	// The link itself fails when its target is taken: no login, nothing to hand back, and the
	// symlink error as the detail.
	hasAuth, finish, failed := linkCodexAuth(o.Env, filepath.Join(root, "codex"))
	if hasAuth || finish != nil || failed == nil || failed.Status != Failed ||
		!strings.Contains(failed.Summary, "Couldn't prepare a folder") || !strings.Contains(failed.Detail, "symlink") {
		t.Fatalf("link: auth=%v finish nil=%v result %+v", hasAuth, finish == nil, failed)
	}
	if st, err := os.Lstat(filepath.Join(root, "codex", "auth.json")); err != nil || !st.IsDir() {
		t.Fatalf("link target changed: %v %v", st, err)
	}

	// The whole check refuses the pre-filled injected root before linking or running anything.
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't prepare a folder") || r.Detail != errInjectedNotEmpty.Error() {
		t.Fatalf("%+v", r)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("a refused root must stop before running codex: %+v", fake.calls)
	}
	if got, err := os.ReadFile(sourceAuth); err != nil || string(got) != "unchanged" {
		t.Fatalf("source auth changed: %q err %v", got, err)
	}
}

func TestCodexStatusPermissionErrorIsReported(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Error checking login status: Permission denied for secret\n"), &ExitStatusError{Code: 1}
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't read Codex login state") {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{"secret", "Permission denied"})
}

func TestCodexIncompleteStatusAndFailedKill(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), ErrOutputIncomplete
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "its answer was incomplete" {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{"Logged in using ChatGPT"})

	killErr := errors.Join(context.DeadlineExceeded, &tools.GroupKillError{Err: errors.New("operation not permitted")})
	fake2 := &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
		return []byte("codex-cli 0.177.4"), nil, killErr
	}}
	o.Exec = fake2.run
	r = checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't stop") {
		t.Fatalf("%+v", r)
	}
}

// The private tree is kept, with a fixed warning, only when a command's processes were not seen
// to end; any other outcome still removes it.
func TestCodexKeepsPrivateFilesOnlyWhenNotDrained(t *testing.T) {
	notDrained := &tools.GroupKillError{Err: fmt.Errorf("end the processes: %w", winsys.ErrJobNotDrained)}
	killFailed := &tools.GroupKillError{Err: errors.New("operation not permitted")}
	for _, tc := range []struct {
		name                  string
		versionErr, statusErr error
		calls                 int
		kept                  bool
		status                Status
	}{
		{"version not drained", notDrained, nil, 1, true, Failed},
		{"status not drained", nil, notDrained, 2, true, Failed},
		{"status not drained after a timeout", nil, errors.Join(context.DeadlineExceeded, notDrained), 2, true, Failed},
		{"version kill failure", killFailed, nil, 1, false, Failed},
		{"status kill failure", nil, killFailed, 2, false, Failed},
		{"success", nil, nil, 2, false, OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, ".codex"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"token":"secret-token-value"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			fake := &fakeCapture{fn: func(_ context.Context, _ string, args, _ []string, _ string) ([]byte, []byte, error) {
				if slices.Equal(args, []string{"--version"}) {
					return []byte("codex-cli " + agent.CodexMinimumVersion + "\n"), nil, tc.versionErr
				}
				return nil, []byte("Logged in using ChatGPT\n"), tc.statusErr
			}}
			r := checkCodex(context.Background(), CodexOptions{
				LookPath:  func(string) (string, error) { return "/fake/bin/codex", nil },
				Env:       []string{"PATH=/usr/bin:/bin", "HOME=" + home},
				Exec:      fake.run,
				MkdirTemp: func(string, string) (string, error) { return root, nil },
			})
			if r.Status != tc.status || len(fake.calls) != tc.calls {
				t.Fatalf("%d calls, result %+v", len(fake.calls), r)
			}
			_, err := os.Lstat(filepath.Join(root, "codex", "auth.json"))
			if tc.kept && err != nil {
				t.Errorf("private files were removed: %v", err)
			}
			if _, err := os.Stat(root); !tc.kept && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("private folder left behind: %v", err)
			}
			if got := strings.Contains(r.Detail, "Private files were kept"); got != tc.kept {
				t.Errorf("kept-files warning = %v, want %v: %+v", got, tc.kept, r)
			}
			noLeakAny(t, r, []string{"secret-token-value", root, home})
		})
	}
}
