//go:build linux

package ui

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// surfaceOverlay implements core.Overlay for the GTK daemon host. It is created in newApp so
// App.Overlay returns one stable instance before Run.
//
// Annotate, ClearAnnotations and Pulse are safe from any goroutine and never block: they stamp
// the time, allocate the id and queue the work for the GTK main thread through the dispatcher,
// which buffers calls made before activation and drops them after shutdown. Calls from one
// goroutine reach the scene in order, so a clear followed by a draw never loses the draw.
// Calls from different goroutines, and calls against controller events, have no order beyond
// their arrival at the dispatcher: an annotation of the next turn that arrives before the
// previous turn's end event is cleared by it, because Annotate carries no turn. The backend
// also clears at every turn end, so it remains the authority for that boundary.
//
// HideForCapture delegates to capture.Coordinator, with which every canvas registers before it
// can map, whatever the overlay setting.
type surfaceOverlay struct {
	coord   *capture.Coordinator
	initErr error
	post    func(fn func()) bool

	ids scene.IDs
	// drawable is true while an annotation can be drawn: set up, overlay on, canvases built,
	// not shut down. It is read on callers' goroutines and is a hint: a call that races a
	// setting change is dropped on the GTK thread after its id was returned.
	drawable atomic.Bool

	// The overlay's clock, GLib monotonic clock, timeout and next-iteration call; unit tests
	// replace them before Run.
	now   func() time.Time
	mono  func() int64
	after afterFunc
	soon  afterFunc

	// GTK main thread only, from attach on.
	host      *overlayHost
	available bool
}

var _ core.Overlay = (*surfaceOverlay)(nil)

func newSurfaceOverlay(post func(fn func()) bool, dispatch capture.Dispatch, syncFn capture.Sync) *surfaceOverlay {
	coord, err := capture.New(dispatch, syncFn)
	s := &surfaceOverlay{
		coord:   coord,
		initErr: err,
		post:    post,
		now:     time.Now,
		mono:    glibMonotonic,
		after:   glibAfter,
		soon:    glibAfter,
	}
	// Until activation reads the settings, calls are accepted and buffered.
	s.drawable.Store(err == nil)
	return s
}

func (s *surfaceOverlay) Err() error { return s.initErr }

func (s *surfaceOverlay) Coordinator() *capture.Coordinator { return s.coord }

// attach builds the overlay host and its canvases and applies the initial ShowOverlay. It runs
// on the GTK main thread at activation, before the dispatcher starts, so buffered calls find
// the host. A canvas failure is a warning: the HUD and captures keep working without overlay.
func (s *surfaceOverlay) attach(newCanvases canvasFactory, show bool) {
	h := newOverlayHost(s.now, s.mono, s.after, s.soon)
	set, err := newCanvases(h.paint, h.callbacks())
	if err != nil {
		slog.Warn("ui: overlay unavailable, annotations and click markers are off", "err", err)
		set = noCanvases{}
	}
	s.host = h
	s.available = err == nil
	h.attach(set)
	s.SetShowOverlay(show)
}

// bindHUD lets the overlay keep clear of the HUD and stacked below it. It runs on the GTK
// main thread after attach and before the HUD first shows.
func (s *surfaceOverlay) bindHUD(t hudTracker) { s.host.bindHUD(t) }

// SetShowOverlay applies Settings.ShowOverlay on the GTK main thread after activation. Off
// clears what is drawn and makes Annotate report the overlay as unavailable. Without canvases
// the host stays off whatever the setting, so calls buffered before activation draw nothing.
func (s *surfaceOverlay) SetShowOverlay(on bool) {
	on = on && s.available
	s.host.setShow(on)
	s.drawable.Store(on && !s.host.closed)
}

// turnEnded clears the overlay when ev ends the turn the HUD model accepted it for. It runs on
// the GTK main thread after model.Apply(ev); v is the model's view after it. Applying ev made
// v adopt its conversation and any newer turn, so an event the model ignored as stale (another
// conversation or an older turn) does not match v and leaves the overlay alone.
func (s *surfaceOverlay) turnEnded(ev core.Event, v hudmodel.View) {
	if ev.Kind != core.EvConversationReset {
		if ev.Conversation != "" && ev.Conversation != v.Conversation {
			return
		}
		if ev.Turn != 0 && ev.Turn != v.Turn {
			return
		}
	}
	s.host.endTurn()
}

// endsTurn reports whether ev ends a turn's visuals: a finished or cancelled turn, an error,
// a terminal state or a conversation reset.
func endsTurn(ev core.Event) bool {
	switch ev.Kind {
	case core.EvTurnDone, core.EvError, core.EvConversationReset:
		return true
	case core.EvState:
		return ev.State == core.StateIdle || ev.State == core.StateDone || ev.State == core.StateError
	}
	return false
}

// Close shuts the overlay down on the GTK main thread: later calls are inert, the canvases are
// destroyed and the coordinator releases any capture waiter. It is idempotent.
func (s *surfaceOverlay) Close() {
	s.drawable.Store(false)
	if s.host != nil {
		s.host.close()
	}
	if s.coord != nil {
		s.coord.Close()
	}
}

// Annotate queues a for drawing and returns its id, or "" when the overlay is off, unavailable
// or shut down. Its TTL starts now. The scene validates a on the GTK thread; an invalid one
// draws nothing.
func (s *surfaceOverlay) Annotate(a core.Annotation) string {
	if !s.drawable.Load() {
		return ""
	}
	id := s.ids.Next()
	at := s.now()
	if !s.post(func() { s.host.annotate(id, a, at) }) {
		return ""
	}
	return id
}

// ClearAnnotations queues removal of one annotation, or all with "".
func (s *surfaceOverlay) ClearAnnotations(id string) {
	if s.initErr != nil {
		return // Run never starts, so nothing was drawn and the queue would only grow
	}
	s.post(func() { s.host.clear(id) })
}

// Pulse queues a marker at p whose animation starts now, however long the queue takes.
func (s *surfaceOverlay) Pulse(p desktop.Point, kind core.PulseKind) {
	if !s.drawable.Load() {
		return
	}
	start := s.now()
	s.post(func() { s.host.pulse(p, kind, start) })
}

// PassThrough delegates to capture.Coordinator, with which every input-region
// participant registers before it can intercept pointer input.
func (s *surfaceOverlay) PassThrough(ctx context.Context, fn func() error) error {
	if s.initErr != nil {
		return s.initErr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.coord.PassThrough(ctx, fn)
}

// HideForCapture hides every registered fazai surface, waits for the compositor
// roundtrip, runs fn on the caller goroutine, and restores surfaces on release.
func (s *surfaceOverlay) HideForCapture(ctx context.Context, fn func() error) error {
	if s.initErr != nil {
		return s.initErr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.coord.HideForCapture(ctx, fn)
}
