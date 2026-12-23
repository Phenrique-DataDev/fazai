//go:build !windows

package hexapi

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// readDiscoveryFile reads at most maxDiscoveryBytes of a regular discovery file. A missing
// file means Hex isn't running; a FIFO, directory or oversized file is invalid discovery.
func readDiscoveryFile(path string) ([]byte, error) {
	// Open with O_NONBLOCK so a FIFO (named pipe) at the discovery path never blocks open;
	// regular files and symlinks to regular files open normally and pass the IsRegular check.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("Hex discovery file not found: %w", ErrNotRunning)
		}
		if errors.Is(err, syscall.ENXIO) {
			return nil, fmt.Errorf("Hex discovery path is not a regular file: %w", ErrInvalidDiscovery)
		}
		return nil, fmt.Errorf("open Hex discovery file: %w", err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat Hex discovery file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("Hex discovery path is not a regular file: %w", ErrInvalidDiscovery)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxDiscoveryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read Hex discovery file: %w", err)
	}
	if len(data) > maxDiscoveryBytes {
		return nil, fmt.Errorf("Hex discovery file exceeds size limit: %w", ErrInvalidDiscovery)
	}
	return data, nil
}
