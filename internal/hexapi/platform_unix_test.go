//go:build !windows

package hexapi

import (
	"syscall"
	"testing"
)

// mkfifo creates a named pipe at path for the non-regular-file tests.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
}

// posixOnly marks a test whose expectations are POSIX paths, modes or processes.
func posixOnly(t *testing.T) { t.Helper() }
