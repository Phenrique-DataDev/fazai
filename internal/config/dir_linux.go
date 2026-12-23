package config

import (
	"fmt"
	"os"
	"path/filepath"
)

func defaultDir(role dirRole) (string, error) {
	if base := os.Getenv(role.xdgEnv); filepath.IsAbs(base) {
		return filepath.Join(base, "fazai"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: cannot resolve %s (set it or $HOME): %w", role.xdgEnv, err)
	}
	return filepath.Join(home, role.homeSuffix, "fazai"), nil
}
