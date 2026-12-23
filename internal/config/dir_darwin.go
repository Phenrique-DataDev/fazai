package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// defaultDir is ~/Library/Application Support/fazai for both roles, where macOS apps keep what the
// user would not open by hand: settings.json and the history folder sit side by side. An absolute
// XDG variable still wins, as on Linux: it is how tests and portable setups redirect fazai.
func defaultDir(role dirRole) (string, error) {
	if base := os.Getenv(role.xdgEnv); filepath.IsAbs(base) {
		return filepath.Join(base, "fazai"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: cannot resolve %s (set it or $HOME): %w", role.xdgEnv, err)
	}
	return filepath.Join(home, "Library", "Application Support", "fazai"), nil
}
