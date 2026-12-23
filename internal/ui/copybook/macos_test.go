package copybook_test

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

func TestSetupLine(t *testing.T) {
	for want, got := range map[string]string{
		"Hex: Working": copybook.SetupLine("Hex", "Working", ""),
		"Screen recording: Not allowed yet. Lets fazai see the screen.": copybook.SetupLine("Screen recording", "Not allowed yet", "Lets fazai see the screen."),
		"Couldn't ask for it: no answer":                                copybook.SetupPermissionFailed("no answer"),
		"Allow Accessibility":                                           copybook.SetupPermissionButton("Accessibility"),
	} {
		if got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
