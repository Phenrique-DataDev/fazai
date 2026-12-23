//go:build linux

package ui

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// settingsTestCtl counts host reads of the current settings and can refuse writes without
// storing them. The embedded fake owns the memory image but publishes on its own bus, so a
// successful update is republished on the test bus the app subscribes to; store writes silently.
type settingsTestCtl struct {
	*testController

	reads atomic.Int64

	mu        sync.Mutex
	updateErr error
}

func (c *settingsTestCtl) Settings() core.Settings {
	c.reads.Add(1)
	return c.testController.Settings()
}

func (c *settingsTestCtl) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	err := c.updateErr
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if err := c.testController.Controller.UpdateSettings(s); err != nil {
		return err
	}
	c.Publish(core.Event{Kind: core.EvSettings})
	return nil
}

func (c *settingsTestCtl) failUpdates(err error) {
	c.mu.Lock()
	c.updateErr = err
	c.mu.Unlock()
}

func (c *settingsTestCtl) settingsReads() int64 { return c.reads.Load() }

func (c *settingsTestCtl) store(t *testing.T, s core.Settings) {
	t.Helper()
	if err := c.testController.Controller.UpdateSettings(s); err != nil {
		t.Fatalf("store settings: %v", err)
	}
}

func startSettingsRig(t *testing.T, st core.Status) (*windowRig, *settingsTestCtl, func() error) {
	t.Helper()
	r := newWindowRig(t, st)
	ctl := &settingsTestCtl{testController: r.ctl}
	ctl.store(t, r.ctl.Status().Settings)
	stop := startTestApp(t, r.app, ctl, false)
	r.loop.waitActivated(t)
	r.loop.flush(t)
	return r, ctl, stop
}

func updateSettings(t *testing.T, ctl *settingsTestCtl, s core.Settings) {
	t.Helper()
	if err := ctl.UpdateSettings(s); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
}

func publishActiveTurn(r *windowRig) {
	step := &core.Step{ID: "step-1", Tool: "screenshot", Title: "Looking", Status: core.StepRunning}
	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateThinking})
	r.ctl.Publish(core.Event{Kind: core.EvUserMessage, Conversation: "c1", Turn: 1, Text: "open the docs"})
	r.ctl.Publish(core.Event{Kind: core.EvStepStarted, Conversation: "c1", Turn: 1, Step: step})
}

// waitSettingsFlush waits for count EvSettings reads since beforeReads, then for the fake
// main loop to pass the end of their dispatcher batches. The final refresh count proves the
// HUD paint came from the real coalesced flush rather than from a test-side barrier event.
func waitSettingsFlush(t *testing.T, r *windowRig, ctl *settingsTestCtl, beforeReads int64, count int64, beforeRefreshes int) {
	t.Helper()
	waitCondition(t, 2*time.Second, func() bool {
		return ctl.settingsReads()-beforeReads >= count
	})
	r.loop.flush(t)
	_, refreshes, _, _, _ := r.loop.currentHUD().snapshot()
	if refreshes <= beforeRefreshes {
		t.Fatalf("EvSettings refreshes = %d, want more than %d", refreshes, beforeRefreshes)
	}
}

func anySettingsChange(c settingsChange) bool {
	return c.edgeChanged || c.overlayChanged || c.yoloChanged
}

func recordedKinds(w *recWindow) []core.EventKind {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]core.EventKind, 0, len(w.events))
	for _, ev := range w.events {
		out = append(out, ev.Kind)
	}
	return out
}

func TestSettingsSyncReportsOnlyEffectiveChanges(t *testing.T) {
	seed := core.DefaultSettings()
	seed.HUDEdge = ""
	tracker := seedSettingsSync(seed)

	// An explicit default edge is the same effective edge as the unset seed.
	if got := tracker.apply(core.DefaultSettings()); anySettingsChange(got) {
		t.Fatalf("effective seed apply = %+v, want no changes", got)
	}

	changed := core.DefaultSettings()
	changed.HUDEdge = "bottom"
	changed.ShowOverlay = false
	changed.Approvals = core.ApproveYolo
	first := tracker.apply(changed)
	if !first.edgeChanged || first.edge != "bottom" || !first.overlayChanged || first.overlay || !first.yoloChanged || !first.yolo {
		t.Fatalf("first change = %+v, want bottom edge, overlay off and Yolo on", first)
	}
	if got := tracker.apply(changed); anySettingsChange(got) {
		t.Fatalf("duplicate apply = %+v, want no changes", got)
	}

	unrelated := changed
	unrelated.Model = "claude-sonnet-4-7"
	unrelated.Effort = "high"
	unrelated.Language = "en-US"
	if got := tracker.apply(unrelated); anySettingsChange(got) {
		t.Fatalf("unrelated apply = %+v, want no host-visible changes", got)
	}
}

func TestAppSeedsYoloFromStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   core.State
		visible bool
	}{
		{name: "idle", state: core.StateIdle, visible: false},
		{name: "active", state: core.StateThinking, visible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := idleStatus()
			st.State = tc.state
			st.Settings.Approvals = core.ApproveYolo
			r, _, stop := startSettingsRig(t, st)

			v, refreshes, _, _, _ := r.loop.currentHUD().snapshot()
			if refreshes == 0 {
				t.Fatal("seeded HUD view was never flushed")
			}
			if !v.Yolo {
				t.Fatal("seeded HUD view has Yolo off, want on")
			}
			if v.Visible != tc.visible {
				t.Fatalf("seeded HUD visibility = %v, want %v", v.Visible, tc.visible)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestAppEvSettingsUpdatesYoloIdleAndActive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state core.State
		turn  bool
	}{
		{name: "idle", state: core.StateIdle},
		{name: "active", state: core.StateThinking, turn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := idleStatus()
			st.State = tc.state
			r, ctl, stop := startSettingsRig(t, st)
			h := r.loop.currentHUD()

			if tc.turn {
				publishActiveTurn(r)
				r.sync(t, "active-before-settings")
			}
			before, refreshes, _, _, _ := h.snapshot()

			on := core.DefaultSettings()
			on.Approvals = core.ApproveYolo
			reads := ctl.settingsReads()
			updateSettings(t, ctl, on)
			waitSettingsFlush(t, r, ctl, reads, 1, refreshes)

			after, _, _, _, _ := h.snapshot()
			if !after.Yolo {
				t.Fatal("HUD view after external Yolo on has Yolo off")
			}
			if after.Visible != before.Visible || after.State != before.State || after.UserMessage != before.UserMessage || after.StepCount != before.StepCount {
				t.Fatalf("settings changed the turn: before %+v, after %+v", before, after)
			}
			if got := ctl.settingsReads(); got != reads+1 {
				t.Fatalf("Settings reads for one EvSettings = %d, want %d", got, reads+1)
			}

			off := core.DefaultSettings()
			reads = ctl.settingsReads()
			_, refreshes, _, _, _ = h.snapshot()
			updateSettings(t, ctl, off)
			waitSettingsFlush(t, r, ctl, reads, 1, refreshes)
			after, _, _, _, _ = h.snapshot()
			if after.Yolo {
				t.Fatal("HUD view after external Yolo off has Yolo on")
			}
			if after.Visible != before.Visible || after.State != before.State || after.UserMessage != before.UserMessage || after.StepCount != before.StepCount {
				t.Fatalf("Yolo off changed the turn: before %+v, after %+v", before, after)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestAppEvSettingsAppliesEdgeAndOverlayOnce(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	h := r.loop.currentHUD()

	changed := core.DefaultSettings()
	changed.HUDEdge = "bottom"
	changed.ShowOverlay = false
	reads := ctl.settingsReads()
	_, refreshes, _, _, _ := h.snapshot()
	updateSettings(t, ctl, changed)
	ctl.Publish(core.Event{Kind: core.EvSettings})
	waitSettingsFlush(t, r, ctl, reads, 2, refreshes)

	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom"}) {
		t.Fatalf("SetEdge calls after duplicate settings events = %v, want [bottom]", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("Annotate after external overlay off = %q, want empty", got)
	}

	restore := core.DefaultSettings()
	reads = ctl.settingsReads()
	_, refreshes, _, _, _ = h.snapshot()
	updateSettings(t, ctl, restore)
	waitSettingsFlush(t, r, ctl, reads, 1, refreshes)
	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom", "top"}) {
		t.Fatalf("SetEdge calls after restore = %v, want [bottom top]", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got == "" {
		t.Fatal("Annotate after external overlay on returned empty")
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppSuccessfulSaveAndLocalEchoApplyOnce(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	r.showWindow(t)
	w := r.wins.only(t)
	h := r.loop.currentHUD()

	saved := core.DefaultSettings()
	saved.HUDEdge = "bottom"
	saved.ShowOverlay = false
	saved.Approvals = core.ApproveYolo
	reads := ctl.settingsReads()
	_, refreshes, _, _, _ := h.snapshot()
	updateSettings(t, ctl, saved)
	r.onMain(t, func() { w.hooks.applied(saved) })
	ctl.Publish(core.Event{Kind: core.EvSettings})
	waitSettingsFlush(t, r, ctl, reads, 2, refreshes)

	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom"}) {
		t.Fatalf("SetEdge calls after a save and its echoes = %v, want [bottom]", got)
	}
	v, _, _, _, _ := h.snapshot()
	if !v.Yolo {
		t.Fatal("HUD view after a Yolo save has Yolo off")
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("Annotate after saved overlay off = %q, want empty", got)
	}

	unrelated := saved
	unrelated.Model = "claude-sonnet-4-7"
	unrelated.Effort = "high"
	unrelated.Language = "en-US"
	reads = ctl.settingsReads()
	_, refreshes, _, _, _ = h.snapshot()
	updateSettings(t, ctl, unrelated)
	r.onMain(t, func() { w.hooks.applied(unrelated) })
	waitSettingsFlush(t, r, ctl, reads, 1, refreshes)

	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom"}) {
		t.Fatalf("SetEdge calls after unrelated settings = %v, want still [bottom]", got)
	}
	v, _, _, _, _ = h.snapshot()
	if !v.Yolo {
		t.Fatal("unrelated settings turned the HUD Yolo marker off")
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("unrelated settings changed the overlay: Annotate = %q, want empty", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppWindowStillGetsModelsAndSettingsEvents(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	r.showWindow(t)
	w := r.wins.only(t)

	list := core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}}
	reads := ctl.settingsReads()
	_, refreshes, _, _, _ := r.loop.currentHUD().snapshot()
	ctl.Publish(core.Event{Kind: core.EvModels, Models: &list})
	ctl.Publish(core.Event{Kind: core.EvSettings})
	waitSettingsFlush(t, r, ctl, reads, 1, refreshes)

	kinds := recordedKinds(w)
	if !slices.Equal(kinds, []core.EventKind{core.EvModels, core.EvSettings}) {
		t.Fatalf("window event kinds = %v, want [models settings]", kinds)
	}
	if got := ctl.settingsReads(); got != reads+1 {
		t.Fatalf("Settings reads for one routed EvSettings = %d, want %d", got, reads+1)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppFailedSettingsUpdateLeavesHostUnchanged(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	h := r.loop.currentHUD()

	draft := core.DefaultSettings()
	draft.HUDEdge = "bottom"
	draft.ShowOverlay = false
	draft.Approvals = core.ApproveYolo
	ctl.failUpdates(errors.New("settings are locked"))
	if err := ctl.UpdateSettings(draft); err == nil {
		t.Fatal("refused UpdateSettings returned nil")
	}

	// Even a stray change signal carries no payload: the host rereads the unchanged memory image.
	reads := ctl.settingsReads()
	_, refreshes, _, _, _ := h.snapshot()
	ctl.Publish(core.Event{Kind: core.EvSettings})
	waitSettingsFlush(t, r, ctl, reads, 1, refreshes)

	if got := h.setEdgeCalls(); len(got) != 0 {
		t.Fatalf("SetEdge calls after a failed update = %v, want none", got)
	}
	v, _, _, _, _ := h.snapshot()
	if v.Yolo {
		t.Fatal("a failed update turned the HUD Yolo marker on")
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got == "" {
		t.Fatal("a failed update turned the overlay off")
	}
	if got := ctl.settingsReads(); got != reads+1 {
		t.Fatalf("Settings reads for stray EvSettings = %d, want %d", got, reads+1)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppSettingsEventsStopAtShutdown(t *testing.T) {
	_, ctl, stop := startSettingsRig(t, idleStatus())
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}

	reads := ctl.settingsReads()
	changed := core.DefaultSettings()
	changed.Approvals = core.ApproveYolo
	ctl.store(t, changed)
	ctl.Publish(core.Event{Kind: core.EvSettings})
	if got := ctl.settingsReads(); got != reads {
		t.Fatalf("Settings reads after shutdown = %d, want %d", got, reads)
	}
	if got := ctl.unsubscribed.Load(); got != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", got)
	}
}
