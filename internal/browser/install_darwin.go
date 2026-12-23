package browser

import (
	"fmt"
	"os"
	"path/filepath"
)

// installBrowserDirs names each supported browser's folder in ~/Library/Application Support. The
// order is the order Install reports and writes for "all". Brave has no folder of its own: on macOS
// it looks for native messaging hosts where Chrome does.
var installBrowserDirs = []installBrowser{
	{"chrome", filepath.Join("Google", "Chrome")},
	{"chromium", "Chromium"},
	{"helium", "net.imput.helium"},
	{"brave", filepath.Join("Google", "Chrome")},
}

// defaultConfigRoot is ~/Library/Application Support. Browsers ignore the XDG variables on macOS,
// so following them here would install where no browser looks.
func defaultConfigRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("browser install: cannot resolve the home directory: %w", err)
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("browser install: home directory %q is not absolute; set HOME to an absolute path", home)
	}
	return filepath.Join(home, "Library", "Application Support"), nil
}
