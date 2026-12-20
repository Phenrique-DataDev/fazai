//go:build !windows

package main

import "testing"

// posixOnly marks a test whose fixtures are POSIX: shell scripts posing as claude, /home paths,
// Linux desktop helpers (gtk-launch, xdg-open, wl-copy) or the AT-SPI backend.
func posixOnly(t *testing.T) { t.Helper() }
