package agent

import (
	"strings"
	"testing"
)

func TestSystemPromptNamesMacOS(t *testing.T) {
	for _, want := range []string{
		"operates the user's Mac (macOS) on their behalf",
		"The elements come from macOS Accessibility.",
		"annotate draws circles, arrows, labels and highlights over the screen to show the user something; it never clicks or types.\n- In press_keys, super is the Command key",
		"run_command executes exactly the command string you give it. On macOS it runs through /bin/sh",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Errorf("the macOS prompt lacks %q", want)
		}
	}
	for _, bad := range []string{"Linux", "Wayland", "Windows", "cmd.exe", "UI Automation", "--force-renderer-accessibility"} {
		if strings.Contains(systemPrompt, bad) {
			t.Errorf("the macOS prompt says %q", bad)
		}
	}
}
