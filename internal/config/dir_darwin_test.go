package config

import (
	"path/filepath"
	"testing"
)

// Where settings and history live below the home folder.
const (
	unixConfigDir = "Library/Application Support"
	unixStateDir  = "Library/Application Support"
)

func TestSettingsAndHistoryShareTheSupportFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	st, err := New(Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "Library", "Application Support", "fazai")
	if st.configDir != want || st.stateDir != want {
		t.Fatalf("settings in %s, history in %s; want both in %s", st.configDir, st.stateDir, want)
	}
}
