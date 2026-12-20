package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// fakeStore records every write in order. Once held (holdStore), each write announces itself
// on began and waits for a value on gate, so tests decide exactly when the disk answers.
type fakeStore struct {
	mu       sync.Mutex
	convs    map[string]core.Conversation
	settings []core.Settings
	log      []string // finished writes
	hold     bool
	gate     chan struct{}
	began    chan string // held writes that started, in order
	unblock  chan struct{}
	saveErr  error
	setErr   error
	delErr   error
	delKeeps bool // a failing delete leaves the file in place
	loadErr  map[string]error
}

func newFakeStore() *fakeStore {
	return &fakeStore{convs: map[string]core.Conversation{}, gate: make(chan struct{}), began: make(chan string, 64),
		unblock: make(chan struct{}), loadErr: map[string]error{}}
}

// holdStore holds every later write until the test releases it through gate. The cleanup runs
// before the harness's Close (cleanups run last-in first-out), so a failed test never leaves
// Close waiting on the disk.
func (h *harness) holdStore(s *fakeStore) {
	s.mu.Lock()
	s.hold = true
	s.mu.Unlock()
	h.t.Cleanup(func() {
		s.mu.Lock()
		s.hold = false
		s.mu.Unlock()
		close(s.unblock)
	})
}

func (s *fakeStore) write(what string) {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if !hold {
		return
	}
	s.began <- what
	select {
	case <-s.gate:
	case <-s.unblock:
	}
}

func (s *fakeStore) set(fn func(*fakeStore)) {
	s.mu.Lock()
	fn(s)
	s.mu.Unlock()
}

func (s *fakeStore) ListConversations() ([]core.ConversationInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []core.ConversationInfo
	for _, cv := range s.convs {
		out = append(out, core.ConversationInfo{ID: cv.ID, Title: cv.Title, Started: cv.Started, Updated: cv.Updated})
	}
	return out, nil
}

func (s *fakeStore) LoadConversation(id string) (core.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadErr[id]; err != nil {
		return core.Conversation{}, err
	}
	cv, ok := s.convs[id]
	if !ok {
		return core.Conversation{}, fmt.Errorf("load %s: %w", id, fs.ErrNotExist)
	}
	return copyConversation(cv), nil
}

func (s *fakeStore) SaveConversation(cv core.Conversation) error {
	s.write("save:" + cv.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, fmt.Sprintf("save:%s:%d", cv.ID, len(cv.Messages)))
	if s.saveErr != nil {
		return s.saveErr
	}
	s.convs[cv.ID] = copyConversation(cv)
	return nil
}

func (s *fakeStore) DeleteConversation(id string) error {
	s.write("delete:" + id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "delete:"+id)
	if s.delErr != nil && s.delKeeps {
		return s.delErr
	}
	delete(s.convs, id) // a delErr without delKeeps: removed, then the directory sync failed
	return s.delErr
}

func (s *fakeStore) SaveSettings(set core.Settings) error {
	s.write("settings:" + set.Model)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, "settings:"+set.Model)
	if s.setErr != nil {
		return s.setErr
	}
	s.settings = append(s.settings, set)
	return nil
}

func (s *fakeStore) logged() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.log...)
}

func (s *fakeStore) saved(id string) (core.Conversation, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cv, ok := s.convs[id]
	return copyConversation(cv), ok
}

// next returns the next held write that started.
func (s *fakeStore) next(t *testing.T) string {
	t.Helper()
	select {
	case w := <-s.began:
		return w
	case <-time.After(waitFor):
		t.Fatal("no store write started")
	}
	return ""
}

func (s *fakeStore) noWrite(t *testing.T) {
	t.Helper()
	select {
	case w := <-s.began:
		t.Fatalf("unexpected write %q", w)
	case <-time.After(30 * time.Millisecond):
	}
}

func withStore(st Store) option {
	return withDeps(func(d *Dependencies) { d.Store = st })
}

// storedConv builds a saved conversation with one user and one assistant message.
func storedConv(id, title string, at time.Time) core.Conversation {
	return core.Conversation{ID: id, Title: title, Started: at, Updated: at, Messages: []core.Message{
		{Role: core.RoleUser, Text: title, At: at},
		{Role: core.RoleAssistant, Text: "done", At: at},
	}}
}

// realStore is a config.Store in fresh temp dirs.
func realStore(t *testing.T) (*config.Store, config.Dirs) {
	t.Helper()
	dirs := config.Dirs{Config: filepath.Join(t.TempDir(), "cfg"), State: filepath.Join(t.TempDir(), "state")}
	st, err := config.New(dirs)
	if err != nil {
		t.Fatal(err)
	}
	return st, dirs
}

// notices follows a subscription of its own, so the harness's helpers can't consume what a
// test waits for.
type notices struct {
	t  *testing.T
	ch <-chan core.Event
}

func (h *harness) notices() *notices {
	ch, stop := h.c.Subscribe()
	h.t.Cleanup(stop)
	return &notices{t: h.t, ch: ch}
}

func (n *notices) want(substr string) string {
	n.t.Helper()
	timeout := time.After(waitFor)
	for {
		select {
		case e := <-n.ch:
			if e.Kind == core.EvNotice && strings.Contains(e.Text, substr) {
				return e.Text
			}
		case <-timeout:
			n.t.Fatalf("no notice containing %q", substr)
		}
	}
}

func (n *notices) none(d time.Duration) {
	n.t.Helper()
	timeout := time.After(d)
	for {
		select {
		case e := <-n.ch:
			if e.Kind == core.EvNotice {
				n.t.Fatalf("unexpected notice %q", e.Text)
			}
		case <-timeout:
			return
		}
	}
}

func TestPersistRestartRealStore(t *testing.T) {
	st, dirs := realStore(t)
	h := newHarness(t, withStore(st))
	a := h.runTurn(nil, "first question", "first answer")
	h.runTurn(a, "second question", "second answer")
	first := h.c.Status().Conversation
	nextClockTick()
	set := h.c.Settings()
	set.Model = "opus"
	set.HUDEdge = "bottom"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.c.NewConversation()
	h.runTurn(nil, "third question", "third answer")
	second := h.c.Status().Conversation
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A new daemon on the same dirs.
	st2, err := config.New(dirs)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := st2.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Model != "opus" || loaded.HUDEdge != "bottom" {
		t.Fatalf("settings after restart %+v", loaded)
	}
	h2 := newHarness(t, withStore(st2), withSettings(func(s *core.Settings) { *s = loaded }))
	if err := h2.c.LoadErr(); err != nil {
		t.Fatalf("LoadErr: %v", err)
	}
	st0 := h2.c.Status()
	if len(st0.Conversation.Messages) != 0 || st0.Conversation.ID == first.ID || st0.Conversation.ID == second.ID {
		t.Fatalf("restart must start a fresh conversation, got %+v", st0.Conversation)
	}
	list, err := h2.c.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != second.ID || list[1].ID != first.ID {
		t.Fatalf("history after restart %+v", list)
	}
	if list[1].Turns != 2 || list[0].Turns != 1 || list[1].Title != "first question" {
		t.Fatalf("history entries %+v", list)
	}
	got, err := h2.c.LoadConversation(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Messages) != 4 || got.Messages[3].Text != "second answer" || got.Messages[2].Role != core.RoleUser {
		t.Fatalf("loaded %+v, want %+v", got.Messages, first.Messages)
	}
	// Viewing does not switch: the active conversation stays the fresh one, and the next turn
	// starts Claude without the old conversation.
	if h2.c.Status().Conversation.ID != st0.Conversation.ID {
		t.Fatal("LoadConversation switched the active conversation")
	}
	h2.c.Submit("new topic")
	a2 := h2.nextAgent()
	if len(a2.opts.Continuity) != 0 {
		t.Fatalf("a restart must not resume history, got continuity %+v", a2.opts.Continuity)
	}
	ft := h2.nextTurn(a2)
	h2.finish(ft, agent.Result{}, nil)
	h2.untilState(core.StateDone)

	// Deleting reaches the disk.
	if err := h2.c.DeleteConversation(first.ID); err != nil {
		t.Fatal(err)
	}
	if err := h2.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := st2.LoadConversation(first.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("deleted conversation still on disk: %v", err)
	}
	if _, err := st2.LoadConversation(second.ID); err != nil {
		t.Fatalf("kept conversation: %v", err)
	}
	if _, err := st2.LoadConversation(st0.Conversation.ID); err != nil {
		t.Fatalf("conversation of the second run: %v", err)
	}
}

func TestPersistPartialCorruption(t *testing.T) {
	st, dirs := realStore(t)
	now := time.Now().Truncate(time.Second)
	for i, id := range []string{"conv-A", "conv-B"} {
		if err := st.SaveConversation(storedConv(id, "q "+id, now.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	bad := filepath.Join(dirs.State, "history", "conv-C.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, withStore(st))
	if err := h.c.LoadErr(); err == nil || !strings.Contains(err.Error(), "conv-C") {
		t.Fatalf("LoadErr = %v, want the corrupt file named", err)
	}
	list, err := h.c.Conversations()
	if len(list) != 2 || list[0].ID != "conv-B" || list[1].ID != "conv-A" {
		t.Fatalf("valid conversations must still load, newest first: %+v", list)
	}
	if err == nil || !strings.Contains(err.Error(), "conv-C") {
		t.Fatalf("Conversations error = %v, want the unreadable file reported", err)
	}
	ns := h.notices()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.c.Run(ctx) }()
	if text := ns.want("couldn't be read"); !strings.Contains(text, "conv-C") {
		t.Fatalf("notice %q", text)
	}
	// The corrupt file is reported, never rewritten or removed.
	if data, err := os.ReadFile(bad); err != nil || string(data) != "{not json" {
		t.Fatalf("corrupt file changed: %q %v", data, err)
	}
}

func TestPersistSettingsLatestWins(t *testing.T) {
	fst := newFakeStore()
	h := newHarness(t, withStore(fst))
	h.holdStore(fst)
	update := func(model string) {
		t.Helper()
		set := h.c.Settings()
		set.Model = model
		start := time.Now()
		if err := h.c.UpdateSettings(set); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 500*time.Millisecond {
			t.Fatalf("UpdateSettings blocked on the store for %v", d)
		}
		if h.c.Settings().Model != model {
			t.Fatal("settings not applied in memory at once")
		}
	}
	update("a")
	if w := fst.next(t); w != "settings:a" {
		t.Fatalf("first write %q", w)
	}
	update("b") // queued behind a
	update("c") // replaces b
	update("d") // replaces c
	fst.gate <- struct{}{}
	if w := fst.next(t); w != "settings:d" {
		t.Fatalf("second write %q, want only the latest", w)
	}
	fst.gate <- struct{}{}
	fst.noWrite(t)
	eventually(t, "writes", func() bool { return len(fst.logged()) == 2 })
	if got := strings.Join(fst.logged(), ","); got != "settings:a,settings:d" {
		t.Fatalf("writes %s", got)
	}

	// Invalid settings fail synchronously, change nothing and write nothing.
	bad := h.c.Settings()
	bad.HUDEdge = "left"
	if err := h.c.UpdateSettings(bad); err == nil {
		t.Fatal("invalid settings accepted")
	}
	if h.c.Settings().HUDEdge == "left" {
		t.Fatal("invalid settings applied")
	}
	fst.noWrite(t)
}

func TestPersistFailedSaveNotices(t *testing.T) {
	fst := newFakeStore()
	fst.setErr = errors.New("disk full")
	fst.saveErr = errors.New("read-only file system")
	h := newHarness(t, withStore(fst))
	ns := h.notices()
	set := h.c.Settings()
	set.Model = "x"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	if text := ns.want("Couldn't save your settings"); !strings.Contains(text, "disk full") {
		t.Fatalf("notice %q", text)
	}
	if h.c.Settings().Model != "x" {
		t.Fatal("a failed save must keep the settings in memory")
	}
	a := h.runTurn(nil, "q", "r")
	id := h.c.Status().Conversation.ID
	if text := ns.want("Couldn't save this conversation"); !strings.Contains(text, "read-only") {
		t.Fatalf("notice %q", text)
	}
	// The same fault again is shown once, not after every message.
	eventually(t, "the final save attempted", func() bool {
		for _, w := range fst.logged() {
			if w == "save:"+id+":2" {
				return true
			}
		}
		return false
	})
	ns.none(50 * time.Millisecond)

	// A different failure is shown; after a success the same one is shown again.
	fst.set(func(s *fakeStore) { s.saveErr = errors.New("quota exceeded") })
	h.runTurn(a, "q2", "r2")
	ns.want("quota exceeded")
	fst.set(func(s *fakeStore) { s.saveErr = nil })
	h.c.Submit("q3")
	ft := h.nextTurn(a)
	eventually(t, "a successful save", func() bool { cv, ok := fst.saved(id); return ok && len(cv.Messages) == 5 })
	fst.set(func(s *fakeStore) { s.saveErr = errors.New("quota exceeded") })
	h.emit(ft, agent.AssistantText{ID: "m3", Text: "r3"})
	ns.want("quota exceeded")

	// Successful retries of the same writes clear them: Close has nothing to report.
	fst.set(func(s *fakeStore) { s.saveErr, s.setErr = nil, nil })
	h.emit(ft, agent.AssistantText{ID: "m3", Text: "r3, finished"}) // same message, grown
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	eventually(t, "retries", func() bool {
		cv, ok := fst.saved(id)
		fst.mu.Lock()
		n := len(fst.settings)
		fst.mu.Unlock()
		return ok && len(cv.Messages) == 6 && cv.Messages[5].Text == "r3, finished" && n == 1
	})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close after successful retries: %v", err)
	}
}

// TestPersistUnresolvedFailureSurvivesOtherSuccess checks a failed save of one conversation is
// not cleared by later successful writes of another, and Close reports it by id.
func TestPersistUnresolvedFailureSurvivesOtherSuccess(t *testing.T) {
	fst := newFakeStore()
	fst.saveErr = errors.New("read-only file system")
	h := newHarness(t, withStore(fst))
	ns := h.notices()
	h.runTurn(nil, "in A", "reply A")
	idA := h.c.Status().Conversation.ID
	ns.want("Couldn't save this conversation")
	eventually(t, "A's final save attempted", func() bool {
		for _, w := range fst.logged() {
			if w == "save:"+idA+":2" {
				return true
			}
		}
		return false
	})
	fst.set(func(s *fakeStore) { s.saveErr = nil })
	h.c.NewConversation()
	h.runTurn(nil, "in B", "reply B")
	idB := h.c.Status().Conversation.ID
	eventually(t, "B saved", func() bool { cv, ok := fst.saved(idB); return ok && len(cv.Messages) == 2 })
	set := h.c.Settings()
	set.Model = "ok"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	err := h.c.Close()
	if err == nil || !strings.Contains(err.Error(), idA) || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("Close = %v, want A's failed save", err)
	}
	if strings.Contains(err.Error(), idB) {
		t.Fatalf("Close reports B, which saved: %v", err)
	}
	if strings.Count(err.Error(), "read-only") != 1 {
		t.Fatalf("A's failure reported more than once: %v", err)
	}
}

// TestPersistDeleteResolvesFailedSave checks deleting a conversation whose save failed leaves
// nothing to report.
func TestPersistDeleteResolvesFailedSave(t *testing.T) {
	fst := newFakeStore()
	fst.saveErr = errors.New("read-only file system")
	h := newHarness(t, withStore(fst))
	ns := h.notices()
	h.runTurn(nil, "q", "r")
	id := h.c.Status().Conversation.ID
	ns.want("Couldn't save this conversation")
	if err := h.c.DeleteConversation(id); err != nil {
		t.Fatal(err)
	}
	eventually(t, "delete", func() bool {
		l := fst.logged()
		return len(l) > 0 && l[len(l)-1] == "delete:"+id
	})
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// TestPersistReplacementSavedAtOnce checks a resent, grown assistant message replaces the queued
// snapshot right away instead of waiting for the next message or the turn's end.
func TestPersistReplacementSavedAtOnce(t *testing.T) {
	fst := newFakeStore()
	h := newHarness(t, withStore(fst))
	h.holdStore(fst)
	h.c.Submit("q")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	id := h.c.Status().Conversation.ID
	if w := fst.next(t); w != "save:"+id {
		t.Fatalf("write %q", w)
	}
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "a"})
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "ab"}) // replaces the queued snapshot
	fst.gate <- struct{}{}
	if w := fst.next(t); w != "save:"+id {
		t.Fatalf("write %q", w)
	}
	fst.gate <- struct{}{}
	eventually(t, "grown message saved", func() bool {
		cv, ok := fst.saved(id)
		return ok && len(cv.Messages) == 2 && cv.Messages[1].Text == "ab"
	})
	fst.noWrite(t)
	if got := strings.Join(fst.logged(), ","); got != "save:"+id+":1,save:"+id+":2" {
		t.Fatalf("writes %s", got)
	}
	// Still mid-turn: nothing waited for the end.
	if st := h.c.Status().State; st != core.StateThinking {
		t.Fatalf("state %s", st)
	}
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "abc"}) // with nothing queued: saved on its own
	if w := fst.next(t); w != "save:"+id {
		t.Fatalf("write %q", w)
	}
	fst.gate <- struct{}{}
	eventually(t, "regrown message saved", func() bool {
		cv, _ := fst.saved(id)
		return len(cv.Messages) == 2 && cv.Messages[1].Text == "abc"
	})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	fst.noWrite(t) // the turn's end found nothing unsaved
}

// TestPersistHistoryOrderWithFutureTimestamps checks saved timestamps that lie in the future
// keep history sorted when the current conversation is archived and when a failed delete
// restores it.
func TestPersistHistoryOrderWithFutureTimestamps(t *testing.T) {
	now := time.Now()
	fst := newFakeStore()
	fst.convs["conv-future"] = storedConv("conv-future", "future", now.Add(time.Hour))
	fst.convs["conv-old"] = storedConv("conv-old", "old", now.Add(-time.Hour))
	h := newHarness(t, withStore(fst))
	ns := h.notices()
	h.runTurn(nil, "current", "r")
	id := h.c.Status().Conversation.ID
	order := func() string {
		list, err := h.c.Conversations()
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, in := range list {
			ids = append(ids, in.ID)
		}
		return strings.Join(ids, ",")
	}
	want := "conv-future," + id + ",conv-old"
	if got := order(); got != want {
		t.Fatalf("with the current conversation: %s, want %s", got, want)
	}
	eventually(t, "saved", func() bool { cv, ok := fst.saved(id); return ok && len(cv.Messages) == 2 })
	h.c.NewConversation()
	if got := order(); got != want {
		t.Fatalf("after archiving: %s, want %s", got, want)
	}
	fst.set(func(s *fakeStore) { s.delErr, s.delKeeps = errors.New("permission denied"), true })
	if err := h.c.DeleteConversation(id); err != nil {
		t.Fatal(err)
	}
	ns.want("back in history")
	if got := order(); got != want {
		t.Fatalf("after the restore: %s, want %s", got, want)
	}
	fst.set(func(s *fakeStore) { s.delErr = nil })
	if err := h.c.DeleteConversation(id); err != nil { // resolves the failed delete
		t.Fatal(err)
	}
	eventually(t, "deleted", func() bool { _, ok := fst.saved(id); return !ok })
}

func TestPersistOrderedSaveThenDelete(t *testing.T) {
	fst := newFakeStore()
	h := newHarness(t, withStore(fst))
	h.holdStore(fst)
	h.c.Submit("q")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	id := h.c.Status().Conversation.ID
	if w := fst.next(t); w != "save:"+id { // the user's message, held in flight
		t.Fatalf("write %q", w)
	}
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "r"}) // queues the second snapshot
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	// Getters and controller methods never wait for the held write.
	start := time.Now()
	h.c.Status()
	if _, err := h.c.Conversations(); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.LoadConversation(id); err != nil {
		t.Fatal(err)
	}
	if err := h.c.DeleteConversation(id); err != nil {
		t.Fatal(err)
	}
	h.c.Recheck()
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("controller calls blocked on the store for %v", d)
	}
	if list, _ := h.c.Conversations(); len(list) != 0 {
		t.Fatalf("deleted conversation still listed %+v", list)
	}
	fst.gate <- struct{}{} // the in-flight save lands; the queued one was dropped by the delete
	if w := fst.next(t); w != "delete:"+id {
		t.Fatalf("after the save came %q, want the delete", w)
	}
	fst.gate <- struct{}{}
	eventually(t, "delete", func() bool { return len(fst.logged()) == 2 })
	if got := strings.Join(fst.logged(), ","); got != "save:"+id+":1,delete:"+id {
		t.Fatalf("writes %s", got)
	}
	if _, ok := fst.saved(id); ok {
		t.Fatal("deleted conversation resurrected on disk")
	}
	// Nothing later brings it back, not even Close.
	if err := h.c.Close(); err != nil {
		t.Fatal(err)
	}
	fst.noWrite(t)
	if _, ok := fst.saved(id); ok {
		t.Fatal("deleted conversation saved again at Close")
	}
}

// TestPersistDeleteDoesNotOvertakeQueuedSaves checks a save queued for another conversation
// before a delete still lands, in order, and only the deleted id's queued save is dropped.
func TestPersistDeleteDoesNotOvertakeQueuedSaves(t *testing.T) {
	fst := newFakeStore()
	fst.convs["conv-old"] = storedConv("conv-old", "old", time.Now().Add(-time.Hour))
	h := newHarness(t, withStore(fst))
	h.holdStore(fst)
	set := h.c.Settings()
	set.Model = "a"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	if w := fst.next(t); w != "settings:a" {
		t.Fatalf("write %q", w)
	}
	h.c.Submit("q") // save of the active conversation queued behind the settings
	a := h.nextAgent()
	ft := h.nextTurn(a)
	id := h.c.Status().Conversation.ID
	if err := h.c.DeleteConversation("conv-old"); err != nil {
		t.Fatal(err)
	}
	set.Model = "b"
	if err := h.c.UpdateSettings(set); err != nil { // queued after the delete
		t.Fatal(err)
	}
	for _, want := range []string{"save:" + id, "delete:conv-old", "settings:b"} {
		fst.gate <- struct{}{}
		if w := fst.next(t); w != want {
			t.Fatalf("write %q, want %q", w, want)
		}
	}
	fst.gate <- struct{}{}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	eventually(t, "writes", func() bool { return len(fst.logged()) == 4 })
	if got := strings.Join(fst.logged(), ","); got != "settings:a,save:"+id+":1,delete:conv-old,settings:b" {
		t.Fatalf("writes %s", got)
	}
}

func TestPersistArchiveSavedAndDeleted(t *testing.T) {
	fst := newFakeStore()
	h := newHarness(t, withStore(fst))
	h.runTurn(nil, "one", "r1")
	id1 := h.c.Status().Conversation.ID
	nextClockTick()
	h.c.NewConversation()
	a := h.runTurn(nil, "two", "r2")
	id2 := h.c.Status().Conversation.ID
	eventually(t, "both saved", func() bool {
		c1, ok1 := fst.saved(id1)
		c2, ok2 := fst.saved(id2)
		return ok1 && ok2 && len(c1.Messages) == 2 && len(c2.Messages) == 2
	})
	list, _ := h.c.Conversations()
	if len(list) != 2 || list[0].ID != id2 || list[1].ID != id1 || list[0].Turns != 1 {
		t.Fatalf("list %+v", list)
	}
	// History values are copies.
	cv, _ := h.c.LoadConversation(id1)
	cv.Messages[0].Text = "changed"
	if again, _ := h.c.LoadConversation(id1); again.Messages[0].Text != "one" {
		t.Fatal("LoadConversation returned shared memory")
	}
	if err := h.c.DeleteConversation(id1); err != nil {
		t.Fatal(err)
	}
	if err := h.c.DeleteConversation(id1); err == nil {
		t.Fatal("deleting twice succeeded")
	}
	eventually(t, "delete", func() bool { _, ok := fst.saved(id1); return !ok })

	// The current conversation can't be deleted while a turn runs.
	h.c.Submit("three")
	ft := h.nextTurn(a)
	h.untilState(core.StateThinking)
	if err := h.c.DeleteConversation(id2); err == nil {
		t.Fatal("deleting the working conversation succeeded")
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	if err := h.c.DeleteConversation(id2); err != nil {
		t.Fatal(err)
	}
	if h.c.Status().Conversation.ID == id2 {
		t.Fatal("deleting the current conversation must start a fresh one")
	}
	eventually(t, "current deleted", func() bool { _, ok := fst.saved(id2); return !ok })
	if list, _ := h.c.Conversations(); len(list) != 0 {
		t.Fatalf("list %+v", list)
	}
}

func TestPersistFailedDeleteConsistency(t *testing.T) {
	now := time.Now()
	t.Run("still on disk comes back", func(t *testing.T) {
		fst := newFakeStore()
		fst.convs["conv-old"] = storedConv("conv-old", "old", now.Add(-time.Hour))
		fst.convs["conv-mid"] = storedConv("conv-mid", "mid", now.Add(-time.Minute))
		fst.convs["conv-new"] = storedConv("conv-new", "new", now)
		fst.delErr = errors.New("permission denied")
		fst.delKeeps = true
		h := newHarness(t, withStore(fst))
		ns := h.notices()
		if err := h.c.DeleteConversation("conv-mid"); err != nil {
			t.Fatal(err)
		}
		if text := ns.want("back in history"); !strings.Contains(text, "permission denied") {
			t.Fatalf("notice %q", text)
		}
		list, _ := h.c.Conversations()
		if len(list) != 3 || list[0].ID != "conv-new" || list[1].ID != "conv-mid" || list[2].ID != "conv-old" {
			t.Fatalf("restored list %+v", list)
		}
		// A later delete may retry.
		fst.set(func(s *fakeStore) { s.delErr = nil })
		if err := h.c.DeleteConversation("conv-mid"); err != nil {
			t.Fatal(err)
		}
		eventually(t, "retry", func() bool { _, ok := fst.saved("conv-mid"); return !ok })
		ns.none(30 * time.Millisecond)
	})
	t.Run("removed then sync failed stays gone", func(t *testing.T) {
		fst := newFakeStore()
		fst.convs["conv-old"] = storedConv("conv-old", "old", now)
		fst.delErr = errors.New("sync failed")
		h := newHarness(t, withStore(fst))
		ns := h.notices()
		if err := h.c.DeleteConversation("conv-old"); err != nil {
			t.Fatal(err)
		}
		if text := ns.want("couldn't confirm"); !strings.Contains(text, "sync failed") {
			t.Fatalf("notice %q", text)
		}
		if list, _ := h.c.Conversations(); len(list) != 0 {
			t.Fatalf("list %+v", list)
		}
		// Nothing retries it, but the removal may not survive a crash: Close says so.
		if err := h.c.Close(); err == nil || !strings.Contains(err.Error(), "conv-old") || !strings.Contains(err.Error(), "couldn't confirm") {
			t.Fatalf("Close = %v, want the unconfirmed delete", err)
		}
	})
	t.Run("unreadable is not restored", func(t *testing.T) {
		fst := newFakeStore()
		fst.convs["conv-old"] = storedConv("conv-old", "old", now)
		fst.delErr = errors.New("permission denied")
		fst.delKeeps = true
		h := newHarness(t, withStore(fst))
		ns := h.notices()
		fst.set(func(s *fakeStore) { s.loadErr["conv-old"] = errors.New("corrupt") })
		if err := h.c.DeleteConversation("conv-old"); err != nil {
			t.Fatal(err)
		}
		ns.want("can't read it back")
		if list, _ := h.c.Conversations(); len(list) != 0 {
			t.Fatalf("list %+v", list)
		}
		if err := h.c.Close(); err == nil || !strings.Contains(err.Error(), "conv-old") {
			t.Fatalf("Close = %v, want the unresolved delete", err)
		}
	})
	t.Run("real store refuses a directory", func(t *testing.T) {
		st, dirs := realStore(t)
		if err := st.SaveConversation(storedConv("conv-ok", "ok", now)); err != nil {
			t.Fatal(err)
		}
		h := newHarness(t, withStore(st))
		ns := h.notices()
		// Something replaced the file with a directory: config refuses to delete it, and it
		// can't be read back either.
		path := filepath.Join(dirs.State, "history", "conv-ok.json")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := h.c.DeleteConversation("conv-ok"); err != nil {
			t.Fatal(err)
		}
		ns.want("can't read it back")
		if err := h.c.Close(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("Close = %v, want the unresolved delete", err)
		}
	})
}

func TestPersistCloseFlushes(t *testing.T) {
	fst := newFakeStore()
	h := newHarness(t, withStore(fst))
	_, ft := h.startTurn("long task")
	id := h.c.Status().Conversation.ID
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "working on it"})
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cv, ok := fst.saved(id)
	if !ok || len(cv.Messages) != 2 || cv.Messages[1].Text != "working on it" {
		t.Fatalf("Close must flush the active conversation, got %+v", cv)
	}
	// Nothing is written after Close.
	n := len(fst.logged())
	if err := h.c.UpdateSettings(core.DefaultSettings()); !errors.Is(err, ErrClosed) {
		t.Fatalf("UpdateSettings after Close: %v", err)
	}
	if err := h.c.DeleteConversation(id); !errors.Is(err, ErrClosed) {
		t.Fatalf("DeleteConversation after Close: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	if len(fst.logged()) != n {
		t.Fatal("write after Close")
	}
}

func TestPersistCloseReportsFailures(t *testing.T) {
	t.Run("failed write", func(t *testing.T) {
		fst := newFakeStore()
		h := newHarness(t, withStore(fst))
		h.holdStore(fst)
		h.c.Submit("q")
		a := h.nextAgent()
		ft := h.nextTurn(a)
		id := h.c.Status().Conversation.ID
		if w := fst.next(t); w != "save:"+id {
			t.Fatalf("write %q", w)
		}
		h.emit(ft, agent.AssistantText{ID: "m1", Text: "partial"})
		fst.set(func(s *fakeStore) { s.saveErr = errors.New("disk gone") })
		errc := make(chan error, 1)
		go func() { errc <- h.c.Close() }()
		// Close published its cancel under the same lock that marks it closed, so both held
		// writes now fail after Close began.
		h.untilState(core.StateIdle)
		fst.gate <- struct{}{}
		if w := fst.next(t); w != "save:"+id {
			t.Fatalf("write %q", w)
		}
		fst.gate <- struct{}{}
		select {
		case err := <-errc:
			if err == nil || !strings.Contains(err.Error(), "disk gone") {
				t.Fatalf("Close = %v, want the failed save", err)
			}
		case <-time.After(waitFor):
			t.Fatal("Close did not return")
		}
	})
	t.Run("blocked write", func(t *testing.T) {
		fst := newFakeStore()
		h := newHarness(t, withStore(fst), withDeps(func(d *Dependencies) { d.Timing.CloseTimeout = 100 * time.Millisecond }))
		h.holdStore(fst)
		set := h.c.Settings()
		set.Model = "slow"
		if err := h.c.UpdateSettings(set); err != nil {
			t.Fatal(err)
		}
		fst.next(t)
		start := time.Now()
		err := h.c.Close()
		if err == nil || !strings.Contains(err.Error(), "did not finish") {
			t.Fatalf("Close = %v, want unfinished writes reported", err)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("Close took %v", d)
		}
	})
}

func TestPersistNoStoreStaysInMemory(t *testing.T) {
	h := newHarness(t)
	h.runTurn(nil, "q", "r")
	set := h.c.Settings()
	set.Model = "m"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.c.NewConversation()
	if list, err := h.c.Conversations(); err != nil || len(list) != 1 {
		t.Fatalf("list %+v %v", list, err)
	}
	if h.c.LoadErr() != nil {
		t.Fatal("LoadErr without a store")
	}
}

// TestPersistNoImagesOrRawPayloads checks that only text and step summaries are saved, even
// when a tool returns an image.
func TestPersistNoImagesOrRawPayloads(t *testing.T) {
	const blob = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAAB"
	st, dirs := realStore(t)
	h := newHarness(t, withStore(st))
	h.tools.setResult("screenshot", &mcp.CallResult{Content: []mcp.Content{{Type: "image", Data: blob, MimeType: "image/png"}}})
	a, ft := h.startTurn("look")
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != nil || r.res.IsError {
		t.Fatalf("screenshot %+v", r)
	}
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "seen"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	if err := h.c.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(dirs.State, "history"))
	if err != nil || len(files) != 1 {
		t.Fatalf("history files %v %v", files, err)
	}
	data, err := os.ReadFile(filepath.Join(dirs.State, "history", files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{blob, "image/png", "mimeType", `"data"`, a.opts.SessionCapability} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("history file contains %q:\n%s", bad, data)
		}
	}
	if !strings.Contains(string(data), "Doing screenshot") || !strings.Contains(string(data), "seen") {
		t.Fatalf("history file lacks the text and step summary:\n%s", data)
	}
}

// TestCloseReportsShutdownCleanup checks a cleanup problem after Close began, which no notice
// can show, is in Close's error.
func TestCloseReportsShutdownCleanup(t *testing.T) {
	h := newHarness(t)
	h.agentHook = func(a *fakeAgent) { a.closeErr = errBoom }
	h.runTurn(nil, "q", "r")
	err := h.c.Close()
	if err == nil || !strings.Contains(err.Error(), "Claude didn't shut down cleanly") {
		t.Fatalf("Close = %v, want the Claude shutdown problem", err)
	}
	if strings.Count(err.Error(), "Claude didn't shut down cleanly") != 1 {
		t.Fatalf("reported more than once: %v", err)
	}
}

// TestCloseRetriesStandingRelease checks Close gives a failed ReleaseAll one more try and
// reports it, once, only if that fails too.
func TestCloseRetriesStandingRelease(t *testing.T) {
	failRelease := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t)
		h.input.setErr(errBoom)
		a, _ := h.startTurn("one")
		if r := h.result(h.call(a, "r1", "click")); r.res.IsError {
			t.Fatalf("click %+v", r)
		}
		h.c.Cancel()
		h.untilHealth(func(hl core.Health) bool { return hl.Input != "" })
		// The health event comes just before the batch is marked done; Close retries only a
		// release that is no longer pending.
		eventually(t, "release batch done", func() bool {
			h.c.mu.Lock()
			defer h.c.mu.Unlock()
			return !h.c.releasePendingLocked()
		})
		return h
	}
	t.Run("retry succeeds", func(t *testing.T) {
		h := failRelease(t)
		n := h.input.count()
		h.input.setErr(nil)
		if err := h.c.Close(); err != nil {
			t.Fatalf("Close = %v, want nil after a successful retry", err)
		}
		if h.input.count() != n+1 {
			t.Fatalf("ReleaseAll calls %d, want %d", h.input.count(), n+1)
		}
	})
	t.Run("retry fails", func(t *testing.T) {
		h := failRelease(t)
		n := h.input.count()
		err := h.c.Close()
		if err == nil || strings.Count(err.Error(), "Couldn't release keys or buttons") != 1 {
			t.Fatalf("Close = %v, want the release failure once", err)
		}
		if h.input.count() != n+1 {
			t.Fatalf("ReleaseAll calls %d, want %d", h.input.count(), n+1)
		}
	})
}
