package ipc

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultSocketPathUnix(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	if got := defaultSocketPath(); got != "/run/user/1000/fazai/fazai.sock" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	want := filepath.Join(os.TempDir(), fmt.Sprintf("fazai-%d", os.Getuid()), "fazai", "fazai.sock")
	if got := defaultSocketPath(); got != want {
		t.Fatalf("fallback: got %q, want %q", got, want)
	}
}

func TestNotRunningTextNamesTheService(t *testing.T) {
	if !strings.Contains(notRunningText, "systemctl") {
		t.Fatalf("Linux guidance lost systemctl: %q", notRunningText)
	}
}
