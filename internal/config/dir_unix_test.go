//go:build !windows

package config

import (
	"path/filepath"
	"testing"
)

func TestNewRelativeXDGEnvFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "not-absolute")
	t.Setenv("HOME", home)
	st, err := New(Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, unixConfigDir, "fazai", settingsFile)
	if st.SettingsPath() != want {
		t.Fatalf("relative XDG dir must be ignored: got %s, want %s", st.SettingsPath(), want)
	}
}

func TestNewStateFallbackHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "not-absolute")
	t.Setenv("HOME", home)
	st, err := New(Dirs{Config: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, unixStateDir, "fazai", historyDirName)
	if st.HistoryDir() != want {
		t.Fatalf("got %s, want %s", st.HistoryDir(), want)
	}
}
