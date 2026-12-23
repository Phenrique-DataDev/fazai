package hexapi

import (
	"path/filepath"
	"testing"
)

func TestDefaultDiscoveryPath(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/tmp/custom-xdg-data")
	got, err := DefaultDiscoveryPath()
	if err != nil {
		t.Fatalf("DefaultDiscoveryPath with XDG_DATA_HOME: %v", err)
	}
	want := filepath.Join("/tmp/custom-xdg-data", "hex", "local-api.json")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("HOME", "/tmp/fake-home")
	got, err = DefaultDiscoveryPath()
	if err != nil {
		t.Fatalf("DefaultDiscoveryPath fallback: %v", err)
	}
	want = filepath.Join("/tmp/fake-home", ".local", "share", "hex", "local-api.json")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	for _, rel := range []string{"relative/share", "./local-share", "../share"} {
		t.Setenv("XDG_DATA_HOME", rel)
		got, err = DefaultDiscoveryPath()
		if err != nil {
			t.Fatalf("DefaultDiscoveryPath relative %q: %v", rel, err)
		}
		if got != want {
			t.Fatalf("relative XDG_DATA_HOME %q was not ignored: got %q, want %q", rel, got, want)
		}
	}
}
