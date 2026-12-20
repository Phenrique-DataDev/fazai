//go:build windows

package agent

import (
	"strings"
	"testing"
)

// posixOnly skips a test whose expectations are POSIX paths, modes or processes; the Windows
// behavior has tests of its own.
func posixOnly(t *testing.T) {
	t.Helper()
	t.Skip("POSIX-specific expectations")
}

func TestSystemPromptNamesWindows(t *testing.T) {
	if !strings.Contains(systemPrompt, "operates the user's Windows desktop") {
		t.Fatal("the Windows build's prompt must name the Windows desktop")
	}
	for _, bad := range []string{"Wayland", "Linux", "--force-renderer-accessibility"} {
		if strings.Contains(systemPrompt, bad) {
			t.Errorf("the Windows build's prompt still says %q", bad)
		}
	}
}
