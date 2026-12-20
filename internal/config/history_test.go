package config

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

func newHistStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := New(Dirs{Config: filepath.Join(dir, "cfg"), State: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	return st, filepath.Join(dir, "state", historyDirName)
}

var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func sampleConv() core.Conversation {
	return core.Conversation{
		ID:      "conv-1",
		Title:   "Open the calendar",
		Started: t0,
		Updated: t0.Add(2 * time.Minute),
		Messages: []core.Message{
			{Role: core.RoleUser, Text: "open the calendar", At: t0},
			{Role: core.RoleStep, At: t0.Add(10 * time.Second), Step: &core.Step{
				ID: "s1", Tool: "launch_app", Title: "Opening Calendar", Detail: "org.gnome.Calendar",
				Status: core.StepOK, Start: t0.Add(9 * time.Second), End: t0.Add(10 * time.Second),
				Target: &desktop.Point{X: 42, Y: 7},
			}},
			{Role: core.RoleAssistant, Text: "Calendar is open.", At: t0.Add(11 * time.Second)},
			{Role: core.RoleStep, At: t0.Add(20 * time.Second), Step: &core.Step{
				ID: "s2", Tool: "click", Title: "Clicking “New”", Status: core.StepFailed,
				Error: "no such element", Start: t0.Add(19 * time.Second), End: t0.Add(20 * time.Second),
			}},
			{Role: core.RoleUser, Text: "try again", At: t0.Add(30 * time.Second)},
			{Role: core.RoleAssistant, Text: "Done.", At: t0.Add(40 * time.Second)},
		},
	}
}

func writeHistFile(t *testing.T, st *Store, name, body string) {
	t.Helper()
	path := filepath.Join(st.HistoryDir(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSaveLoadRoundtripRestart(t *testing.T) {
	posixOnly(t)
	st, histDir := newHistStore(t)
	in := sampleConv()
	if err := st.SaveConversation(in); err != nil {
		t.Fatal(err)
	}

	// A fresh Store over the same dirs simulates a restart.
	st2, err := New(Dirs{Config: filepath.Join(filepath.Dir(filepath.Dir(histDir)), "cfg"), State: filepath.Dir(histDir)})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st2.LoadConversation("conv-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != len(in.Messages) {
		t.Fatalf("got %d messages, want %d", len(got.Messages), len(in.Messages))
	}
	for i := range in.Messages {
		g, w := got.Messages[i], in.Messages[i]
		if g.Role != w.Role || g.Text != w.Text || !g.At.Equal(w.At) {
			t.Fatalf("message %d: got %+v want %+v", i, g, w)
		}
		if (g.Step == nil) != (w.Step == nil) {
			t.Fatalf("message %d: step presence mismatch", i)
		}
		if g.Step != nil {
			gs, ws := *g.Step, *w.Step
			gt, wt := gs.Target, ws.Target
			gs.Target, ws.Target = nil, nil
			if gs != ws {
				t.Fatalf("message %d step: got %+v want %+v", i, gs, ws)
			}
			if (gt == nil) != (wt == nil) || (gt != nil && *gt != *wt) {
				t.Fatalf("message %d step target: got %v want %v", i, gt, wt)
			}
		}
	}
	if got.ID != in.ID || got.Title != in.Title || !got.Started.Equal(in.Started) || !got.Updated.Equal(in.Updated) {
		t.Fatalf("got %+v want %+v", got, in)
	}

	info, err := os.Stat(st.conversationPath("conv-1"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("history file mode %v, want 0600", info.Mode().Perm())
	}
	if d, err := os.Stat(histDir); err != nil || d.Mode().Perm() != 0o700 {
		t.Fatalf("history dir mode %v, err %v, want 0700", d.Mode().Perm(), err)
	}
	if d, err := os.Stat(filepath.Dir(histDir)); err != nil || d.Mode().Perm() != 0o700 {
		t.Fatalf("state dir mode %v, err %v, want 0700", d.Mode().Perm(), err)
	}
}

func TestSaveWritesTextOnly(t *testing.T) {
	st, _ := newHistStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(st.conversationPath("conv-1"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatal(err)
	}
	for key := range top {
		switch key {
		case "format", "id", "title", "started", "updated", "messages":
		default:
			t.Fatalf("unexpected top-level key %q in history file", key)
		}
	}
	msgs := top["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatal("no messages stored")
	}
	for _, m := range msgs {
		mm := m.(map[string]any)
		for key := range mm {
			switch key {
			case "role", "text", "step", "at":
			default:
				t.Fatalf("unexpected message key %q in history file", key)
			}
		}
		step, ok := mm["step"]
		if !ok {
			continue
		}
		for key := range step.(map[string]any) {
			switch key {
			case "id", "tool", "title", "detail", "status", "error", "start", "end", "target":
			default:
				t.Fatalf("unexpected step key %q in history file", key)
			}
		}
		if target, ok := step.(map[string]any)["target"]; ok {
			for key := range target.(map[string]any) {
				switch key {
				case "x", "y":
				default:
					t.Fatalf("unexpected target key %q in history file", key)
				}
			}
		}
	}
}

func TestListNewestFirstAndTurnCount(t *testing.T) {
	st, _ := newHistStore(t)
	old := core.Conversation{ID: "a", Title: "old", Started: t0, Updated: t0.Add(time.Hour),
		Messages: []core.Message{{Role: core.RoleUser, Text: "hi", At: t0}}}
	mid := core.Conversation{ID: "b", Title: "mid", Started: t0.Add(2 * time.Hour), Updated: t0.Add(2 * time.Hour),
		Messages: []core.Message{
			{Role: core.RoleUser, Text: "one", At: t0},
			{Role: core.RoleAssistant, Text: "ok", At: t0},
			{Role: core.RoleUser, Text: "two", At: t0},
		}}
	newest := core.Conversation{ID: "c", Title: "new", Started: t0.Add(3 * time.Hour), Updated: t0.Add(3 * time.Hour)}
	for _, c := range []core.Conversation{mid, newest, old} {
		if err := st.SaveConversation(c); err != nil {
			t.Fatal(err)
		}
	}
	infos, err := st.ListConversations()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 {
		t.Fatalf("got %d infos, want 3", len(infos))
	}
	if infos[0].ID != "c" || infos[1].ID != "b" || infos[2].ID != "a" {
		t.Fatalf("order %s %s %s, want c b a", infos[0].ID, infos[1].ID, infos[2].ID)
	}
	if infos[1].Turns != 2 {
		t.Fatalf("conv b has %d turns, want 2 user messages", infos[1].Turns)
	}
	if infos[0].Turns != 0 || infos[1].Title != "mid" {
		t.Fatalf("unexpected infos %+v", infos)
	}
}

func TestListTieBreaksOnID(t *testing.T) {
	st, _ := newHistStore(t)
	for _, id := range []string{"z", "a"} {
		c := core.Conversation{ID: id, Started: t0, Updated: t0}
		if err := st.SaveConversation(c); err != nil {
			t.Fatal(err)
		}
	}
	infos, err := st.ListConversations()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || infos[0].ID != "a" || infos[1].ID != "z" {
		t.Fatalf("ties must sort by id: %+v", infos)
	}
}

func TestListMissingDir(t *testing.T) {
	st, _ := newHistStore(t)
	infos, err := st.ListConversations()
	if err != nil || infos != nil {
		t.Fatalf("missing dir: got %v err %v, want empty", infos, err)
	}
}

func TestListSkipsCorruptButReturnsValid(t *testing.T) {
	st, _ := newHistStore(t)
	good := core.Conversation{ID: "good", Title: "fine", Started: t0, Updated: t0}
	if err := st.SaveConversation(good); err != nil {
		t.Fatal(err)
	}
	writeHistFile(t, st, "broken.json", `{"format": 1, "id": "broken"`)
	writeHistFile(t, st, "notafile.txt", `ignored entirely`)
	writeHistFile(t, st, ".json", `{"format": 1, "id": "x"}`)
	// A path-safe file name whose stored id lies about it is also skipped.
	writeHistFile(t, st, "innocent.json", `{"format": 1, "id": "different"}`)

	infos, err := st.ListConversations()
	if err == nil {
		t.Fatal("corrupt files must produce a joined error")
	}
	if !strings.Contains(err.Error(), "broken.json") || !strings.Contains(err.Error(), "innocent.json") {
		t.Fatalf("error should name each bad file: %v", err)
	}
	if len(infos) != 1 || infos[0].ID != "good" {
		t.Fatalf("valid entries must survive: %+v", infos)
	}
}

func TestLoadMissingIsNotExist(t *testing.T) {
	st, _ := newHistStore(t)
	_, err := st.LoadConversation("nope")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("want fs.ErrNotExist, got %v", err)
	}
}

func TestLoadConvMalformed(t *testing.T) {
	cases := map[string]string{
		"truncated":       `{"format": 1, "id": "c1"`,
		"empty":           ``,
		"array":           `[]`,
		"trailing":        `{"format": 1, "id": "c1"} {}`,
		"no format":       `{"id": "c1"}`,
		"wrong format":    `{"format": 99, "id": "c1"}`,
		"bad role":        `{"format": 1, "id": "c1", "messages": [{"role": "system", "at": "2026-12-18T10:00:00Z"}]}`,
		"step nil":        `{"format": 1, "id": "c1", "messages": [{"role": "step", "at": "2026-12-18T10:00:00Z"}]}`,
		"step on user":    `{"format": 1, "id": "c1", "messages": [{"role": "user", "step": {"id": "s", "tool": "x", "status": "ok"}, "at": "2026-12-18T10:00:00Z"}]}`,
		"bad step status": `{"format": 1, "id": "c1", "messages": [{"role": "step", "step": {"id": "s", "tool": "x", "status": "whatever"}, "at": "2026-12-18T10:00:00Z"}]}`,
		"step no id":      `{"format": 1, "id": "c1", "messages": [{"role": "step", "step": {"tool": "x", "status": "ok"}, "at": "2026-12-18T10:00:00Z"}]}`,
		"end before start": `{"format": 1, "id": "c1", "messages": [{"role": "step", "step": {"id": "s", "tool": "x", "status": "ok",
			"start": "2026-12-18T10:01:00Z", "end": "2026-12-18T10:00:00Z"}, "at": "2026-12-18T10:00:00Z"}]}`,
		"id mismatch": `{"format": 1, "id": "other"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			st, _ := newHistStore(t)
			writeHistFile(t, st, "c1.json", body)
			_, err := st.LoadConversation("c1")
			if err == nil {
				t.Fatalf("malformed history %q loaded without error", body)
			}
		})
	}
}

func TestLoadConvRejectsSymlink(t *testing.T) {
	st, _ := newHistStore(t)
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{"format": 1, "id": "c1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, st.conversationPath("c1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LoadConversation("c1"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink rejection, got %v", err)
	}
}

func TestLoadConvRejectsNonRegularFile(t *testing.T) {
	st, _ := newHistStore(t)
	if err := os.MkdirAll(st.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	mkfifo(t, st.conversationPath("c1"))
	done := make(chan error, 1)
	go func() {
		_, err := st.LoadConversation("c1")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("want not-a-regular-file error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoadConversation blocked on a FIFO")
	}
}

func TestLoadConvTooLarge(t *testing.T) {
	st, _ := newHistStore(t)
	writeHistFile(t, st, "c1.json", `{"format": 1, "id": "c1"}`+strings.Repeat(" ", maxHistorySize))
	if _, err := st.LoadConversation("c1"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("want too-large error, got %v", err)
	}
}

func TestSaveRejectsSymlinkedHistoryDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(state, historyDirName)); err != nil {
		t.Fatal(err)
	}
	st, err := New(Dirs{Config: filepath.Join(dir, "cfg"), State: state})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(sampleConv()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink rejection, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "conv-1.json")); !os.IsNotExist(err) {
		t.Fatalf("no file may be written through a symlinked dir: %v", err)
	}
	if _, err := st.LoadConversation("conv-1"); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("load through a symlinked dir must fail, got %v", err)
	}
}

func TestSaveConvDoesNotWriteThroughSymlink(t *testing.T) {
	st, _ := newHistStore(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"format": 1, "id": "conv-1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, st.conversationPath("conv-1")); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	linked, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(linked) != `{"format": 1, "id": "conv-1"}` {
		t.Fatalf("symlink target was written through: %s", linked)
	}
	if _, err := st.LoadConversation("conv-1"); err != nil {
		t.Fatalf("saved file must load after replacing the symlink: %v", err)
	}
}

func TestSaveOverExisting(t *testing.T) {
	st, _ := newHistStore(t)
	c := sampleConv()
	if err := st.SaveConversation(c); err != nil {
		t.Fatal(err)
	}
	c.Title = "renamed"
	c.Messages = c.Messages[:1]
	if err := st.SaveConversation(c); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadConversation("conv-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "renamed" || len(got.Messages) != 1 {
		t.Fatalf("update lost: got %+v", got)
	}
}

func TestSaveConvFailureLeavesNoTempFile(t *testing.T) {
	st, histDir := newHistStore(t)
	// conv-1.json as a directory makes the rename fail after the temp write.
	if err := os.MkdirAll(st.conversationPath("conv-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(sampleConv()); err == nil {
		t.Fatal("save over a directory must fail")
	}
	entries, err := os.ReadDir(histDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".history-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestSaveConvRejectsOversizedBody(t *testing.T) {
	st, _ := newHistStore(t)
	big := core.Conversation{ID: "big", Started: t0,
		Messages: []core.Message{{Role: core.RoleUser, Text: strings.Repeat("m", maxHistorySize), At: t0}}}
	if err := st.SaveConversation(big); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("want oversize rejection, got %v", err)
	}
	if _, err := os.Stat(st.conversationPath("big")); !os.IsNotExist(err) {
		t.Fatalf("no file should exist after a rejected save: %v", err)
	}
}

func TestSaveRejectsInvalidConversations(t *testing.T) {
	bads := map[string]func(*core.Conversation){
		"empty id":      func(c *core.Conversation) { c.ID = "" },
		"dot id":        func(c *core.Conversation) { c.ID = "a.b" },
		"dotdot id":     func(c *core.Conversation) { c.ID = ".." },
		"slash id":      func(c *core.Conversation) { c.ID = "a/b" },
		"backslash id":  func(c *core.Conversation) { c.ID = `a\b` },
		"long id":       func(c *core.Conversation) { c.ID = strings.Repeat("x", maxIDLen+1) },
		"updated early": func(c *core.Conversation) { c.Updated = c.Started.Add(-time.Second) },
		"bad role":      func(c *core.Conversation) { c.Messages[0].Role = "system" },
		"user step": func(c *core.Conversation) {
			c.Messages[0].Step = &core.Step{ID: "s", Tool: "x", Status: core.StepOK}
		},
		"step nil":   func(c *core.Conversation) { c.Messages[1].Step = nil },
		"bad status": func(c *core.Conversation) { c.Messages[1].Step.Status = "huh" },
		"end early": func(c *core.Conversation) {
			c.Messages[1].Step.End = c.Messages[1].Step.Start.Add(-time.Second)
		},
	}
	for name, bad := range bads {
		t.Run(name, func(t *testing.T) {
			st, _ := newHistStore(t)
			c := sampleConv()
			bad(&c)
			if err := st.SaveConversation(c); err == nil {
				t.Fatalf("invalid conversation saved: %s", name)
			}
		})
	}
}

func TestInvalidIDRejectedEverywhere(t *testing.T) {
	st, _ := newHistStore(t)
	for _, id := range []string{"", ".", "..", "a/b", "a\\b", "a.b", "x y", "é"} {
		if _, err := st.LoadConversation(id); err == nil {
			t.Fatalf("load id %q must fail", id)
		}
		if err := st.DeleteConversation(id); err == nil {
			t.Fatalf("delete id %q must fail", id)
		}
		if err := st.SaveConversation(core.Conversation{ID: id}); err == nil {
			t.Fatalf("save id %q must fail", id)
		}
	}
}

func TestDeleteConversation(t *testing.T) {
	st, _ := newHistStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteConversation("conv-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.conversationPath("conv-1")); !os.IsNotExist(err) {
		t.Fatalf("file must be gone: %v", err)
	}
	// Idempotent: deleting again is a no-op.
	if err := st.DeleteConversation("conv-1"); err != nil {
		t.Fatalf("deleting a missing conversation must succeed: %v", err)
	}
	if err := st.DeleteConversation("never-existed"); err != nil {
		t.Fatalf("deleting absent id must succeed: %v", err)
	}
}

func TestDeleteRefusesNonRegular(t *testing.T) {
	st, _ := newHistStore(t)
	if err := os.MkdirAll(st.HistoryDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// A directory where the file belongs is refused, not removed.
	if err := os.MkdirAll(st.conversationPath("dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteConversation("dir"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("want not-a-regular-file refusal, got %v", err)
	}
	if _, err := os.Stat(st.conversationPath("dir")); err != nil {
		t.Fatalf("directory must be left alone: %v", err)
	}
	// A symlink is refused, not followed and not removed.
	target := filepath.Join(t.TempDir(), "victim.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, st.conversationPath("link")); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteConversation("link"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("want not-a-regular-file refusal, got %v", err)
	}
	if _, err := os.Lstat(st.conversationPath("link")); err != nil {
		t.Fatalf("symlink must be left alone: %v", err)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target must be untouched: %v", err)
	}
}

func TestLoadReturnsCopies(t *testing.T) {
	st, _ := newHistStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadConversation("conv-1")
	if err != nil {
		t.Fatal(err)
	}
	got.Messages[0].Text = "mutated"
	*got.Messages[1].Step.Target = desktop.Point{X: -1, Y: -1}
	again, err := st.LoadConversation("conv-1")
	if err != nil {
		t.Fatal(err)
	}
	if again.Messages[0].Text != "open the calendar" || again.Messages[1].Step.Target.X != 42 {
		t.Fatal("mutating a loaded conversation must not affect later loads")
	}
}

func TestNewXDGStateEnv(t *testing.T) {
	posixOnly(t)
	xdg := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdg)
	st, err := New(Dirs{Config: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(xdg, "fazai", historyDirName)
	if st.HistoryDir() != want {
		t.Fatalf("got %s, want %s", st.HistoryDir(), want)
	}
}

func TestNewStateFallbackHome(t *testing.T) {
	posixOnly(t)
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "not-absolute")
	t.Setenv("HOME", home)
	st, err := New(Dirs{Config: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".local", "state", "fazai", historyDirName)
	if st.HistoryDir() != want {
		t.Fatalf("got %s, want %s", st.HistoryDir(), want)
	}
}
