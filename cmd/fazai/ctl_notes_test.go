package main

import (
	"path/filepath"
	"testing"

	"github.com/nathabonfim59/fazai/internal/config"
)

// memoryStore is a real store in a temporary folder, wired as the daemon wires it.
func memoryStore(t *testing.T) (*config.Store, harnessOpts) {
	t.Helper()
	dir := t.TempDir()
	st, err := config.New(config.Dirs{Config: filepath.Join(dir, "cfg"), State: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	return st, harnessOpts{mod: func(d *coreDeps, _ string) { d.Memory = st }}
}

func TestRunCtlNotes(t *testing.T) {
	st, opts := memoryStore(t)
	h := newHarness(t, opts)
	t.Setenv("FAZAI_SOCKET", h.sock)
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"notes"}, "no notes\n"},
		{[]string{"notes", "add", "Gmail", "Sign", "as", "Ana"}, "Gmail\n  1. Sign as Ana\n"},
		{[]string{"notes", "add", "gmail", "Never use Reply all"}, "Gmail\n  1. Sign as Ana\n  2. Never use Reply all\n"},
		{[]string{"notes", "remove", "Gmail", "1"}, "Gmail\n  1. Never use Reply all\n"},
		{[]string{"notes", "list"}, "Gmail\n  1. Never use Reply all\n"},
		{[]string{"notes", "remove", "Gmail"}, "no notes\n"},
	} {
		out, err := captureStdout(t, func() error { return runCtl(step.args) })
		if err != nil || out != step.want {
			t.Fatalf("%v printed %q, %v; want %q", step.args, out, err, step.want)
		}
	}
	if err := runCtl([]string{"notes", "add", "Slack", "Be brief"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"notes", "add"},
		{"notes", "add", "Gmail"},
		{"notes", "add", "Gmail", "two\nlines"},
		{"notes", "remove"},
		{"notes", "remove", "Teams"},
		{"notes", "remove", "Slack", "2"},
		{"notes", "remove", "Slack", "0"},
		{"notes", "remove", "Slack", "one"},
		{"notes", "list", "Slack"},
		{"notes", "clear"},
	} {
		if err := runCtl(args); err == nil {
			t.Errorf("runCtl %q accepted", args)
		}
	}
	if n, err := st.LoadNotes(); err != nil || len(n) != 1 || n[0].App != "Slack" {
		t.Fatalf("saved notes %+v, %v", n, err)
	}
}
