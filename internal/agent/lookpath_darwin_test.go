package agent

import (
	"strings"
	"testing"
)

func TestPathWithInstallDirs(t *testing.T) {
	const system = "/usr/bin:/bin:/usr/sbin:/sbin"
	got := PathWithInstallDirs(system, "/Users/someone")
	if !strings.HasPrefix(got, system+":/Users/someone/.local/bin:") || !strings.HasSuffix(got, ":/opt/homebrew/bin:/usr/local/bin") {
		t.Errorf("got %q", got)
	}
	if again := PathWithInstallDirs(got, "/Users/someone"); again != got {
		t.Errorf("a second call changed it to %q", again)
	}
	if got, want := PathWithInstallDirs(system, ""), system+":/opt/homebrew/bin:/usr/local/bin"; got != want {
		t.Errorf("without a home folder: %q, want %q", got, want)
	}
}
