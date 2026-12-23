package agent

import (
	"os"
	"strings"
	"testing"
)

// The Linux prompt is pinned byte for byte: splitting out the platform constants must not change
// a single character the Linux backends send. The golden file ends with one newline the prompt
// does not have.
func TestSystemPromptLinuxBytesUnchanged(t *testing.T) {
	raw, err := os.ReadFile("testdata/system_prompt_linux.txt")
	if err != nil {
		t.Fatal(err)
	}
	want, ok := strings.CutSuffix(string(raw), "\n")
	if !ok || strings.HasSuffix(want, "\n") {
		t.Fatal("golden prompt must end with exactly one newline")
	}
	if systemPrompt != want {
		for i := 0; i < len(want) && i < len(systemPrompt); i++ {
			if want[i] != systemPrompt[i] {
				t.Fatalf("Linux prompt differs from the golden file at byte %d: %q, want %q", i, systemPrompt[i:min(i+40, len(systemPrompt))], want[i:min(i+40, len(want))])
			}
		}
		t.Fatalf("Linux prompt length = %d, golden = %d", len(systemPrompt), len(want))
	}
}

func TestSystemPromptNamesWayland(t *testing.T) {
	for _, want := range []string{
		"operates the user's Linux desktop (Wayland) on their behalf",
		"Chromium-based ones need --force-renderer-accessibility",
		"run_command executes exactly the command string you give it. The user must approve",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Errorf("the Linux prompt lacks %q", want)
		}
	}
	for _, bad := range []string{"Windows", "cmd.exe", "UI Automation", "PowerShell"} {
		if strings.Contains(systemPrompt, bad) {
			t.Errorf("the Linux prompt says %q", bad)
		}
	}
}
