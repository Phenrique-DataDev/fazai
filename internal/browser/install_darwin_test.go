package browser

import (
	"path/filepath"
	"slices"
	"testing"
)

// The browsers' folders below ~/Library/Application Support.
const (
	chromeDir   = "Google/Chrome"
	chromiumDir = "Chromium"
	braveDir    = chromeDir // Brave looks where Chrome does
)

// allBrowserDirs is where "all" writes a manifest, in order: the folder Chrome and Brave share is
// written once.
var allBrowserDirs = []string{chromeDir, chromiumDir, "net.imput.helium"}

func TestInstallUsesApplicationSupport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg")) // browsers ignore it on macOS
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	paths, err := Install("", exe, "chrome")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(home, "Library", "Application Support", chromeDir, "NativeMessagingHosts", HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
}
