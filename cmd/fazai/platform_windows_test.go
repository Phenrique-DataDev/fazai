//go:build windows

package main

import "testing"

// posixOnly skips a test whose fixtures are POSIX: shell scripts posing as claude, /home paths,
// Linux desktop helpers or the AT-SPI backend. The Windows behavior has tests of its own.
func posixOnly(t *testing.T) {
	t.Helper()
	t.Skip("POSIX fixtures")
}
