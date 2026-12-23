//go:build !windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// testMCPExe is an absolute MCP server path that is never started: Claude is a fake.
const testMCPExe = "/opt/fazai/bin/fazai"

// loadFakeSidecar has nothing to load on POSIX: fake agents are shell scripts that put their
// settings in the environment before exec'ing the test binary.
func loadFakeSidecar() {}

// writeFakeAgent writes dir/name, a program that re-executes this test binary with env (KEY=VALUE
// entries) set, whatever environment its parent gave it, and passes its arguments through. The
// agent under test sanitizes the environment, so a fake's scenario cannot travel in it.
func writeFakeAgent(t *testing.T, dir, name string, env []string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			t.Fatalf("fake agent env entry %q is not KEY=VALUE", kv)
		}
		fmt.Fprintf(&b, "%s=%s ", k, shellQuote(v))
	}
	fmt.Fprintf(&b, "exec %s \"$@\"\n", shellQuote(self))
	exe := filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// processGone reports whether pid has exited and been reaped. A zombie still counts as running.
func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// idleChildCommand is a bounded idle process for a fake agent to leave behind.
func idleChildCommand() *exec.Cmd { return exec.Command("sleep", "30") }

// privateRootEnv points the agent's private working directory at root.
func privateRootEnv(root string) []string { return []string{"XDG_RUNTIME_DIR=" + root} }

// checkWorkDir checks Claude's working directory: directly under the runtime root and 0700.
func checkWorkDir(t *testing.T, cwd, root string) {
	t.Helper()
	got, _ := filepath.EvalSymlinks(cwd)
	want, _ := filepath.EvalSymlinks(root)
	if filepath.Dir(got) != want {
		t.Errorf("cwd %q is not under the runtime dir %q", got, want)
	}
	if st, err := os.Stat(cwd); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("cwd stat = %v, %v", st, err)
	}
}

func TestEnvValueUsesLastAssignment(t *testing.T) {
	env := []string{"HOME=/first", "OTHER=x", "HOME=/second", "HOME"}
	if got := envValue(env, "HOME"); got != "/second" {
		t.Fatalf("envValue = %q, want /second", got)
	}
	if got := envValue(env, "MISSING"); got != "" {
		t.Fatalf("envValue missing = %q, want empty", got)
	}
}

// testPrivateRootEnv is the environment entry that makes newPrivateDir use an isolated test
// root: XDG_RUNTIME_DIR on a verified memory filesystem here, LOCALAPPDATA on Windows.
func testPrivateRootEnv(t *testing.T) string {
	t.Helper()
	return "XDG_RUNTIME_DIR=" + testMemoryRoot(t)
}

// testPrivateRoot returns an isolated private-state root and the environment entry that makes
// newPrivateDir use it.
func testPrivateRoot(t *testing.T) (string, string) {
	t.Helper()
	base := testMemoryRoot(t)
	return base, "XDG_RUNTIME_DIR=" + base
}

// mkdirFixturePrivate creates a 0700 fixture folder (a user's Codex home, say).
func mkdirFixturePrivate(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// writeFixtureExe writes a never-started stand-in program that exits 0.
func writeFixtureExe(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// fixturePlatformEnv adds nothing on Linux: HOME already names the fixture home.
func fixturePlatformEnv(home string) []string { return nil }
