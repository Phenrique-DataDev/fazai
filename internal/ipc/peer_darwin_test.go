package ipc

import (
	"path/filepath"
	"testing"
)

func TestDefaultSocketPathDarwin(t *testing.T) {
	t.Setenv("HOME", "/Users/someone")
	t.Setenv("XDG_RUNTIME_DIR", "/ignored")
	want := filepath.Join("/Users/someone", "Library", "Application Support", "fazai", "run", "fazai.sock")
	if got := defaultSocketPath(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	// Room for the longest account names in practice.
	if n := maxUnixSocketPath - len(want) + len("someone"); n < 40 {
		t.Fatalf("only %d bytes left for the account name", n)
	}
}
