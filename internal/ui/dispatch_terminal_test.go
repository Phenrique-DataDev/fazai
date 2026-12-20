//go:build !windows

package ui

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// stepLoop is a main loop the test turns by hand, so each scheduled drain is one
// batch and events enqueued after it form the next batch.
type stepLoop struct {
	mu      sync.Mutex
	pending []func()
}

func (l *stepLoop) schedule(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pending = append(l.pending, fn)
}

func (l *stepLoop) take() []func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	fns := l.pending
	l.pending = nil
	return fns
}

// hudHarness wires the real dispatcher to the real HUD model the way App.Run
// does: events apply to the model, and each flush is what the HUD would render.
type hudHarness struct {
	loop    *stepLoop
	d       *dispatcher
	m       *hudmodel.Model
	now     time.Time
	applied []core.Event
	flushes []hudmodel.View
}

const termConv = "conv-2f"

func newHUDHarness(t *testing.T) *hudHarness {
	t.Helper()
	h := &hudHarness{loop: &stepLoop{}, now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
	h.m = hudmodel.New(core.Status{State: core.StateIdle, Conversation: core.Conversation{ID: termConv}}, nil, func() time.Time { return h.now })
	h.d = newDispatcher(h.loop.schedule)
	h.d.Start(
		func(ev core.Event) {
			h.applied = append(h.applied, ev)
			h.m.Apply(ev)
		},
		func() { h.flushes = append(h.flushes, h.m.View()) },
	)
	if len(h.flushes) != 0 || len(h.loop.take()) != 0 {
		t.Fatal("an empty start must neither flush nor schedule")
	}
	return h
}

func (h *hudHarness) send(evs ...core.Event) {
	for _, ev := range evs {
		h.d.EnqueueEvent(ev)
	}
}

// batch runs the one drain the enqueued events scheduled and returns what the
// HUD was refreshed with. A batch must flush exactly once: the HUD sees the
// batch's final state at the end of the drain, not a later one.
func (h *hudHarness) batch(t *testing.T) hudmodel.View {
	t.Helper()
	fns := h.loop.take()
	if len(fns) != 1 {
		t.Fatalf("scheduled drains %d, want 1 per batch", len(fns))
	}
	flushed := len(h.flushes)
	fns[0]()
	if got := len(h.flushes) - flushed; got != 1 {
		t.Fatalf("flushes in batch %d, want 1", got)
	}
	if v := h.m.View(); v != h.flushes[len(h.flushes)-1] {
		t.Fatalf("flushed view is not the model's final state:\nflushed %+v\nmodel   %+v", h.flushes[len(h.flushes)-1], v)
	}
	return h.flushes[len(h.flushes)-1]
}

// appliedTail returns the last n applied events, failing the test (not
// panicking) when fewer were applied.
func (h *hudHarness) appliedTail(t *testing.T, n int) []core.Event {
	t.Helper()
	if len(h.applied) < n {
		t.Fatalf("applied %d events %v, want at least %d", len(h.applied), h.appliedKinds(0), n)
	}
	return h.applied[len(h.applied)-n:]
}

func (h *hudHarness) appliedKinds(from int) []core.EventKind {
	var kinds []core.EventKind
	for _, ev := range h.applied[from:] {
		kinds = append(kinds, ev.Kind)
	}
	return kinds
}

func tev(kind core.EventKind, turn int) core.Event {
	return core.Event{Kind: kind, Conversation: termConv, Turn: turn}
}

func tstate(turn int, s core.State, reason string) core.Event {
	ev := tev(core.EvState, turn)
	ev.State, ev.Text = s, reason
	return ev
}

func ttext(kind core.EventKind, turn int, text string) core.Event {
	ev := tev(kind, turn)
	ev.Text = text
	return ev
}

func tlevel(turn int, level float64) core.Event {
	ev := tev(core.EvLevel, turn)
	ev.Level = level
	return ev
}

func tdone(turn int, cancelled bool) core.Event {
	ev := tev(core.EvTurnDone, turn)
	ev.Usage = &core.Usage{Steps: 1, Model: "claude", Cancelled: cancelled}
	return ev
}

// startTurn is a voice turn up to Claude thinking with a streamed reply.
func startTurn(turn int, ask, reply string) []core.Event {
	return []core.Event{
		tstate(turn, core.StateListening, ""),
		tlevel(turn, 0.2),
		tlevel(turn, 0.6),
		ttext(core.EvPartial, turn, "open"),
		ttext(core.EvPartial, turn, ask),
		tstate(turn, core.StateTranscribing, ""),
		ttext(core.EvUserMessage, turn, ask),
		tstate(turn, core.StateThinking, ""),
		ttext(core.EvAssistantDelta, turn, reply),
	}
}

func assertNextTurn(t *testing.T, v hudmodel.View, turn int, partial string) {
	t.Helper()
	if v.Turn != turn || v.State != core.StateListening || !v.Visible || v.Stable != partial {
		t.Errorf("next turn view %+v, want turn %d listening and visible with %q", v, turn, partial)
	}
	if v.UserMessage != "" || v.AssistantMessage != "" || v.Error != "" || v.HasUsage || v.HasDeadline {
		t.Errorf("next turn kept the previous turn's result: %+v", v)
	}
}

// A successful TurnDone that ends one batch already shows the finished reply;
// the StateDone that arrives in the next batch changes nothing, not even the
// dwell, and the next turn then replaces the result.
func TestDispatchSplitSuccessfulTurnDoneThenStateDone(t *testing.T) {
	h := newHUDHarness(t)

	h.send(startTurn(1, "open firefox", "Opening")...)
	h.send(ttext(core.EvAssistantMessage, 1, "Opened Firefox."), tdone(1, false))
	v := h.batch(t)
	if v.State != core.StateDone || !v.Visible || v.AssistantMessage != "Opened Firefox." || !v.AssistantComplete || !v.HasUsage || !v.HasDeadline {
		t.Fatalf("after TurnDone %+v, want the finished reply with its dwell", v)
	}
	wantKinds := []core.EventKind{
		core.EvState, core.EvLevel, core.EvPartial, core.EvState, core.EvUserMessage,
		core.EvState, core.EvAssistantDelta, core.EvAssistantMessage, core.EvTurnDone,
	}
	if got := h.appliedKinds(0); !slices.Equal(got, wantKinds) {
		t.Fatalf("applied %v, want %v (levels and partials coalesced, nothing else)", got, wantKinds)
	}
	if h.applied[2].Text != "open firefox" || h.applied[1].Level != 0.6 {
		t.Errorf("coalescing must keep the latest partial and level: %+v %+v", h.applied[1], h.applied[2])
	}

	h.now = h.now.Add(time.Second)
	h.send(tstate(1, core.StateDone, ""))
	if again := h.batch(t); again != v {
		t.Errorf("StateDone after a successful TurnDone changed the HUD:\nbefore %+v\nafter  %+v", v, again)
	}

	h.send(tstate(2, core.StateListening, ""), tlevel(2, 0.3), ttext(core.EvPartial, 2, "close it"))
	assertNextTurn(t, h.batch(t), 2, "close it")
}

// A cancelled TurnDone leaves the live state alone, even after a complete
// message; the Idle that follows in the next batch hides the HUD, and the next
// turn shows it again.
func TestDispatchSplitCancelledTurnDoneThenIdle(t *testing.T) {
	h := newHUDHarness(t)

	h.send(startTurn(1, "open firefox", "Open")...)
	h.send(ttext(core.EvAssistantMessage, 1, "Opening Firefox now."), tdone(1, true))
	v := h.batch(t)
	if v.State != core.StateThinking || !v.Visible || !v.HasUsage || !v.Usage.Cancelled || v.HasDeadline {
		t.Fatalf("after a cancelled TurnDone %+v, want still thinking with cancelled usage and no dwell", v)
	}

	h.send(tstate(1, core.StateIdle, "cancelled"))
	if v := h.batch(t); v.State != core.StateIdle || v.Visible || v.HasDeadline {
		t.Fatalf("after Idle %+v, want hidden and idle", v)
	}

	// Late events of the cancelled turn cannot bring it back.
	h.send(ttext(core.EvAssistantMessage, 1, "Opened Firefox."), ttext(core.EvAssistantDelta, 1, "more"))
	if v := h.batch(t); v.Visible || v.AssistantMessage == "Opened Firefox." {
		t.Fatalf("late events of a cancelled turn revived the HUD: %+v", v)
	}

	h.send(tstate(2, core.StateListening, ""), ttext(core.EvPartial, 2, "again"))
	assertNextTurn(t, h.batch(t), 2, "again")
}

// TurnDone of a reply that never completed is left to its state event: the HUD
// reaches Done on the batch that carries StateDone.
func TestDispatchSplitIncompleteTurnDoneThenStateDone(t *testing.T) {
	h := newHUDHarness(t)

	h.send(startTurn(1, "what time is it", "It is")...)
	h.send(tdone(1, false))
	if v := h.batch(t); v.State != core.StateThinking || !v.Visible {
		t.Fatalf("after TurnDone without a final reply %+v, want still thinking", v)
	}

	h.send(tstate(1, core.StateDone, ""))
	if v := h.batch(t); v.State != core.StateDone || !v.Visible || v.AssistantMessage != "It is" || !v.HasDeadline {
		t.Fatalf("after StateDone %+v, want done with the streamed reply and a dwell", v)
	}
}

// When TurnDone, StateDone and the next turn's first events share one batch, the
// single flush shows the next turn; no partial or level crosses the turn boundary.
func TestDispatchSameBatchTurnDoneStateDoneNextTurn(t *testing.T) {
	h := newHUDHarness(t)

	h.send(startTurn(1, "open firefox", "Opening")...)
	h.send(
		ttext(core.EvAssistantMessage, 1, "Opened Firefox."),
		tdone(1, false),
		tstate(1, core.StateDone, ""),
		tlevel(1, 0.9),
		tstate(2, core.StateListening, ""),
		tlevel(2, 0.1),
		tlevel(2, 0.4),
		ttext(core.EvPartial, 2, "close"),
		ttext(core.EvPartial, 2, "close it"),
	)
	assertNextTurn(t, h.batch(t), 2, "close it")

	want := []core.Event{
		tdone(1, false),
		tstate(1, core.StateDone, ""),
		tlevel(1, 0.9),
		tstate(2, core.StateListening, ""),
		tlevel(2, 0.4),
		ttext(core.EvPartial, 2, "close it"),
	}
	tail := h.appliedTail(t, len(want)+1)
	if tail[0].Kind != core.EvAssistantMessage {
		t.Errorf("the batch's events before TurnDone were reordered: %v", h.appliedKinds(0))
	}
	tail = tail[1:]
	for i := range want {
		got, w := tail[i], want[i]
		if got.Kind != w.Kind || got.Turn != w.Turn || got.State != w.State || got.Level != w.Level || got.Text != w.Text {
			t.Errorf("applied[%d] = %s turn %d %q %v, want %s turn %d %q %v", i, got.Kind, got.Turn, got.State, got.Level, w.Kind, w.Turn, w.State, w.Level)
		}
	}

	// A late terminal event of the previous turn is stale for the new one.
	h.send(tstate(1, core.StateDone, ""), tdone(1, false))
	assertNextTurn(t, h.batch(t), 2, "close it")
}

// Replaceable events never merge across a turn, even when one turn's last
// partial or level is directly followed by the next turn's.
func TestDispatchCoalescingStopsAtTurnBoundary(t *testing.T) {
	h := newHUDHarness(t)

	h.send(
		tstate(1, core.StateListening, ""),
		ttext(core.EvPartial, 1, "a"),
		tlevel(1, 0.5),
		ttext(core.EvPartial, 2, "b"),
		tlevel(2, 0.7),
	)
	if v := h.batch(t); v.Turn != 2 {
		t.Fatalf("view turn %d, want 2", v.Turn)
	}
	want := []core.Event{
		tstate(1, core.StateListening, ""),
		ttext(core.EvPartial, 1, "a"),
		tlevel(1, 0.5),
		ttext(core.EvPartial, 2, "b"),
		tlevel(2, 0.7),
	}
	if len(h.applied) != len(want) {
		t.Fatalf("applied %v, want %d events", h.appliedKinds(0), len(want))
	}
	for i, w := range want {
		got := h.applied[i]
		if got.Kind != w.Kind || got.Turn != w.Turn || got.Level != w.Level || got.Text != w.Text {
			t.Errorf("applied[%d] = %s turn %d %q %v, want %s turn %d %q %v", i, got.Kind, got.Turn, got.Text, got.Level, w.Kind, w.Turn, w.Text, w.Level)
		}
	}
}

// An error ends the turn on its own batch, the later StateError keeps it shown,
// and the next turn clears it.
func TestDispatchSplitErrorThenNextTurn(t *testing.T) {
	h := newHUDHarness(t)

	h.send(startTurn(1, "open firefox", "")...)
	h.send(ttext(core.EvError, 1, "Claude isn't logged in"))
	v := h.batch(t)
	if v.State != core.StateError || !v.Visible || v.Error != "Claude isn't logged in" || !v.HasDeadline {
		t.Fatalf("after EvError %+v, want the error shown with its hold", v)
	}

	h.send(tstate(1, core.StateError, "Claude isn't logged in"), tdone(1, false))
	if v := h.batch(t); v.State != core.StateError || !v.Visible || v.Error != "Claude isn't logged in" {
		t.Fatalf("after StateError and TurnDone %+v, want the error still shown", v)
	}

	h.send(tstate(2, core.StateListening, ""), ttext(core.EvPartial, 2, "try again"))
	assertNextTurn(t, h.batch(t), 2, "try again")
}
