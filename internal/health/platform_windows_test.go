//go:build windows

package health

import "testing"

// posixOnly skips a test whose expectations are POSIX paths, modes or processes; the Windows
// behavior has tests of its own.
func posixOnly(t *testing.T) {
	t.Helper()
	t.Skip("POSIX-specific expectations")
}
