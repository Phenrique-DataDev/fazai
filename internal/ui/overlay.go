//go:build !windows

package ui

import (
	"log/slog"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/canvas"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// canvasSet is what the overlay host needs from the per-monitor canvases: *canvas.Set on a
// display, a stand-in when they could not be created.
type canvasSet interface {
	Outputs() []desktop.Output
	SetVisible(key string, on bool) error
	SetTicking(key string, on bool)
	QueueDraw(key string)
	// MonitorKey names the output of a GDK monitor, by identity.
	MonitorKey(m *gdk.Monitor) (string, bool)
	Close()
}

// canvasFactory builds the canvas set on the GTK main thread, wired to the host's paint and
// callbacks.
type canvasFactory func(paint canvas.Paint, cb canvas.Callbacks) (canvasSet, error)

// afterFunc runs fn once on the GTK main thread after d and returns a cancel that is safe to
// call after fn ran.
type afterFunc func(d time.Duration, fn func()) (cancel func())

// The expiry timeout is bounded both ways: a deadline already due still waits a millisecond so
// a burst of changes costs one wakeup, and a far deadline is re-armed hourly rather than
// handed to GLib as an overflowing interval.
const (
	minExpiryDelay = time.Millisecond
	maxExpiryDelay = time.Hour
)

// noCanvases stands in when the canvases could not be created: the scene still runs, nothing
// is shown, and the facade reports annotations as unavailable.
type noCanvases struct{}

func (noCanvases) Outputs() []desktop.Output     { return nil }
func (noCanvases) SetVisible(string, bool) error { return nil }
func (noCanvases) SetTicking(string, bool)       {}
func (noCanvases) QueueDraw(string)              {}
func (noCanvases) Close()                        {}

func (noCanvases) MonitorKey(*gdk.Monitor) (string, bool) { return "", false }

// outputState is everything the host keeps for one output.
type outputState struct {
	out     desktop.Output
	painter *canvas.Painter
	// rings is this output's latest ring sample. Its capacity is grown, outside any frame, to
	// the scene's RingCap whenever the scene changes, so a frame resamples without allocating.
	rings []scene.Ring
	drawn *scene.DrawList // the list last handed to the painter, to redraw only on change
	// visible and ticking are the intent last given to the canvas set.
	visible bool
	ticking bool
}

// overlayHost is the GTK-thread half of the click-through overlay: it owns the scene, one
// painter per output and the expiry timeout, and tells the canvas set what to show and tick.
// Every method runs on the GTK main thread.
//
// Any scene change (annotation, clear, pulse, expiry, turn end, setting, hotplug) goes
// through reconcile, which expires the scene, rebuilds static layers whose draw list changed,
// samples each output's rings once and derives visibility and ticking from that sample. A
// frame tick only resamples rings into the preallocated buffer; the expiry timeout, armed for
// the scene's next deadline (including a pulse's end), is what stops ticks and hides canvases,
// so that also happens while a capture keeps the canvases unmapped and frames do not run.
type overlayHost struct {
	model *scene.Model
	set   canvasSet
	outs  map[string]*outputState

	show   bool
	closed bool
	// reassert makes the next reconcile repeat every output's visibility and ticking intent.
	// A layout change can stand for a monitor replaced under the same name, whose new canvas
	// entry starts with no intent while the host's cached booleans still say on.
	reassert bool

	now   func() time.Time
	after afterFunc
	// base and baseMono pin GLib's monotonic frame clock (µs) to Go time, so frame times and
	// the callers' timestamps share one timeline.
	base     time.Time
	baseMono int64

	due    time.Time // deadline of the armed timeout, zero when none
	cancel func()

	stack hudStack // keeping clear of the HUD, see overlay_stack.go
}

func newOverlayHost(now func() time.Time, mono func() int64, after, soon afterFunc) *overlayHost {
	return &overlayHost{
		model:    scene.New(),
		outs:     make(map[string]*outputState),
		now:      now,
		after:    after,
		base:     now(),
		baseMono: mono(),
		stack:    hudStack{soon: soon},
	}
}

// callbacks are the canvas set's hooks into the host.
func (h *overlayHost) callbacks() canvas.Callbacks {
	return canvas.Callbacks{Tick: h.frame, Changed: h.layout, Mapped: h.canvasMapped}
}

// attach takes the canvas set and its first output layout.
func (h *overlayHost) attach(set canvasSet) {
	h.set = set
	h.layout(set.Outputs())
}

// annotate adds a under id; at is when the caller asked, which starts its TTL.
func (h *overlayHost) annotate(id string, a core.Annotation, at time.Time) {
	if h.closed || !h.show {
		return
	}
	if h.model.Add(id, a, at) {
		h.reconcile(h.now())
	}
}

func (h *overlayHost) clear(id string) {
	if h.closed {
		return
	}
	h.model.Clear(id)
	h.reconcile(h.now())
}

// pulse starts a ring at p; start is when the caller asked, so queueing does not delay it.
func (h *overlayHost) pulse(p desktop.Point, kind core.PulseKind, start time.Time) {
	if h.closed || !h.show {
		return
	}
	if h.model.Pulse(p, kind, start) {
		h.reconcile(h.now())
	}
}

// endTurn drops every annotation and pulse, for a finished, failed or cancelled turn or a
// conversation reset.
func (h *overlayHost) endTurn() {
	if h.closed {
		return
	}
	h.model.Reset()
	h.reconcile(h.now())
}

// setShow applies Settings.ShowOverlay. Off drops everything pending and hides the canvases
// through the canvas set, which keeps them registered with the capture coordinator.
func (h *overlayHost) setShow(on bool) {
	if h.closed {
		return
	}
	h.show = on
	if !on {
		h.model.Reset()
	}
	h.reconcile(h.now())
}

// layout applies a new output list: the scene re-clips, painters of outputs that left are
// released and outputs that arrived get one.
func (h *overlayHost) layout(outs []desktop.Output) {
	if h.closed {
		return
	}
	h.model.SetOutputs(outs)
	live := make(map[string]bool, len(outs))
	for _, o := range outs {
		if h.model.List(o.Name) == nil {
			continue // the scene ignores outputs with no area
		}
		live[o.Name] = true
		if st := h.outs[o.Name]; st != nil {
			st.out = o
			continue
		}
		h.outs[o.Name] = &outputState{out: o, painter: canvas.NewPainter()}
	}
	for name, st := range h.outs {
		if !live[name] {
			st.painter.Close()
			delete(h.outs, name)
		}
	}
	// New painters start with nothing excluded, and the HUD's monitor may have come or gone.
	h.recut()
	h.reassert = true
	h.reconcile(h.now())
}

// reconcile brings painters, ring samples, visibility, ticking and the expiry timeout in line
// with the scene as of now.
func (h *overlayHost) reconcile(now time.Time) {
	next, _ := h.model.Tick(now)
	need := h.model.RingCap()
	force := h.reassert
	h.reassert = false
	for name, st := range h.outs {
		list := h.model.List(name)
		// The layer is ready before the canvas is asked to map, so its first frame is current.
		if err := st.painter.Update(list, st.out.Logical.W, st.out.Logical.H, st.out.Scale); err != nil {
			slog.Warn("ui: overlay layer failed", "output", name, "err", err)
		}
		if cap(st.rings) < need {
			st.rings = make([]scene.Ring, 0, 2*need)
		}
		st.rings = h.model.Rings(name, now, st.rings[:0])
		ticking := len(st.rings) > 0
		visible := h.show && (st.painter.Static() || ticking)
		// A canvas that stops ticking still needs one frame without its last ring.
		redraw := force || list != st.drawn || ticking || st.ticking
		st.drawn = list

		// Intent goes through the canvas set even when reasserted, so the capture
		// coordinator still keeps a canvas unmapped while a capture is active.
		if !ticking && (st.ticking || force) {
			h.set.SetTicking(name, false)
			st.ticking = false
		}
		if visible != st.visible || force {
			if err := h.set.SetVisible(name, visible); err != nil {
				slog.Warn("ui: overlay canvas unavailable", "output", name, "err", err)
				visible = false
			}
			st.visible = visible
		}
		if ticking && (!st.ticking || force) {
			h.set.SetTicking(name, true)
			st.ticking = true
		}
		if redraw {
			h.set.QueueDraw(name)
		}
	}
	h.arm(next, now)
}

// frame resamples an output's rings at the frame clock's time. It must not allocate.
func (h *overlayHost) frame(out desktop.Output, frameMicros int64) {
	st := h.outs[out.Name]
	if st == nil {
		return
	}
	t := h.base.Add(time.Duration(frameMicros-h.baseMono) * time.Microsecond)
	st.rings = h.model.Rings(out.Name, t, st.rings[:0])
}

// paint draws an output from prepared state only.
func (h *overlayHost) paint(out desktop.Output, cr *cairo.Context, _, _ int) {
	st := h.outs[out.Name]
	if st == nil {
		return
	}
	st.painter.Paint(cr, st.rings)
}

// arm keeps exactly one timeout, for next; zero next means the scene is static.
func (h *overlayHost) arm(next, now time.Time) {
	if h.cancel != nil && next.Equal(h.due) {
		return
	}
	h.disarm()
	if next.IsZero() {
		return
	}
	d := min(max(next.Sub(now), minExpiryDelay), maxExpiryDelay)
	h.due = next
	h.cancel = h.after(d, h.expire)
}

func (h *overlayHost) disarm() {
	if h.cancel != nil {
		cancel := h.cancel
		h.cancel = nil
		cancel()
	}
	h.due = time.Time{}
}

func (h *overlayHost) expire() {
	h.cancel = nil
	h.due = time.Time{}
	if h.closed {
		return
	}
	h.reconcile(h.now())
}

// close cancels the timeout and destroys the canvases before their painters, so no draw can
// reach a released layer. Later calls are no-ops.
func (h *overlayHost) close() {
	if h.closed {
		return
	}
	h.closed = true
	h.disarm()
	h.stack.close()
	h.set.Close()
	for _, st := range h.outs {
		st.painter.Close()
	}
	h.outs = nil
}
