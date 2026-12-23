package hexapi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLookHexPrefersPathThenTheApp(t *testing.T) {
	bin, app := t.TempDir(), filepath.Join(t.TempDir(), "hex")
	t.Setenv("PATH", bin)
	if got, err := lookHex(app); err == nil {
		t.Fatalf("found %q with no Hex anywhere", got)
	}
	if err := os.WriteFile(app, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := lookHex(app); err != nil || got != app {
		t.Fatalf("got %q, %v; want the app's own command", got, err)
	}
	onPath := filepath.Join(bin, "hex")
	if err := os.WriteFile(onPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := lookHex(app); err != nil || got != onPath {
		t.Fatalf("got %q, %v; want the one on PATH", got, err)
	}
}
