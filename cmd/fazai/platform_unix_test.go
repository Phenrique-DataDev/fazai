//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// posixOnly marks a test whose fixtures are POSIX: shell scripts posing as an agent CLI, /home
// paths, Linux desktop helpers (gtk-launch, xdg-open, wl-copy) or the AT-SPI backend.
func posixOnly(t *testing.T) { t.Helper() }

// writeSettingsFixture writes cfg/fazai/settings.json the way the settings store expects to
// find it on this platform (a 0700 directory and a 0600 file).
func writeSettingsFixture(t *testing.T, cfg string, data []byte) {
	t.Helper()
	dir := filepath.Join(cfg, "fazai")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
