package main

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
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

// m3Env points the XDG config and state dirs (and, on Windows, every per-user folder) at fresh
// temp dirs, so a production core reads and writes only there, never the user's real settings,
// history or agent session dirs.
func m3Env(t *testing.T) (cfg, state string) {
	t.Helper()
	isolateProfile(t)
	cfg, state = t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("XDG_STATE_HOME", state)
	return cfg, state
}

func savedConv(id, title string, at time.Time) core.Conversation {
	return core.Conversation{ID: id, Title: title, Started: at, Updated: at, Messages: []core.Message{
		{Role: core.RoleUser, Text: title, At: at},
		{Role: core.RoleAssistant, Text: "done", At: at},
	}}
}

// The production core reads history and settings from the XDG dirs and writes them back: a
// second core on the same dirs sees the change. Run is never called, so no real probe runs.
func TestNewCoreLoadsAndPersistsHistoryAndSettings(t *testing.T) {
	m3Env(t)
	st, err := config.New(config.Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(savedConv("conv-seed", "earlier", time.Now().Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}

	c, err := newCore(context.Background(), core.NopOverlay{}, daemonOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctl := c.Controller()
	list, err := ctl.Conversations()
	if err != nil || len(list) != 1 || list[0].ID != "conv-seed" || list[0].Turns != 1 {
		t.Fatalf("history at startup %+v %v", list, err)
	}
	if cur := ctl.Status().Conversation; cur.ID == "conv-seed" || len(cur.Messages) != 0 {
		t.Fatalf("a restart must start a fresh conversation, got %+v", cur)
	}
	set := ctl.Settings()
	set.Model = "opus"
	set.HUDEdge = "bottom"
	if err := ctl.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	if err := ctl.DeleteConversation("conv-seed"); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	c2, err := newCore(context.Background(), core.NopOverlay{}, daemonOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if got := c2.Controller().Settings(); got.Model != "opus" || got.HUDEdge != "bottom" {
		t.Fatalf("settings after restart %+v", got)
	}
	if list, err := c2.Controller().Conversations(); err != nil || len(list) != 0 {
		t.Fatalf("history after restart %+v %v", list, err)
	}
	if _, err := st.LoadConversation("conv-seed"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("deleted conversation still on disk: %v", err)
	}
}

// An unreadable history file is left alone and reported; the rest still loads.
func TestNewCoreReportsUnreadableHistory(t *testing.T) {
	_, state := m3Env(t)
	st, err := config.New(config.Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(savedConv("conv-good", "fine", time.Now())); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(state, "fazai", "history", "conv-bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := newCore(context.Background(), core.NopOverlay{}, daemonOptions{})
	if err != nil {
		t.Fatalf("a corrupt history file must not stop the daemon: %v", err)
	}
	defer c.Close()
	list, err := c.Controller().Conversations()
	if len(list) != 1 || list[0].ID != "conv-good" {
		t.Fatalf("valid history must still load: %+v", list)
	}
	if err == nil || !strings.Contains(err.Error(), "conv-bad") {
		t.Fatalf("Conversations error = %v, want the unreadable file named", err)
	}
	if lerr := c.(*daemonCore).ctl.LoadErr(); lerr == nil {
		t.Fatal("LoadErr is nil")
	}
	if data, err := os.ReadFile(bad); err != nil || string(data) != "{" {
		t.Fatalf("the corrupt file changed: %q %v", data, err)
	}
}

// The daemon probe set is doctor's without takeover: the watcher reports that live.
func TestDaemonCheckerHasNoTakeoverProbe(t *testing.T) {
	covered := map[health.Check]bool{}
	for _, p := range daemonChecker(core.AgentClaude).Probes {
		for _, c := range p.Checks {
			covered[c] = true
		}
	}
	for _, c := range []health.Check{health.Claude, health.Hex, health.Input, health.Capture, health.A11y} {
		if !covered[c] {
			t.Errorf("the daemon doesn't probe %s", c)
		}
	}
	if covered[health.Takeover] {
		t.Error("the daemon probes takeover; its own watcher reports it live")
	}
	if covered[health.Browser] {
		t.Error("the daemon probes browser; its own bridge reports it live")
	}
}

// The daemon's production checker selects the agent probe anew from the kind every run. An empty
// PATH makes each CLI fail before it can start, so the probe's own label identifies the dispatch.
func TestDaemonCheckerUsesSelectedAgentProbe(t *testing.T) {
	// No install under the real profile (Windows per-user folders) may answer for the CLI either.
	isolateProfile(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // the per-user install folders must be empty too
	openCode := "OpenCode isn't installed"
	if agent.OpenCodeUnsupported() != nil {
		openCode = "OpenCode isn't supported on macOS"
	}
	for _, tc := range []struct {
		kind    core.AgentKind
		label   string
		summary string
	}{
		{core.AgentClaude, "Claude Code", "Claude Code isn't installed"},
		{core.AgentCodex, "Codex CLI", "Codex CLI isn't installed"},
		{core.AgentOpenCode, "OpenCode", openCode},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			var agents []health.Probe
			for _, p := range daemonChecker(tc.kind).Probes {
				if len(p.Checks) == 1 && p.Checks[0] == health.Claude {
					agents = append(agents, p)
				}
			}
			if len(agents) != 1 {
				t.Fatalf("daemon checker has %d selected-agent probes, want 1", len(agents))
			}
			rep := (&health.Checker{Probes: agents}).Run(context.Background())
			r, ok := rep.Result(health.Claude)
			if !ok || r.Title() != tc.label || r.Status != health.Failed || r.Summary != tc.summary {
				t.Fatalf("selected-agent result %+v (ok %v), want %s failing as %q", r, ok, tc.label, tc.summary)
			}
		})
	}
}

// A conversation asked over IPC reaches the history dir, and the next core lists it.
func TestBuildCoreHistoryRestartThroughIPC(t *testing.T) {
	// Fresh children of the temp dir, not the temp dir itself: the store creates them private to
	// this user, as it does its default dirs. An existing t.TempDir keeps the inherited ACL of the
	// system temp folder on Windows, which the store rightly refuses.
	root := t.TempDir()
	dirs := config.Dirs{Config: filepath.Join(root, "config"), State: filepath.Join(root, "state")}
	withStore := func(d *coreDeps, _ string) {
		st, err := config.New(dirs)
		if err != nil {
			t.Fatal(err)
		}
		d.Store = st
	}
	h := newHarness(t, harnessOpts{script: replyScript("hi there"), mod: withStore})
	col := h.subscribe()
	h.ask("hello")
	col.untilState(core.StateDone)
	id := h.ctl.Status().Conversation.ID
	h.closeNow()

	st, err := config.New(dirs)
	if err != nil {
		t.Fatal(err)
	}
	wantPrivateDir(t, dirs.State)
	wantPrivateDir(t, st.HistoryDir())
	cv, err := st.LoadConversation(id)
	if err != nil {
		t.Fatalf("conversation not saved: %v", err)
	}
	if len(cv.Messages) != 2 || cv.Messages[0].Text != "hello" || cv.Messages[1].Text != "hi there" {
		t.Fatalf("saved %+v", cv.Messages)
	}

	h2 := newHarness(t, harnessOpts{script: replyScript("again"), mod: withStore})
	list, err := h2.ctl.Conversations()
	if err != nil || len(list) != 1 || list[0].ID != id || list[0].Title != "hello" || list[0].Turns != 1 {
		t.Fatalf("history in the next core %+v %v", list, err)
	}
	if h2.ctl.Status().Conversation.ID == id {
		t.Fatal("the next core resumed the old conversation")
	}
}

// fakeProbes answers the daemon's health probe with whatever report the test set last.
type fakeProbes struct {
	mu   sync.Mutex
	rep  health.Report
	runs int
}

func (f *fakeProbes) set(rep health.Report) {
	f.mu.Lock()
	f.rep = rep
	f.mu.Unlock()
}

func (f *fakeProbes) run(context.Context, core.AgentKind) health.Report {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	return f.rep
}

func (f *fakeProbes) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs
}

// Run starts the injected probes once, Recheck runs them again, and the live watcher keeps
// owning Takeover whatever a probe says.
func TestBuildCoreHealthProbesAndLiveWatcher(t *testing.T) {
	probes := &fakeProbes{}
	probes.set(health.Report{Results: []health.Result{
		{Check: health.Claude, Required: true, Status: health.Failed, Summary: "Claude Code isn't logged in", Fix: "Run claude and log in"},
		{Check: health.Takeover, Required: true, Status: health.Failed, Summary: "not in the input group"},
		{Check: health.Capture, Required: true, Status: health.OK, Summary: "ok"},
	}})
	broken := make(chan struct{})
	h := newHarness(t, harnessOpts{script: replyScript("ok"), mod: func(d *coreDeps, _ string) {
		d.CheckHealth = probes.run
		// Healthy until broken closes, then a lasting fault.
		d.Watcher.(*fakeWatcher).behave = func(_ int, ctx context.Context, report func(takeover.Health)) error {
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-broken:
					report(takeover.Health{Fault: "the keyboard watcher stopped"})
				default:
					report(takeover.Health{Alive: true, Keyboard: true, Pointer: true})
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-tick.C:
				}
			}
		}
	}})
	h.waitFor("first probe", func() bool { return h.ctl.Status().Health.Claude != "" })
	hl := h.ctl.Status().Health
	if hl.Claude != "Claude Code isn't logged in. Run claude and log in" {
		t.Fatalf("Claude health %q", hl.Claude)
	}
	if hl.Takeover != "" {
		t.Fatalf("a probe overrode the healthy live watcher: %q", hl.Takeover)
	}

	probes.set(health.Report{Results: []health.Result{{Check: health.Claude, Required: true, Status: health.OK, Summary: "ok"}}})
	before := probes.count()
	col := h.subscribe()
	h.ctl.Recheck()
	ev := col.until("health after Recheck", func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Claude == "" })
	if probes.count() <= before {
		t.Fatal("Recheck did not run the probes")
	}
	if ev.Health.Takeover != "" {
		t.Fatalf("takeover %q", ev.Health.Takeover)
	}

	// The live watcher fails: its fault shows, and a later probe that found the input group
	// fine doesn't clear it.
	probes.set(health.Report{Results: []health.Result{
		{Check: health.Claude, Required: true, Status: health.OK, Summary: "ok"},
		{Check: health.Takeover, Required: true, Status: health.OK, Summary: "ok"},
	}})
	close(broken)
	col.until("watcher fault", func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Takeover != "" })
	n := probes.count()
	h.ctl.Recheck()
	ev = col.untilKind(core.EvHealth) // the unchanged fault publishes nothing, so this is the probe's
	if probes.count() <= n {
		t.Fatal("the second Recheck did not run the probes")
	}
	if !strings.Contains(ev.Health.Takeover, "keyboard watcher stopped") {
		t.Fatalf("takeover after a probe %q", ev.Health.Takeover)
	}
}

// failingStore refuses every write.
type failingStore struct{}

func (failingStore) ListConversations() ([]core.ConversationInfo, error) { return nil, nil }
func (failingStore) LoadConversation(id string) (core.Conversation, error) {
	return core.Conversation{}, fmt.Errorf("%s: %w", id, fs.ErrNotExist)
}
func (failingStore) SaveConversation(core.Conversation) error { return errors.New("disk is full") }
func (failingStore) DeleteConversation(string) error          { return errors.New("disk is full") }
func (failingStore) SaveSettings(core.Settings) error         { return errors.New("disk is full") }

// A settings save that failed and was never retried is in the core's Close error.
func TestCoreCloseReportsFailedSettingsSave(t *testing.T) {
	d := coreDeps{
		Settings: core.DefaultSettings(), Screen: &fakedesk.Screen{}, Input: &fakedesk.Input{},
		Windows: fakedesk.NewWindows(), Voice: (&fakeVoice{}).start,
		NewAgent: (&fakeClaude{}).New, Watcher: newFakeWatcher(), Store: failingStore{},
	}
	c, err := buildCore(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	set := c.Controller().Settings()
	set.Model = "opus"
	if err := c.Controller().UpdateSettings(set); err != nil {
		t.Fatalf("UpdateSettings must not wait for the disk: %v", err)
	}
	if c.Controller().Settings().Model != "opus" {
		t.Fatal("settings not applied in memory")
	}
	err = c.Close()
	if err == nil || !strings.Contains(err.Error(), "Couldn't save your settings") || !strings.Contains(err.Error(), "disk is full") {
		t.Fatalf("Close = %v, want the failed settings save", err)
	}
}
