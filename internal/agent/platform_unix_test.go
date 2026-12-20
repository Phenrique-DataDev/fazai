//go:build !windows

package agent

import (
	"strings"
	"testing"
)

// posixOnly marks a test whose expectations are POSIX paths, modes or processes.
func posixOnly(t *testing.T) { t.Helper() }

func TestSystemPromptNamesWayland(t *testing.T) {
	if !strings.Contains(systemPrompt, "operates the user's Linux desktop (Wayland)") {
		t.Fatal("the Linux build's prompt must name the Wayland desktop")
	}
}
