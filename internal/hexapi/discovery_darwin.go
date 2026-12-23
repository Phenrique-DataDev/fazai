package hexapi

import (
	"fmt"
	"os"
	"path/filepath"
)

// DefaultDiscoveryPath returns ~/Library/Application Support/hex/local-api.json. Hex ignores the
// XDG variables on macOS, so fazai does too.
func DefaultDiscoveryPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for Hex discovery: %w", err)
	}
	return filepath.Join(home, "Library", "Application Support", "hex", "local-api.json"), nil
}
