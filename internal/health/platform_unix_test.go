//go:build !windows

package health

import "testing"

// posixOnly marks a test whose expectations are POSIX paths, modes or processes.
func posixOnly(t *testing.T) { t.Helper() }
