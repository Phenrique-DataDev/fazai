package browser

import (
	"path/filepath"
	"slices"
	"testing"
)

// The browsers' folders below ~/.config.
const (
	chromeDir   = "google-chrome"
	chromiumDir = "chromium"
	braveDir    = "BraveSoftware/Brave-Browser"
)

// allBrowserDirs is where "all" writes a manifest, in order.
var allBrowserDirs = []string{chromeDir, chromiumDir, "net.imput.helium", braveDir}

func TestInstallUsesAbsoluteXDGConfigHome(t *testing.T) {
	xdg := filepath.Join(t.TempDir(), "xdg-config")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	paths, err := Install("", exe, "chrome")
	if err != nil {
		t.Fatalf("Install with XDG config: %v", err)
	}
	want := []string{filepath.Join(xdg, chromeDir, "NativeMessagingHosts", HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
}

func TestInstallFallsBackToHomeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "relative-config")
	t.Setenv("HOME", home)
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	paths, err := Install("", exe, "chrome")
	if err != nil {
		t.Fatalf("Install with HOME fallback: %v", err)
	}
	want := []string{filepath.Join(home, ".config", chromeDir, "NativeMessagingHosts", HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
}
