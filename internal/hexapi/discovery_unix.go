//go:build !windows

package hexapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDiscoveryPath returns $XDG_DATA_HOME/hex/local-api.json when XDG_DATA_HOME is
// set to an absolute path, falling back to ~/.local/share/hex/local-api.json otherwise.
func DefaultDiscoveryPath() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "hex", "local-api.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for Hex discovery: %w", err)
	}
	return filepath.Join(home, ".local", "share", "hex", "local-api.json"), nil
}
