package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func mustAdd(t *testing.T, n Notes, app, note string) Notes {
	t.Helper()
	out, err := n.Add(app, note)
	if err != nil {
		t.Fatalf("Add(%q, %q): %v", app, note, err)
	}
	return out
}

func TestNotesRoundtrip(t *testing.T) {
	st, _ := newStore(t)
	got, err := st.LoadNotes()
	if err != nil || len(got) != 0 {
		t.Fatalf("missing file = %v, %v", got, err)
	}
	n := mustAdd(t, nil, "Gmail", "Assine como João")
	n = mustAdd(t, n, "Firefox", "Open links in a new tab")
	n = mustAdd(t, n, "gmail", "Never use Reply all")
	if err := st.SaveNotes(n); err != nil {
		t.Fatal(err)
	}
	got, err = st.LoadNotes()
	if err != nil {
		t.Fatal(err)
	}
	want := Notes{
		{App: "Gmail", Notes: []string{"Assine como João", "Never use Reply all"}},
		{App: "Firefox", Notes: []string{"Open links in a new tab"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("loaded %+v, want %+v", got, want)
	}
	assertPrivate(t, st.NotesPath(), filepath.Dir(st.NotesPath()))
	assertNoTemp(t, filepath.Dir(st.NotesPath()))
	if err := st.SaveNotes(nil); err != nil {
		t.Fatal(err)
	}
	if got, err = st.LoadNotes(); err != nil || len(got) != 0 {
		t.Fatalf("emptied notes = %v, %v", got, err)
	}
}

func TestNotesAppNamesMatchExactly(t *testing.T) {
	n := mustAdd(t, nil, "Notepad", "a")
	for _, same := range []string{"notepad.exe", " NOTEPAD ", "Notepad.app"} {
		if got := mustAdd(t, n, same, "b"); len(got) != 1 {
			t.Errorf("%q became another app: %+v", same, got)
		}
	}
	if got := mustAdd(t, n, "Notepad++", "b"); len(got) != 2 {
		t.Errorf("Notepad++ shares Notepad's notes: %+v", got)
	}
}

func TestNotesAddKeepsOriginalAndSkipsDuplicates(t *testing.T) {
	n := mustAdd(t, nil, "Gmail", "a")
	more := mustAdd(t, n, "Gmail", "b")
	if len(n[0].Notes) != 1 || len(more[0].Notes) != 2 {
		t.Fatalf("Add changed its receiver: %+v then %+v", n, more)
	}
	if again := mustAdd(t, more, "Gmail", " b "); !reflect.DeepEqual(again, more) {
		t.Fatalf("a repeated note was added: %+v", again)
	}
}

func TestNotesLimits(t *testing.T) {
	var full Notes
	for i := range MaxNotesPerApp {
		full = mustAdd(t, full, "Gmail", strings.Repeat("x", i+1))
	}
	var apps Notes
	for i := range MaxNoteApps {
		apps = mustAdd(t, apps, strings.Repeat("a", i+1), "n")
	}
	for name, tc := range map[string]struct {
		n         Notes
		app, note string
	}{
		"too many notes": {full, "Gmail", "one more"},
		"too many apps":  {apps, "another", "n"},
		"long note":      {nil, "Gmail", strings.Repeat("é", MaxNoteLen+1)},
		"long app":       {nil, strings.Repeat("a", MaxAppNameLen+1), "n"},
		"empty note":     {nil, "Gmail", "  "},
		"empty app":      {nil, " ", "n"},
		"two lines":      {nil, "Gmail", "a\nb"},
		"control":        {nil, "Gmail", "a\x1b[31m"},
		"bidi override":  {nil, "Gmail", "a\u202eb"},
		"two-line app":   {nil, "Gmail\nFirefox", "n"},
	} {
		if got, err := tc.n.Add(tc.app, tc.note); err == nil {
			t.Errorf("%s: accepted %+v", name, got)
		}
	}
	mustAdd(t, nil, "Gmail", strings.Repeat("é", MaxNoteLen)) // characters, not bytes
}

func TestNotesRemove(t *testing.T) {
	n := mustAdd(t, mustAdd(t, mustAdd(t, nil, "Gmail", "a"), "Gmail", "b"), "Slack", "c")
	got, err := n.Remove("GMAIL", 1)
	if err != nil || !reflect.DeepEqual(got, Notes{{"Gmail", []string{"b"}}, {"Slack", []string{"c"}}}) {
		t.Fatalf("remove one = %+v, %v", got, err)
	}
	if got, err = got.Remove("Gmail", 1); err != nil || len(got) != 1 || got[0].App != "Slack" {
		t.Fatalf("removing the last note left %+v, %v", got, err)
	}
	if got, err = n.Remove("Gmail", 0); err != nil || len(got) != 1 {
		t.Fatalf("remove all = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(n[0].Notes, []string{"a", "b"}) {
		t.Fatalf("Remove changed its receiver: %+v", n)
	}
	for _, tc := range []struct {
		app string
		no  int
	}{{"Teams", 0}, {"Gmail", 3}, {"Gmail", -1}} {
		if _, err := n.Remove(tc.app, tc.no); err == nil {
			t.Errorf("Remove(%q, %d) succeeded", tc.app, tc.no)
		}
	}
}

func TestLoadNotesRejectsBadFiles(t *testing.T) {
	st, _ := newStore(t)
	// Saved once so the file is private to this user; only its content is bad below.
	if err := st.SaveNotes(nil); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"empty":          ``,
		"not an object":  `[]`,
		"malformed":      `{"format":1,`,
		"trailing data":  `{"format":1,"apps":[]} {}`,
		"no format":      `{"apps":[]}`,
		"newer format":   `{"format":2,"apps":[]}`,
		"app twice":      `{"format":1,"apps":[{"app":"A","notes":["x"]},{"app":"a.exe","notes":["y"]}]}`,
		"app, no notes":  `{"format":1,"apps":[{"app":"A","notes":[]}]}`,
		"multiline note": `{"format":1,"apps":[{"app":"A","notes":["x\ny"]}]}`,
	} {
		if err := os.WriteFile(st.NotesPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if n, err := st.LoadNotes(); err == nil {
			t.Errorf("%s: loaded %+v", name, n)
		} else if !strings.Contains(err.Error(), st.NotesPath()) {
			t.Errorf("%s: error doesn't name the file: %v", name, err)
		}
	}
}
