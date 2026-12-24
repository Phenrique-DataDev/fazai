package orchestrator

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

type fakeMemory struct {
	mu       sync.Mutex
	notes    config.Notes
	routines config.Routines
	loadErr  error
}

func (m *fakeMemory) LoadRoutines() (config.Routines, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.routines, m.loadErr
}

func (m *fakeMemory) SaveRoutines(rs config.Routines) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.routines = rs
	return nil
}

func (m *fakeMemory) LoadNotes() (config.Notes, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.notes, m.loadErr
}

func (m *fakeMemory) SaveNotes(n config.Notes) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notes = n
	return nil
}

func (m *fakeMemory) setErr(err error) {
	m.mu.Lock()
	m.loadErr = err
	m.mu.Unlock()
}

func withMemory(m Memory) option { return withDeps(func(d *Dependencies) { d.Memory = m }) }

func addNote(app, note string) func(config.Notes) (config.Notes, error) {
	return func(n config.Notes) (config.Notes, error) { return n.Add(app, note) }
}

func TestNotesReachTheAgentButNotTheHistory(t *testing.T) {
	h := newHarness(t, withMemory(&fakeMemory{}))
	a := h.runTurn(nil, "first", "ok") // no notes: the agent gets the request and nothing else

	if _, err := h.c.UpdateNotes(addNote("Gmail", "Sign as Ana")); err != nil {
		t.Fatal(err)
	}
	// Same process: a note added between turns applies without restarting it.
	h.c.Submit("reply to the last message")
	ft := h.nextTurn(a)
	if !strings.HasPrefix(ft.text, "reply to the last message\n\n") || !strings.HasSuffix(ft.text, "\nGmail:\n- Sign as Ana") {
		t.Fatalf("agent got %q", ft.text)
	}
	h.finish(ft, agent.Result{}, nil)
	for _, e := range h.untilState(core.StateDone) {
		if e.Kind == core.EvUserMessage && e.Text != "reply to the last message" {
			t.Fatalf("the user message shows %q", e.Text)
		}
	}
	for _, m := range h.c.Status().Conversation.Messages {
		if strings.Contains(m.Text, "Sign as Ana") {
			t.Fatalf("the history holds the note: %q", m.Text)
		}
	}
}

func TestNotesFollowAResume(t *testing.T) {
	h := newHarness(t, withMemory(&fakeMemory{notes: config.Notes{{App: "Gmail", Notes: []string{"Sign as Ana"}}}}))
	h.c.Submit("reply")
	a := h.nextAgent()
	h.nextTurn(a)
	h.c.HandleTakeover(takeover.Event{})
	h.untilState(core.StatePaused)
	h.c.Resume()
	ft := h.nextTurn(a)
	if !strings.HasPrefix(ft.text, followUpPrefix+"reply") || strings.Count(ft.text, "Sign as Ana") != 1 {
		t.Fatalf("follow-up %q", ft.text)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestUnreadableNotesDoNotStopTheTurn(t *testing.T) {
	m := &fakeMemory{}
	h := newHarness(t, withMemory(m))
	m.setErr(errors.New("app-notes.json: bad"))
	h.c.Submit("go")
	ft := h.nextTurn(h.nextAgent())
	if ft.text != "go" {
		t.Fatalf("agent got %q", ft.text)
	}
	h.finish(ft, agent.Result{}, nil)
	told := false
	for _, e := range h.untilState(core.StateDone) {
		told = told || e.Kind == core.EvNotice && strings.Contains(e.Text, "app-notes.json: bad")
	}
	if !told {
		t.Fatal("the user wasn't told the notes were skipped")
	}
	// A file that can't be read is never written over.
	if _, err := h.c.UpdateNotes(addNote("Gmail", "x")); err == nil || len(m.notes) != 0 {
		t.Fatalf("update over an unreadable file: %v, notes %v", err, m.notes)
	}
}

func TestNotesUpdatesDoNotLoseEachOther(t *testing.T) {
	m := &fakeMemory{}
	h := newHarness(t, withMemory(m))
	var wg sync.WaitGroup
	for _, app := range []string{"a", "b", "c", "d", "e", "f"} {
		wg.Go(func() {
			if _, err := h.c.UpdateNotes(addNote(app, "n")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n, _ := h.c.Notes(); len(n) != 6 {
		t.Fatalf("%d of 6 updates survived", len(n))
	}
}

func TestNoMemory(t *testing.T) {
	h := newHarness(t)
	if _, err := h.c.UpdateNotes(addNote("a", "b")); err == nil {
		t.Fatal("notes accepted with nowhere to keep them")
	}
}
