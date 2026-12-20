//go:build !windows

package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/canvas"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// --- fakes -------------------------------------------------------------------

// testMono is the GLib monotonic reading the fake host is pinned to; a frame at testMono+n µs is
// n µs after the host was created.
const testMono = 5_000_000

var (
	outL = desktop.Output{Name: "L", Logical: desktop.Rect{X: 0, Y: 0, W: 200, H: 100}, Scale: 1}
	outR = desktop.Output{Name: "R", Logical: desktop.Rect{X: 200, Y: 0, W: 200, H: 100}, Scale: 2}
)

// fakeClock is safe from any goroutine: the facade stamps calls with it off the main thread.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeTimers records the host's timeouts. It is used on the main thread only.
type fakeTimers struct{ all []*fakeTimer }

type fakeTimer struct {
	d                time.Duration
	fn               func()
	cancelled, fired bool
}

func (ft *fakeTimers) after(d time.Duration, fn func()) func() {
	tm := &fakeTimer{d: d, fn: fn}
	ft.all = append(ft.all, tm)
	return func() { tm.cancelled = true }
}

func (ft *fakeTimers) live() []*fakeTimer {
	var out []*fakeTimer
	for _, tm := range ft.all {
		if !tm.cancelled && !tm.fired {
			out = append(out, tm)
		}
	}
	return out
}

// fire runs the single live timeout, as GLib would at its deadline. It may run on the fake
// main loop's goroutine, so it reports with Errorf rather than stopping the test there.
func (ft *fakeTimers) fire(t *testing.T) {
	t.Helper()
	live := ft.live()
	if len(live) != 1 {
		t.Errorf("live timeouts = %d, want exactly 1", len(live))
		return
	}
	live[0].fired = true
	live[0].fn()
}

// fakeCanvasSet mirrors canvas.Set's contract: a window is built on the first SetVisible(true)
// and registered with the capture coordinator (when there is one) before it can map; intent
// for a key is forgotten when its monitor leaves. It is used on the main thread only.
type fakeCanvasSet struct {
	coord   *capture.Coordinator
	outs    []desktop.Output
	paint   canvas.Paint
	cb      canvas.Callbacks
	wins    map[string]*fakeCanvas
	ticking map[string]bool
	draws   map[string]int
	closed  bool
	// onVisible runs before a visibility change is applied.
	onVisible func(key string, on bool)
	// mons names the outputs of GDK monitors, for MonitorKey.
	mons map[*gdk.Monitor]string
	// layer, when set, follows the overlay layer's stacking order.
	layer *layerOrder
}

type fakeCanvas struct {
	surf      *capture.Surface
	want      bool
	mapped    bool
	destroyed bool
}

func newFakeCanvasSet(coord *capture.Coordinator, outs ...desktop.Output) *fakeCanvasSet {
	return &fakeCanvasSet{
		coord:   coord,
		outs:    slices.Clone(outs),
		wins:    make(map[string]*fakeCanvas),
		ticking: make(map[string]bool),
		draws:   make(map[string]int),
	}
}

func (f *fakeCanvasSet) factory(paint canvas.Paint, cb canvas.Callbacks) (canvasSet, error) {
	f.paint, f.cb = paint, cb
	return f, nil
}

func (f *fakeCanvasSet) Outputs() []desktop.Output { return slices.Clone(f.outs) }

func (f *fakeCanvasSet) has(key string) bool {
	return slices.ContainsFunc(f.outs, func(o desktop.Output) bool { return o.Name == key })
}

func (f *fakeCanvasSet) SetVisible(key string, on bool) error {
	if f.closed {
		return canvas.ErrClosed
	}
	if !f.has(key) {
		if on {
			return canvas.ErrUnknownOutput
		}
		return nil
	}
	if f.onVisible != nil {
		f.onVisible(key, on)
	}
	w := f.wins[key]
	if w == nil {
		if !on {
			return nil
		}
		w = &fakeCanvas{}
		if f.coord != nil {
			surf, err := f.coord.RegisterSurface(func(v bool) {
				if !w.destroyed {
					f.setMapped(key, w, v)
				}
			})
			if err != nil {
				return err
			}
			w.surf = surf
		}
		f.wins[key] = w
	}
	w.want = on
	if w.surf != nil {
		w.surf.SetVisible(on)
	} else {
		f.setMapped(key, w, on)
	}
	return nil
}

// setMapped maps or unmaps a window and, like a canvas window, reports each map.
func (f *fakeCanvasSet) setMapped(key string, w *fakeCanvas, on bool) {
	was := w.mapped
	w.mapped = on
	if on != was && f.layer != nil {
		f.layer.set(key, on)
	}
	if on && !was {
		if f.cb.Mapped != nil {
			for _, o := range f.outs {
				if o.Name == key {
					f.cb.Mapped(o)
				}
			}
		}
	}
}

func (f *fakeCanvasSet) MonitorKey(m *gdk.Monitor) (string, bool) {
	if f.closed {
		return "", false
	}
	key, ok := f.mons[m]
	return key, ok && f.has(key)
}

func (f *fakeCanvasSet) SetTicking(key string, on bool) {
	if f.closed || !f.has(key) {
		return
	}
	f.ticking[key] = on
}

func (f *fakeCanvasSet) QueueDraw(key string) {
	if !f.closed {
		f.draws[key]++
	}
}

func (f *fakeCanvasSet) Close() {
	f.closed = true
	for key := range f.wins {
		f.drop(key)
	}
}

// drop destroys a key's window and forgets its intent, as the set does when a monitor leaves.
func (f *fakeCanvasSet) drop(key string) {
	if w := f.wins[key]; w != nil {
		if w.mapped && f.layer != nil {
			f.layer.set(key, false)
		}
		w.destroyed, w.mapped = true, false
		w.surf.Unregister()
		delete(f.wins, key)
	}
	delete(f.ticking, key)
}

// hotplug replaces the output list in one Changed callback. Outputs listed in replaced leave
// and come back under the same name, with a fresh entry, as a monitor swapped on one connector.
func (f *fakeCanvasSet) hotplug(outs []desktop.Output, replaced ...string) {
	for _, o := range f.outs {
		if !slices.ContainsFunc(outs, func(n desktop.Output) bool { return n.Name == o.Name }) || slices.Contains(replaced, o.Name) {
			f.drop(o.Name)
		}
	}
	f.outs = slices.Clone(outs)
	f.cb.Changed(f.Outputs())
}

func (f *fakeCanvasSet) visible(key string) bool {
	w := f.wins[key]
	return w != nil && w.want
}

func (f *fakeCanvasSet) mapped(key string) bool {
	w := f.wins[key]
	return w != nil && w.mapped
}

// newTestHost builds a host on the test goroutine, which plays the GTK main thread.
func newTestHost(t *testing.T, outs ...desktop.Output) (*overlayHost, *fakeCanvasSet, *fakeTimers, *fakeClock) {
	t.Helper()
	clk := newFakeClock()
	timers := &fakeTimers{}
	// Raises are the stacking tests' concern: here they are queued and never run.
	h := newOverlayHost(clk.now, func() int64 { return testMono }, timers.after, func(time.Duration, func()) func() { return func() {} })
	set := newFakeCanvasSet(nil, outs...)
	set.paint, set.cb = h.paint, h.callbacks()
	h.attach(set)
	h.bindHUD(&fakeHUD{})
	h.setShow(true)
	t.Cleanup(h.close)
	return h, set, timers, clk
}

func rectAnn(x, y, w, ht float64, ttl time.Duration) core.Annotation {
	return core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: x, Y: y, W: w, H: ht}, TTL: ttl}
}

// frameAt is the frame clock reading d after the host was created.
func frameAt(d time.Duration) int64 { return testMono + d.Microseconds() }

// --- host ---------------------------------------------------------------------

func TestOverlayHostUpdatesBeforeShowingAndClears(t *testing.T) {
	h, set, _, clk := newTestHost(t, outL, outR)
	set.onVisible = func(key string, on bool) {
		if on && !h.outs[key].painter.Static() {
			t.Errorf("canvas %s asked to map before its layer was built", key)
		}
	}

	h.annotate("a1", rectAnn(20, 20, 40, 30, 0), clk.now())
	if !set.visible("L") || set.visible("R") {
		t.Fatalf("visible L=%v R=%v, want only L", set.visible("L"), set.visible("R"))
	}
	if _, built := set.wins["R"]; built {
		t.Fatal("a canvas was built for an output with nothing to draw")
	}
	if set.draws["L"] == 0 {
		t.Fatal("L was not redrawn after its draw list changed")
	}

	draws := set.draws["L"]
	h.clear("unknown")
	if set.draws["L"] != draws {
		t.Fatal("clearing an unknown id redrew an unchanged canvas")
	}

	h.clear("a1")
	if set.visible("L") || h.outs["L"].painter.Static() {
		t.Fatal("L still shown after its only annotation was cleared")
	}
}

func TestOverlayHostSpanningAnnotationFollowsHotplug(t *testing.T) {
	h, set, _, clk := newTestHost(t, outL, outR)
	h.annotate("span", rectAnn(150, 10, 100, 50, 0), clk.now())
	if !set.visible("L") || !set.visible("R") {
		t.Fatal("an annotation across the seam is not shown on both outputs")
	}
	gone := h.outs["R"].painter

	// R leaves: its painter is released and its state dropped.
	set.hotplug([]desktop.Output{outL})
	if _, ok := h.outs["R"]; ok {
		t.Fatal("state kept for an output that left")
	}
	if err := gone.Update(nil, 10, 10, 1); !errors.Is(err, canvas.ErrClosed) {
		t.Fatalf("painter of a removed output: Update = %v, want ErrClosed", err)
	}

	// An output with no area is ignored; a new one picks the annotation up again.
	moved := desktop.Output{Name: "R2", Logical: desktop.Rect{X: 200, Y: -50, W: 100, H: 100}, Scale: 1.5}
	empty := desktop.Output{Name: "E", Logical: desktop.Rect{X: 500, Y: 0}, Scale: 1}
	set.hotplug([]desktop.Output{outL, moved, empty})
	if _, ok := h.outs["E"]; ok {
		t.Fatal("state built for an output with no area")
	}
	if !set.visible("L") || !set.visible("R2") {
		t.Fatal("annotation not re-clipped onto the new layout")
	}
}

// A monitor swapped on the same connector comes back under the same name with a fresh entry
// and no intent; the host must say again what it wants, or the annotation stays unmapped.
func TestOverlayHostReassertsIntentOnSameNameReplacement(t *testing.T) {
	h, set, _, clk := newTestHost(t, outL, outR)
	h.annotate("a", rectAnn(250, 10, 40, 40, 0), clk.now())
	h.pulse(desktop.Point{X: 260, Y: 50}, core.PulseClick, clk.now())
	if !set.visible("R") || !set.ticking["R"] {
		t.Fatal("R not shown and ticking before the replacement")
	}

	set.hotplug([]desktop.Output{outL, outR}, "R")
	if !set.visible("R") {
		t.Fatal("replaced R lost its visibility intent")
	}
	if !set.ticking["R"] {
		t.Fatal("replaced R lost its ticking intent")
	}
	if set.visible("L") || set.ticking["L"] {
		t.Fatal("reasserting turned on an output with nothing to draw")
	}
}

func TestOverlayHostExpiryUsesOneBoundedTimeout(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL)
	t0 := clk.now()

	h.annotate("keep", rectAnn(10, 10, 20, 20, 0), t0)
	if n := len(timers.live()); n != 0 {
		t.Fatalf("a static scene armed %d timeouts", n)
	}
	h.annotate("two", rectAnn(40, 10, 20, 20, 2*time.Second), t0)
	if live := timers.live(); len(live) != 1 || live[0].d != 2*time.Second {
		t.Fatalf("live timeouts = %+v, want one of 2s", live)
	}
	armed := len(timers.all)
	h.annotate("five", rectAnn(70, 10, 20, 20, 5*time.Second), t0)
	if len(timers.all) != armed {
		t.Fatal("a later deadline re-armed the timeout")
	}
	h.annotate("one", rectAnn(100, 10, 20, 20, time.Second), t0)
	if live := timers.live(); len(live) != 1 || live[0].d != time.Second {
		t.Fatalf("live timeouts = %+v, want the 1s one only", live)
	}

	// The callers' timestamps start the TTL: an annotation stamped long ago is already gone.
	h.annotate("stale", rectAnn(130, 10, 20, 20, time.Second), t0.Add(-time.Minute))
	if items := len(h.model.List("L").Items); items != 4 {
		t.Fatalf("items = %d, want 4 (the expired one dropped)", items)
	}

	clk.advance(time.Second)
	timers.fire(t)
	clk.advance(time.Second)
	timers.fire(t)
	clk.advance(3 * time.Second)
	timers.fire(t)
	if n := len(timers.live()); n != 0 {
		t.Fatalf("%d timeouts left with only an untimed annotation", n)
	}
	if got := h.model.List("L").Items; len(got) != 1 || got[0].ID != "keep" || !set.visible("L") {
		t.Fatalf("items after expiry = %+v, want only keep, shown", got)
	}

	// Far deadlines are re-armed at the bound; past ones wait the minimum.
	h.annotate("far", rectAnn(10, 50, 20, 20, 3*time.Hour), clk.now())
	if live := timers.live(); len(live) != 1 || live[0].d != maxExpiryDelay {
		t.Fatalf("far deadline armed %+v, want %v", live, maxExpiryDelay)
	}
	h.arm(clk.now().Add(-time.Second), clk.now())
	if live := timers.live(); len(live) != 1 || live[0].d != minExpiryDelay {
		t.Fatalf("past deadline armed %+v, want %v", live, minExpiryDelay)
	}

	h.clear("")
	if n := len(timers.live()); n != 0 || set.visible("L") {
		t.Fatalf("after clear all: %d timeouts, visible %v", n, set.visible("L"))
	}
}

func TestOverlayHostPulseTicksOnlyTouchedOutputsUntilItEnds(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL, outR)
	start := clk.now()

	// The call was queued for 200ms: the ring is already part-grown and ends 250ms later.
	clk.advance(200 * time.Millisecond)
	h.pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, start)
	if !set.ticking["L"] || set.ticking["R"] || !set.visible("L") || set.visible("R") {
		t.Fatalf("ticking L=%v R=%v visible L=%v R=%v, want only L", set.ticking["L"], set.ticking["R"], set.visible("L"), set.visible("R"))
	}
	if rings := h.outs["L"].rings; len(rings) != 1 || !(rings[0].Radius > 0) {
		t.Fatalf("rings = %+v, want one ring already growing", rings)
	}
	if live := timers.live(); len(live) != 1 || live[0].d != scene.PulseDuration-200*time.Millisecond {
		t.Fatalf("live timeouts = %+v, want one at the pulse end", live)
	}

	// A frame resamples at the frame clock's time.
	h.frame(outL, frameAt(400*time.Millisecond))
	late := h.outs["L"].rings
	if len(late) != 1 || !(late[0].Alpha < 0.2) {
		t.Fatalf("rings at 400ms = %+v, want one nearly faded", late)
	}
	h.frame(outR, frameAt(400*time.Millisecond))
	if len(h.outs["R"].rings) != 0 {
		t.Fatal("R sampled a ring that does not touch it")
	}

	// A pulse on the seam reaches both sides.
	h.pulse(desktop.Point{X: 200, Y: 50}, core.PulseDouble, clk.now())
	if !set.ticking["L"] || !set.ticking["R"] {
		t.Fatal("a pulse on the seam does not tick both outputs")
	}

	h.annotate("stay", rectAnn(10, 10, 20, 20, 0), clk.now())
	clk.advance(250 * time.Millisecond)
	timers.fire(t)
	if !set.ticking["L"] || !set.ticking["R"] {
		t.Fatal("ticking stopped while the seam pulse is still running")
	}
	drawsR := set.draws["R"]
	clk.advance(scene.PulseDuration)
	timers.fire(t)
	if set.ticking["L"] || set.ticking["R"] {
		t.Fatal("outputs still tick after every pulse ended")
	}
	if !set.visible("L") || set.visible("R") {
		t.Fatalf("after pulses: visible L=%v R=%v, want L (static) only", set.visible("L"), set.visible("R"))
	}
	if set.draws["R"] == drawsR {
		t.Fatal("no final redraw to clear the last ring")
	}
	if n := len(timers.live()); n != 0 {
		t.Fatalf("%d timeouts left on a static scene", n)
	}
}

func TestOverlayHostFrameDoesNotAllocate(t *testing.T) {
	h, _, _, clk := newTestHost(t, outL, outR)
	for i := range 6 {
		h.pulse(desktop.Point{X: float64(20 + 30*i), Y: 50}, core.PulseClick, clk.now())
	}
	var at time.Duration
	allocs := testing.AllocsPerRun(200, func() {
		at += time.Millisecond
		h.frame(outL, frameAt(at))
		h.frame(outR, frameAt(at))
	})
	if allocs != 0 {
		t.Fatalf("frame allocated %.1f times per run, want 0", allocs)
	}
	if len(h.outs["L"].rings) == 0 {
		t.Fatal("frame sampled nothing")
	}
}

func TestOverlayHostPaintsPreparedStateOnly(t *testing.T) {
	h, set, _, clk := newTestHost(t, outL)
	h.annotate("a", rectAnn(20, 20, 60, 40, 0), clk.now())
	h.pulse(desktop.Point{X: 150, Y: 50}, core.PulseClick, clk.now())
	h.frame(outL, frameAt(200*time.Millisecond))

	surf := cairo.CreateImageSurface(cairo.FormatARGB32, 200, 100)
	defer surf.Close()
	cr := cairo.Create(surf)
	set.paint(outL, cr, 200, 100)
	set.paint(desktop.Output{Name: "unknown"}, cr, 200, 100) // no state: nothing, no panic
	surf.Flush()

	alpha := func(x, y int) byte { return surf.Data()[y*surf.Stride()+4*x+3] }
	if alpha(20, 40) == 0 {
		t.Fatal("static outline not painted")
	}
	if alpha(150, 50) != 0 {
		t.Fatal("ring centre painted: the ring should be an outline")
	}
	painted := false
	for x := 150; x < 200 && !painted; x++ {
		painted = alpha(x, 50) != 0
	}
	if !painted {
		t.Fatal("ring not painted from the frame sample")
	}
}

func TestOverlayHostShowOffDropsEverything(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL, outR)
	h.annotate("a", rectAnn(150, 10, 100, 50, time.Minute), clk.now())
	h.pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, clk.now())

	h.setShow(false)
	for _, k := range []string{"L", "R"} {
		if set.visible(k) || set.ticking[k] || h.outs[k].painter.Static() {
			t.Fatalf("%s still shown, ticking or holding a layer with the overlay off", k)
		}
	}
	if n := len(timers.live()); n != 0 {
		t.Fatalf("%d timeouts armed with the overlay off", n)
	}

	h.annotate("b", rectAnn(10, 10, 20, 20, 0), clk.now())
	h.pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, clk.now())
	if set.visible("L") || set.ticking["L"] {
		t.Fatal("drawing calls with the overlay off were drawn")
	}

	h.setShow(true)
	if set.visible("L") || set.visible("R") {
		t.Fatal("turning the overlay back on brought dropped drawings back")
	}
}

func TestOverlayHostEndTurnResets(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL)
	h.annotate("a", rectAnn(10, 10, 20, 20, time.Minute), clk.now())
	h.pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick, clk.now())
	h.endTurn()
	if set.visible("L") || set.ticking["L"] || len(timers.live()) != 0 {
		t.Fatal("turn end left something shown, ticking or timed")
	}
}

func TestOverlayHostCloseIsFinal(t *testing.T) {
	h, set, timers, clk := newTestHost(t, outL)
	h.annotate("a", rectAnn(10, 10, 20, 20, time.Minute), clk.now())
	p := h.outs["L"].painter
	live := timers.live()
	if len(live) != 1 {
		t.Fatalf("live timeouts = %d, want the annotation's expiry", len(live))
	}
	timer := live[0]

	h.close()
	if !set.closed || !timer.cancelled {
		t.Fatalf("close: set closed %v, timer cancelled %v", set.closed, timer.cancelled)
	}
	if err := p.Update(nil, 10, 10, 1); !errors.Is(err, canvas.ErrClosed) {
		t.Fatalf("painter after close: Update = %v, want ErrClosed", err)
	}

	// Every late call is inert.
	h.annotate("b", rectAnn(10, 10, 20, 20, 0), clk.now())
	h.clear("")
	h.pulse(desktop.Point{X: 1, Y: 1}, core.PulseClick, clk.now())
	h.endTurn()
	h.setShow(true)
	h.layout([]desktop.Output{outL})
	h.expire()
	h.frame(outL, frameAt(time.Millisecond))
	h.close()
	if len(timers.live()) != 0 {
		t.Fatal("a call after close armed a timeout")
	}
}

// --- facade and app -----------------------------------------------------------

type overlayRig struct {
	loop   *testMainLoop
	app    *App
	ov     core.Overlay
	set    *fakeCanvasSet
	timers *fakeTimers
	clk    *fakeClock
	ctl    *testController
}

// newOverlayRig builds an app with fake canvases on the given outputs, registered with the
// app's capture coordinator, and a fake clock and timeouts. It does not start it.
func newOverlayRig(t *testing.T, st core.Status, outs ...desktop.Output) *overlayRig {
	t.Helper()
	loop := newTestMainLoop()
	app := newUnitTestApp(loop)
	r := &overlayRig{
		loop:   loop,
		app:    app,
		ov:     app.Overlay(),
		set:    newFakeCanvasSet(app.surfaces.Coordinator(), outs...),
		timers: &fakeTimers{},
		clk:    newFakeClock(),
		ctl:    newTestController(st),
	}
	app.canvases = r.set.factory
	app.surfaces.now = r.clk.now
	app.surfaces.mono = func() int64 { return testMono }
	app.surfaces.after = r.timers.after
	app.surfaces.soon = func(_ time.Duration, fn func()) func() {
		cancelled := false
		loop.schedule(func() {
			if !cancelled {
				fn()
			}
		})
		return func() { cancelled = true }
	}
	return r
}

func (r *overlayRig) start(t *testing.T) func() error {
	t.Helper()
	stop := startTestApp(t, r.app, r.ctl, false)
	r.loop.waitActivated(t)
	r.loop.flush(t)
	return stop
}

// onMain runs fn on the fake main loop and waits for it; fake set, timers and host state are
// only touched there.
func (r *overlayRig) onMain(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	r.loop.schedule(func() {
		defer close(done)
		fn()
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for the main loop")
	}
}

func (r *overlayRig) itemIDs(t *testing.T, out string) []string {
	t.Helper()
	var ids []string
	r.onMain(t, func() {
		if l := r.app.surfaces.host.model.List(out); l != nil {
			for _, it := range l.Items {
				ids = append(ids, it.ID)
			}
		}
	})
	return ids
}

// sync waits until every event published before it has been applied: EvHealth is not a turn
// end, and the HUD sees it.
func (r *overlayRig) sync(t *testing.T, tag string) {
	t.Helper()
	r.ctl.Publish(core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: tag}})
	waitCondition(t, 3*time.Second, func() bool {
		h := r.loop.currentHUD()
		if h == nil {
			return false
		}
		v, _, _, _, _ := h.snapshot()
		return v.Health.Hex == tag
	})
	r.loop.flush(t)
}

func idleStatus() core.Status {
	return core.Status{State: core.StateIdle, Conversation: core.Conversation{ID: "c1"}, Settings: core.DefaultSettings()}
}

func TestOverlayEarlyCallsAreBufferedInOrder(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	first := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0))
	r.ov.ClearAnnotations("")
	second := r.ov.Annotate(rectAnn(40, 10, 20, 20, 0))
	r.ov.Pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick)
	if first == "" || second == "" || first == second {
		t.Fatalf("early ids %q, %q: want two distinct nonempty ids", first, second)
	}

	r.start(t)
	if got := r.itemIDs(t, "L"); !slices.Equal(got, []string{second}) {
		t.Fatalf("after activation items = %v, want [%s] (the clear ran between the two)", got, second)
	}
	r.onMain(t, func() {
		if !r.set.mapped("L") || !r.set.ticking["L"] {
			t.Error("buffered annotation and pulse not shown after activation")
		}
	})
}

func TestOverlayCallsFromManyGoroutines(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL, outR)
	r.start(t)

	const workers, calls = 8, 40
	ids := make([][]string, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range calls {
				x := float64((w*calls + i) % 380)
				id := r.ov.Annotate(rectAnn(x, 10, 15, 15, time.Duration(i%3)*time.Second))
				ids[w] = append(ids[w], id)
				r.ov.Pulse(desktop.Point{X: x, Y: 60}, core.PulseScroll)
				if i%7 == 0 {
					r.ov.ClearAnnotations(id)
				}
			}
		}()
	}
	wg.Wait()

	seen := make(map[string]bool)
	for _, ws := range ids {
		for _, id := range ws {
			if id == "" || seen[id] {
				t.Fatalf("id %q empty or repeated", id)
			}
			seen[id] = true
		}
	}
	r.loop.flush(t)
	r.onMain(t, func() {
		if len(r.timers.live()) != 1 {
			t.Errorf("live timeouts = %d, want 1", len(r.timers.live()))
		}
	})
}

func TestOverlaySettingSeedsAndGatesDrawing(t *testing.T) {
	st := idleStatus()
	st.Settings.ShowOverlay = false
	r := newOverlayRig(t, st, outL)
	early := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)) // before the settings are known
	r.start(t)

	if early == "" {
		t.Fatal("an annotation before activation got no id")
	}
	if got := r.itemIDs(t, "L"); len(got) != 0 {
		t.Fatalf("items with the overlay off = %v, want none", got)
	}
	if id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); id != "" {
		t.Fatalf("Annotate with the overlay off = %q, want empty", id)
	}
	r.ov.Pulse(desktop.Point{X: 5, Y: 5}, core.PulseClick)
	r.onMain(t, func() {
		if r.set.ticking["L"] || r.set.visible("L") {
			t.Error("a pulse was drawn with the overlay off")
		}
	})

	r.onMain(t, func() { r.app.surfaces.SetShowOverlay(true) })
	if id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); id == "" {
		t.Fatal("Annotate after turning the overlay on returned empty")
	}
	r.loop.flush(t)
	r.onMain(t, func() {
		if !r.set.mapped("L") {
			t.Error("annotation not shown after turning the overlay on")
		}
		r.app.surfaces.SetShowOverlay(false)
		if r.set.visible("L") {
			t.Error("turning the overlay off left the canvas shown")
		}
	})
	if id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); id != "" {
		t.Fatalf("Annotate after turning the overlay off = %q, want empty", id)
	}
}

func TestOverlayCanvasFailureKeepsHostOff(t *testing.T) {
	r := newOverlayRig(t, core.Status{State: core.StatePaused, Conversation: core.Conversation{ID: "c1"}, Settings: core.DefaultSettings()})
	r.app.canvases = func(canvas.Paint, canvas.Callbacks) (canvasSet, error) {
		return nil, errors.New("no layer shell")
	}
	early := r.ov.Annotate(rectAnn(10, 10, 20, 20, time.Second))
	r.ov.Pulse(desktop.Point{X: 5, Y: 5}, core.PulseClick)
	r.start(t)

	if early == "" {
		t.Fatal("an annotation before activation got no id")
	}
	r.onMain(t, func() {
		// The buffered annotation has a TTL, so taking it would have armed a timeout.
		h := r.app.surfaces.host
		if h.show || h.model.RingCap() != 0 || len(r.timers.all) != 0 {
			t.Errorf("host without canvases took buffered calls: show %v, rings %d, timeouts %d",
				h.show, h.model.RingCap(), len(r.timers.all))
		}
		r.app.surfaces.SetShowOverlay(true)
	})
	if id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); id != "" {
		t.Fatalf("Annotate without canvases = %q, want empty", id)
	}

	// The HUD's capture protection is unaffected.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.ov.HideForCapture(ctx, func() error {
		if _, _, _, vis, _ := r.loop.currentHUD().snapshot(); vis {
			return errors.New("HUD visible during capture")
		}
		return nil
	}); err != nil {
		t.Fatalf("HideForCapture without canvases: %v", err)
	}
}

func TestOverlayInertAfterShutdown(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	stop := r.start(t)
	if id := r.ov.Annotate(rectAnn(10, 10, 20, 20, time.Minute)); id == "" {
		t.Fatal("Annotate while running returned empty")
	}
	r.loop.flush(t)
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	if !r.set.closed {
		t.Fatal("canvases not closed at shutdown")
	}
	if n := len(r.timers.live()); n != 0 {
		t.Fatalf("%d timeouts left after shutdown", n)
	}
	if id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); id != "" {
		t.Fatalf("Annotate after shutdown = %q, want empty", id)
	}
	r.ov.Pulse(desktop.Point{X: 1, Y: 1}, core.PulseClick)
	r.ov.ClearAnnotations("")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := r.ov.HideForCapture(ctx, func() error { return nil }); !errors.Is(err, capture.ErrShutdown) {
		t.Fatalf("HideForCapture after shutdown = %v, want ErrShutdown", err)
	}
}

func TestOverlayClearsOnlyOnTheAcceptedTurnsEnd(t *testing.T) {
	// The status seeds the HUD model at turn 2 of c1.
	seeded := core.Status{
		State: core.StateIdle,
		Conversation: core.Conversation{ID: "c1", Messages: []core.Message{
			{Role: core.RoleUser, Text: "one"}, {Role: core.RoleAssistant, Text: "ok"},
			{Role: core.RoleUser, Text: "two"}, {Role: core.RoleAssistant, Text: "ok"},
		}},
		Settings: core.DefaultSettings(),
	}
	cases := []struct {
		name  string
		ev    core.Event
		clear bool
	}{
		{"turn done", core.Event{Kind: core.EvTurnDone, Conversation: "c1", Turn: 2, Usage: &core.Usage{}}, true},
		{"cancelled", core.Event{Kind: core.EvTurnDone, Conversation: "c1", Turn: 2, Usage: &core.Usage{Cancelled: true}}, true},
		{"error", core.Event{Kind: core.EvError, Conversation: "c1", Turn: 2, Text: "failed"}, true},
		{"state done", core.Event{Kind: core.EvState, Conversation: "c1", Turn: 2, State: core.StateDone}, true},
		{"state idle untagged", core.Event{Kind: core.EvState, State: core.StateIdle}, true},
		{"newer turn's end", core.Event{Kind: core.EvTurnDone, Conversation: "c1", Turn: 3, Usage: &core.Usage{}}, true},
		{"reset", core.Event{Kind: core.EvConversationReset, Conversation: "c2"}, true},
		{"older turn", core.Event{Kind: core.EvTurnDone, Conversation: "c1", Turn: 1, Usage: &core.Usage{}}, false},
		{"older turn error", core.Event{Kind: core.EvError, Conversation: "c1", Turn: 1, Text: "late"}, false},
		{"other conversation", core.Event{Kind: core.EvTurnDone, Conversation: "c0", Turn: 2, Usage: &core.Usage{}}, false},
		{"not terminal", core.Event{Kind: core.EvState, Conversation: "c1", Turn: 2, State: core.StateActing}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newOverlayRig(t, seeded, outL)
			r.start(t)
			id := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0))
			r.loop.flush(t)
			if got := r.itemIDs(t, "L"); !slices.Equal(got, []string{id}) {
				t.Fatalf("items before the event = %v", got)
			}
			r.ctl.Publish(tc.ev)
			r.sync(t, tc.name)
			got := r.itemIDs(t, "L")
			if cleared := len(got) == 0; cleared != tc.clear {
				t.Fatalf("cleared = %v (items %v), want %v", cleared, got, tc.clear)
			}
		})
	}
}

// Captures overlap, nest and fail while canvases change underneath: every canvas stays
// unmapped until the last capture releases, then shows what is wanted at that moment.
func TestOverlayCapturesWithCanvasesAndHotplug(t *testing.T) {
	r := newOverlayRig(t, core.Status{State: core.StatePaused, Conversation: core.Conversation{ID: "c1"}, Settings: core.DefaultSettings()}, outL, outR)
	r.start(t)
	spanning := r.ov.Annotate(rectAnn(150, 10, 100, 50, 0))
	timed := r.ov.Annotate(rectAnn(20, 60, 20, 20, time.Second))
	r.loop.flush(t)
	r.onMain(t, func() {
		if !r.set.mapped("L") || !r.set.mapped("R") {
			t.Error("canvases not mapped before the capture")
		}
	})
	if spanning == "" || timed == "" {
		t.Fatal("annotations got no ids")
	}

	allHidden := func() error {
		var err error
		r.onMain(t, func() {
			for key, w := range r.set.wins {
				if w.mapped {
					err = fmt.Errorf("canvas %s mapped during a capture", key)
				}
			}
		})
		if _, _, _, vis, _ := r.loop.currentHUD().snapshot(); vis {
			err = errors.New("HUD mapped during a capture")
		}
		return err
	}

	boom := errors.New("capture failed")
	innerIn := make(chan struct{})
	innerOut := make(chan struct{})
	innerErr := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := r.ov.HideForCapture(ctx, func() error {
		if err := allHidden(); err != nil {
			return err
		}
		// An overlapping capture from another goroutine fails while this one holds.
		go func() {
			innerErr <- r.ov.HideForCapture(ctx, func() error {
				close(innerIn)
				select {
				case <-innerOut:
				case <-ctx.Done():
				}
				return boom
			})
		}()
		// Whatever happens below, the inner capture is released so it cannot leak.
		var releaseOnce sync.Once
		releaseInner := func() { releaseOnce.Do(func() { close(innerOut) }) }
		defer releaseInner()
		select {
		case <-innerIn:
		case err := <-innerErr:
			return fmt.Errorf("overlapping capture before its fn: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		}
		// A nested capture on this goroutine.
		if err := r.ov.HideForCapture(ctx, allHidden); err != nil {
			return fmt.Errorf("nested capture: %w", err)
		}
		// Mid-capture: a new annotation, R replaced, L gone, the timed one expires.
		if id := r.ov.Annotate(rectAnn(320, 10, 20, 20, 0)); id == "" {
			return errors.New("Annotate during a capture returned empty")
		}
		r.loop.flush(t)
		r.onMain(t, func() {
			r.set.hotplug([]desktop.Output{outR}, "R")
			r.clk.advance(time.Second)
			r.timers.fire(t)
		})
		releaseInner()
		select {
		case err := <-innerErr:
			if !errors.Is(err, boom) {
				return fmt.Errorf("overlapping capture = %v, want its fn's error", err)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		return allHidden()
	})
	if err != nil {
		t.Fatalf("outer capture: %v", err)
	}

	r.loop.flush(t)
	r.onMain(t, func() {
		if _, ok := r.set.wins["L"]; ok || r.set.mapped("L") {
			t.Error("canvas of a removed output still exists")
		}
		if !r.set.mapped("R") {
			t.Error("replaced R not restored after the capture")
		}
		if got := r.app.surfaces.host.model.List("R").Items; len(got) != 2 {
			t.Errorf("R items = %+v, want the spanning and the mid-capture annotation", got)
		}
	})
	if _, _, _, vis, _ := r.loop.currentHUD().snapshot(); !vis {
		t.Fatal("HUD not restored after the capture")
	}
}

// Expiry during a capture changes intent only: the canvas stays unmapped and is not restored.
func TestOverlayExpiryDuringCaptureStaysHidden(t *testing.T) {
	r := newOverlayRig(t, idleStatus(), outL)
	r.start(t)
	r.ov.Annotate(rectAnn(10, 10, 20, 20, time.Second))
	r.ov.Pulse(desktop.Point{X: 100, Y: 50}, core.PulseClick)
	r.loop.flush(t)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := r.ov.HideForCapture(ctx, func() error {
		r.onMain(t, func() {
			r.clk.advance(time.Second)
			r.timers.fire(t)
			if r.set.visible("L") || r.set.ticking["L"] {
				t.Error("expired scene still wanted shown or ticking")
			}
		})
		return nil
	})
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	r.loop.flush(t)
	r.onMain(t, func() {
		if r.set.mapped("L") {
			t.Error("an expired canvas was restored after the capture")
		}
	})
}
