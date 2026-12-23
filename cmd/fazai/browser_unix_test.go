//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/browser"
)

// writeTestExecutable creates an executable file standing in for the fazai binary, so install
// tests never resolve or touch a real one.
func writeTestExecutable(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "bin", "fazai")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir executable dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write test executable: %v", err)
	}
	return path
}

// manifestPaths is every manifest "all" writes below configDir, in order.
func manifestPaths(configDir string) []string {
	var paths []string
	for _, dir := range allBrowserDirs {
		paths = append(paths, filepath.Join(configDir, dir, "NativeMessagingHosts", "com.fazai.browser.json"))
	}
	return paths
}

func TestRunBrowserCommandInstallsAll(t *testing.T) {
	dir := t.TempDir()
	executable := writeTestExecutable(t, dir)
	configDir := filepath.Join(dir, "config")
	var out bytes.Buffer
	if err := runBrowserCommand([]string{"install"}, configDir, executable, &out, browser.Install); err != nil {
		t.Fatalf("runBrowserCommand install: %v", err)
	}
	paths := manifestPaths(configDir)
	wantOut := strings.Join(paths, "\n") + "\n"
	if out.String() != wantOut {
		t.Fatalf("stdout = %q, want %q", out.String(), wantOut)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("manifest %s: %v", path, err)
			continue
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("manifest %s mode = %o, want 600", path, info.Mode().Perm())
		}
	}
	wrapper := filepath.Join(configDir, "fazai", "browser-host")
	info, err := os.Stat(wrapper)
	if err != nil {
		t.Fatalf("wrapper %s: %v", wrapper, err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("wrapper %s mode = %o, want 700", wrapper, info.Mode().Perm())
	}
}

func TestRunBrowserCommandInstallsSingleBrowser(t *testing.T) {
	tests := []struct {
		name string
		dir  string
		args []string
	}{
		{name: "chrome", dir: chromeDir, args: []string{"install", "--browser", "chrome"}},
		{name: "chromium", dir: chromiumDir, args: []string{"install", "--browser=chromium"}},
		{name: "helium", dir: "net.imput.helium", args: []string{"install", "--browser", "helium"}},
		{name: "brave", dir: braveDir, args: []string{"install", "--browser", "brave"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			executable := writeTestExecutable(t, root)
			configDir := filepath.Join(root, "config")
			var out bytes.Buffer
			if err := runBrowserCommand(tt.args, configDir, executable, &out, browser.Install); err != nil {
				t.Fatalf("runBrowserCommand %q: %v", tt.args, err)
			}
			want := filepath.Join(configDir, tt.dir, "NativeMessagingHosts", "com.fazai.browser.json")
			if out.String() != want+"\n" {
				t.Fatalf("stdout = %q, want %q", out.String(), want+"\n")
			}
			for _, path := range manifestPaths(configDir) {
				_, err := os.Stat(path)
				if path == want {
					if err != nil {
						t.Errorf("expected manifest %s: %v", path, err)
					}
					continue
				}
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected manifest %s: stat error = %v", path, err)
				}
			}
		})
	}
}

// A later browser failing must still print the manifest written before it.
func TestRunBrowserCommandPrintsPathsOnPartialError(t *testing.T) {
	dir := t.TempDir()
	executable := writeTestExecutable(t, dir)
	configDir := filepath.Join(dir, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A regular file where the chromium config directory belongs makes the second manifest fail.
	if err := os.WriteFile(filepath.Join(configDir, chromiumDir), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runBrowserCommand([]string{"install"}, configDir, executable, &out, browser.Install)
	if err == nil {
		t.Fatal("runBrowserCommand succeeded with a blocked chromium directory")
	}
	if !strings.Contains(err.Error(), "browser install") {
		t.Fatalf("error = %q, want browser install context", err)
	}
	paths := manifestPaths(configDir)
	wantOut := paths[0] + "\n"
	if out.String() != wantOut {
		t.Fatalf("stdout = %q, want %q", out.String(), wantOut)
	}
	if _, statErr := os.Stat(paths[0]); statErr != nil {
		t.Errorf("first manifest %s: %v", paths[0], statErr)
	}
	if _, statErr := os.Stat(paths[2]); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("helium manifest was written despite the error: %v", statErr)
	}
}

func TestRunBrowserCommandHelpAndErrors(t *testing.T) {
	t.Run("help prints usage", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		var out bytes.Buffer
		if err := runBrowserCommand([]string{"install", "--help"}, configDir, writeTestExecutable(t, dir), &out, browser.Install); err != nil {
			t.Fatalf("help: %v", err)
		}
		if out.String() != browserUsage+"\n" {
			t.Fatalf("stdout = %q, want %q", out.String(), browserUsage+"\n")
		}
		if _, err := os.Stat(configDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("help created config dir: %v", err)
		}
	})

	t.Run("invalid browser writes nothing", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		var out bytes.Buffer
		err := runBrowserCommand([]string{"install", "--browser", "safari"}, configDir, writeTestExecutable(t, dir), &out, browser.Install)
		if err == nil {
			t.Fatal("invalid browser succeeded")
		}
		if out.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", out.String())
		}
		if _, statErr := os.Stat(configDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("invalid browser created config dir: %v", statErr)
		}
	})

	t.Run("missing executable writes nothing", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		var out bytes.Buffer
		err := runBrowserCommand([]string{"install"}, configDir, filepath.Join(dir, "missing-fazai"), &out, browser.Install)
		if err == nil {
			t.Fatal("missing executable succeeded")
		}
		if out.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", out.String())
		}
		if _, statErr := os.Stat(configDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("missing executable created config dir: %v", statErr)
		}
	})

	t.Run("stdout error is reported", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		err := runBrowserCommand([]string{"install", "--browser", "chrome"}, configDir, writeTestExecutable(t, dir), failingWriter{}, browser.Install)
		if err == nil {
			t.Fatal("runBrowserCommand succeeded with a failing stdout")
		}
		if !strings.Contains(err.Error(), "print manifest path") {
			t.Fatalf("error = %q, want print manifest path context", err)
		}
	})
}

// Linux never treats a bare origin as a launch: the wrapper always names browser-host, and an
// origin first is an unknown command as before.
func TestSplitCommandLinuxOriginIsNotALaunch(t *testing.T) {
	origin := "chrome-extension://" + browser.ExtensionID + "/"
	cmd, args := splitCommand([]string{origin, "--parent-window=1"})
	if cmd != origin || len(args) != 1 {
		t.Errorf("splitCommand(origin) = %q, %q", cmd, args)
	}
	// Extra Chromium arguments keep reaching the runner on Linux.
	called := false
	run := func(context.Context, string, io.Reader, io.Writer, string) error { called = true; return nil }
	if err := browserHost(context.Background(), []string{origin, "--anything"}, strings.NewReader(""), io.Discard, "/tmp/s", run); err != nil || !called {
		t.Errorf("Linux browserHost with an extra argument: err = %v, called = %v", err, called)
	}
}
