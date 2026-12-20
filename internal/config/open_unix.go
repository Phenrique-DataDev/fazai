//go:build !windows

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// openNoFollow opens path for reading, refusing a symlink and never blocking on a FIFO.
func openNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("config: %s is a symlink", path)
	}
	return f, err
}

func xdgDir(injected, env, fallback string) (string, error) {
	if injected != "" {
		if !filepath.IsAbs(injected) {
			return "", fmt.Errorf("config: directory %q is not absolute", injected)
		}
		return filepath.Clean(injected), nil
	}
	if base := os.Getenv(env); filepath.IsAbs(base) {
		return filepath.Join(base, "fazai"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("config: cannot resolve %s (set it or $HOME): %w", env, err)
	}
	return filepath.Join(home, fallback, "fazai"), nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
