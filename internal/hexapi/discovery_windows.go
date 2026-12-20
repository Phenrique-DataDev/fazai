//go:build windows

package hexapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultDiscoveryPath returns where Hex for Windows writes its discovery file: its support
// folder, HEX_APPLICATION_SUPPORT_DIR when set, else %APPDATA%\hex (Hex's src/app_paths.rs).
func DefaultDiscoveryPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("HEX_APPLICATION_SUPPORT_DIR")); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "local-api.json"), nil
	}
	appData, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve the profile folder for Hex discovery: %w", err)
	}
	return filepath.Join(appData, "hex", "local-api.json"), nil
}
