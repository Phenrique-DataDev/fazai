//go:build !windows

package ipc

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// listenSocket binds path in a 0700 directory, replacing a stale socket. It fails if another
// daemon answers.
func listenSocket(path string) (net.Listener, error) {
	if len(path) > maxUnixSocketPath {
		return nil, fmt.Errorf("ipc: socket path %s is %d bytes, longer than the %d allowed; set FAZAI_SOCKET to a shorter path", path, len(path), maxUnixSocketPath)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", path, 300*time.Millisecond); err == nil {
		_ = c.Close()
		return nil, fmt.Errorf("ipc: another fazai is already running (%s)", path)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return ln, nil
}

// dialPath has nothing to check here: the server checks the client by its peer credentials.
func dialPath(path string) (string, error) { return path, nil }
