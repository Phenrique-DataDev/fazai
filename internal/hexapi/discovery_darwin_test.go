package hexapi

import "testing"

func TestDefaultDiscoveryPath(t *testing.T) {
	t.Setenv("HOME", "/tmp/fake-home")
	t.Setenv("XDG_DATA_HOME", "/tmp/custom-xdg-data") // Hex ignores it on macOS
	got, err := DefaultDiscoveryPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := "/tmp/fake-home/Library/Application Support/hex/local-api.json"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
