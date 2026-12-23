package browser

import (
	"fmt"
	"os"
	"path/filepath"
)

// installBrowserDirs names each supported browser's configuration directory below the
// XDG config root. The order is the order Install reports and writes for "all".
var installBrowserDirs = []installBrowser{
	{"chrome", "google-chrome"},
	{"chromium", "chromium"},
	{"helium", "net.imput.helium"},
	{"brave", filepath.Join("BraveSoftware", "Brave-Browser")},
}

// defaultConfigRoot is XDG_CONFIG_HOME, or ~/.config as the XDG spec requires.
func defaultConfigRoot() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Clean(xdg), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("browser install: cannot resolve the config directory (set XDG_CONFIG_HOME or HOME): %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("browser install: home directory %q is not absolute; set XDG_CONFIG_HOME or HOME to an absolute path", home)
	}
	return filepath.Join(home, ".config"), nil
}
