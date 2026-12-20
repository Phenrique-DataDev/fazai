//go:build !windows

package ui

import (
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/hud"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// --- fakes -------------------------------------------------------------------

// layerOrder follows the overlay layer's stacking as wlr-layer-shell compositors keep it: a
// surface goes on top of its layer when it maps and leaves when it unmaps. log lists every
// map in order.
type layerOrder struct {
	order []string
	log   []string
}

func (l *layerOrder) set(name string, on bool) {
	l.order = slices.DeleteFunc(l.order, func(n string) bool { return n == name })
	if on {
		l.order = append(l.order, name)
		l.log = append(l.log, name)
	}
}

func (l *layerOrder) top() string {
	if len(l.order) == 0 {
		return ""
	}
	return l.order[len(l.order)-1]
}

// fakeHUD mirrors hud.HUD's stacking contract: a capture participant whose window maps and
// unmaps through setMapped, reports each map, and remaps on Raise only while it is mapped and
// has not faded out.
type fakeHUD struct {
	layer  *layerOrder
	placed func(hud.Placement)
	mapped func()
	surf   *capture.Surface

	shown  bool // the window is mapped
	gone   bool // faded out, about to be unmapped
	closed bool

	raiseCalls int // every Raise
	raises     int // the Raises that remapped
}

func (f *fakeHUD) Track(placed func(hud.Placement), mapped func()) {
	f.placed, f.mapped = placed, mapped
}

func (f *fakeHUD) setMapped(on bool) {
	if f.closed || on == f.shown {
		return
	}
	f.shown = on
	if f.layer != nil {
		f.layer.set("hud", on)
	}
	if on {
		f.mapped()
	}
}

func (f *fakeHUD) Raise() bool {
	f.raiseCalls++
	if f.closed || !f.shown || f.gone {
		return false
	}
	f.raises++
	f.setMapped(false)
	f.setMapped(true)
	return true
}

// stackLoop is a manual GTK main loop: posted functions run when the test pumps, on the test
// goroutine, in order.
type stackLoop struct {
	t  *testing.T
	mu sync.Mutex
	q  []func()
}

func (l *stackLoop) post(fn func()) {
	l.mu.Lock()
	l.q = append(l.q, fn)
	l.mu.Unlock()
}

func (l *stackLoop) queued() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.q)
}

// pump runs queued functions, and those they queue, until none is left. A queue that never
// drains is a raise loop and fails the test.
func (l *stackLoop) pump() {
	l.t.Helper()
	for range 100 {
		l.mu.Lock()
		q := l.q
		l.q = nil
		l.mu.Unlock()
		if len(q) == 0 {
			return
		}
		for _, fn := range q {
			fn()
		}
	}
	l.t.Fatal("the main loop queue never drained")
}

const stackBudget = 5 * time.Second

// until pumps until done reports true.
func (l *stackLoop) until(what string, done func() bool) {
	l.t.Helper()
	deadline := time.Now().Add(stackBudget)
	for {
		l.pump()
		if done() {
			return
		}
		if time.Now().After(deadline) {
			l.t.Fatalf("%s: not within %v", what, stackBudget)
		}
		time.Sleep(time.Millisecond)
	}
}

// waitQueued waits, without running anything, until n functions are queued.
func (l *stackLoop) waitQueued(what string, n int) {
	l.t.Helper()
	deadline := time.Now().Add(stackBudget)
	for l.queued() < n {
		if time.Now().After(deadline) {
			l.t.Fatalf("%s: %d queued, want %d", what, l.queued(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

func chanClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// stackRig is a host with capture-registered fake canvases and a capture-registered fake HUD
// on one manual main loop, one GDK monitor object per output.
type stackRig struct {
	t       *testing.T
	loop    *stackLoop
	coord   *capture.Coordinator
	h       *overlayHost
	set     *fakeCanvasSet
	hud     *fakeHUD
	layer   *layerOrder
	clk     *fakeClock
	mons    map[string]*gdk.Monitor
	soons   int // raises queued
	cancels int // queued raises cancelled
	nextID  int

	// holdSoon keeps queued raises in held, to run with runHeld, instead of on the loop.
	holdSoon bool
	held     []func()
}

func newStackRig(t *testing.T, outs ...desktop.Output) *stackRig {
	t.Helper()
	r := &stackRig{t: t, loop: &stackLoop{t: t}, layer: &layerOrder{}, clk: newFakeClock(), mons: make(map[string]*gdk.Monitor)}
	coord, err := capture.New(r.loop.post, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coord.Close)
	r.coord = coord
	timers := &fakeTimers{}
	r.h = newOverlayHost(r.clk.now, func() int64 { return testMono }, timers.after, r.soon)
	r.set = newFakeCanvasSet(coord, outs...)
	r.set.layer = r.layer
	r.set.mons = make(map[*gdk.Monitor]string)
	for _, o := range outs {
		m := &gdk.Monitor{}
		r.mons[o.Name] = m
		r.set.mons[m] = o.Name
	}
	r.set.paint, r.set.cb = r.h.paint, r.h.callbacks()
	r.h.attach(r.set)
	r.h.setShow(true)
	r.hud = &fakeHUD{layer: r.layer}
	surf, err := coord.RegisterSurface(r.hud.setMapped)
	if err != nil {
		t.Fatal(err)
	}
	r.hud.surf = surf
	r.h.bindHUD(r.hud)
	t.Cleanup(r.h.close)
	return r
}

// soon queues fn on the loop like a zero GLib timeout: after what is already queued.
func (r *stackRig) soon(_ time.Duration, fn func()) func() {
	r.soons++
	cancelled := false
	run := func() {
		if !cancelled {
			fn()
		}
	}
	if r.holdSoon {
		r.held = append(r.held, run)
	} else {
		r.loop.post(run)
	}
	return func() {
		r.cancels++
		cancelled = true
	}
}

// runHeld runs the raises holdSoon kept, in order.
func (r *stackRig) runHeld() {
	held := r.held
	r.held = nil
	for _, fn := range held {
		fn()
	}
	r.loop.pump()
}

// showHUD asks for the HUD through the coordinator, as the HUD's apply does.
func (r *stackRig) showHUD() {
	r.hud.surf.SetVisible(true)
	r.loop.pump()
}

// annotate queues a on the host without pumping.
func (r *stackRig) annotate(a core.Annotation) {
	r.nextID++
	r.h.annotate(string(rune('a'+r.nextID)), a, r.clk.now())
}

// hold starts a capture and returns once every surface is hidden.
func (r *stackRig) hold() (release func()) {
	r.t.Helper()
	entered, done, exit := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	r.t.Cleanup(finish)
	ctx, cancel := context.WithTimeout(r.t.Context(), stackBudget)
	r.t.Cleanup(cancel)
	before := r.loop.queued()
	go func() {
		exit <- r.coord.HideForCapture(ctx, func() error {
			close(entered)
			select {
			case <-done:
			case <-ctx.Done():
			}
			return nil
		})
	}()
	// The hide is queued behind whatever was already waiting.
	r.loop.waitQueued("capture hide", before+1)
	r.loop.until("capture start", func() bool { return chanClosed(entered) })
	return func() {
		r.t.Helper()
		finish()
		var err error
		r.loop.until("capture end", func() bool {
			select {
			case err = <-exit:
				return true
			default:
				return false
			}
		})
		if err != nil {
			r.t.Fatal(err)
		}
		r.loop.pump()
	}
}

func (r *stackRig) wantTop(when string) {
	r.t.Helper()
	if top := r.layer.top(); top != "hud" {
		r.t.Fatalf("%s: %q on top of %v, want the HUD", when, top, r.layer.order)
	}
}

// alpha paints an output through the host at scale 1 and returns the alpha at (x, y).
func (r *stackRig) alpha(out desktop.Output, x, y int) uint8 {
	r.t.Helper()
	surf := cairo.CreateImageSurface(cairo.FormatARGB32, int(out.Logical.W), int(out.Logical.H))
	defer surf.Close()
	cr := cairo.Create(surf)
	r.h.paint(out, cr, int(out.Logical.W), int(out.Logical.H))
	cr.Close()
	surf.Flush()
	return uint8(binary.NativeEndian.Uint32(surf.Data()[y*surf.Stride()+x*4:]) >> 24)
}

// wantDim checks a point is dimmed (dim true) or untouched on out.
func (r *stackRig) wantDim(what string, out desktop.Output, x, y int, dim bool) {
	r.t.Helper()
	a := r.alpha(out, x, y)
	switch {
	case dim && a < 100:
		r.t.Errorf("%s: %s (%d, %d) alpha %d, want the dim", what, out.Name, x, y, a)
	case !dim && a != 0:
		r.t.Errorf("%s: %s (%d, %d) alpha %d, want it clear", what, out.Name, x, y, a)
	}
}

var (
	bigA = desktop.Output{Name: "A", Logical: desktop.Rect{X: 0, Y: 0, W: 800, H: 600}, Scale: 1}
	bigB = desktop.Output{Name: "B", Logical: desktop.Rect{X: 800, Y: 0, W: 800, H: 600}, Scale: 2}
)

// The HUD window at each edge: 288 wide with the 240-wide island 24 in from either side, 12
// from the top edge or 24 from the bottom one, as layout.Pad puts it.
func topPlacement(m *gdk.Monitor) hud.Placement {
	return hud.Placement{Monitor: m, Edge: layout.EdgeTop, WinW: 288, WinH: 76,
		Rect: layout.Rect{X: 24, Y: style.HUDMarginTop, W: 240, H: 40}}
}

func bottomPlacement(m *gdk.Monitor) hud.Placement {
	return hud.Placement{Monitor: m, Edge: layout.EdgeBottom, WinW: 288, WinH: 88,
		Rect: layout.Rect{X: 24, Y: layout.ShadowPad, W: 240, H: 40}}
}

func highlight() core.Annotation {
	return core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 20, Y: 300, W: 40, H: 40}}
}

// --- map order -----------------------------------------------------------------

// A canvas that maps after the HUD covers it until the HUD maps again: one raise follows.
func TestStackRaisesTheHUDAboveALaterCanvas(t *testing.T) {
	r := newStackRig(t, outL, outR)
	r.showHUD()
	r.annotate(rectAnn(10, 10, 20, 20, 0))
	r.loop.pump()
	r.wantTop("after the canvas mapped")
	if r.hud.raises != 1 || r.soons != 1 {
		t.Fatalf("%d raises from %d queued, want 1 and 1", r.hud.raises, r.soons)
	}
	if want := []string{"hud", "L", "hud"}; !slices.Equal(r.layer.log, want) {
		t.Fatalf("maps %v, want %v", r.layer.log, want)
	}
	// More content on a canvas already mapped maps nothing.
	r.annotate(rectAnn(40, 10, 20, 20, 0))
	r.loop.pump()
	if r.soons != 1 || r.hud.raiseCalls != 1 {
		t.Fatalf("a redraw queued %d raises and called Raise %d times, want 1 and 1", r.soons, r.hud.raiseCalls)
	}
}

// A HUD that maps after the canvas in the same iteration is already on top: the queued raise
// checks the order when it runs and leaves it alone.
func TestStackLeavesAHUDThatMappedLast(t *testing.T) {
	r := newStackRig(t, outL)
	r.annotate(rectAnn(10, 10, 20, 20, 0))
	r.hud.surf.SetVisible(true) // queued behind the canvas
	r.loop.pump()
	r.wantTop("HUD mapped after the canvas")
	if r.soons != 1 || r.hud.raiseCalls != 0 {
		t.Fatalf("%d raises queued, Raise called %d times; want 1 and 0", r.soons, r.hud.raiseCalls)
	}
}

// An idle, hidden HUD declines the raise, and maps on top when it shows later.
func TestStackIdleHUDIsNotShownByARaise(t *testing.T) {
	r := newStackRig(t, outL)
	r.annotate(rectAnn(10, 10, 20, 20, 0))
	r.loop.pump()
	if r.hud.shown || r.hud.raiseCalls != 1 || r.hud.raises != 0 {
		t.Fatalf("hidden HUD: shown %v, %d calls, %d raises; want false, 1, 0", r.hud.shown, r.hud.raiseCalls, r.hud.raises)
	}
	r.showHUD()
	r.wantTop("HUD shown after the canvas")
	if r.hud.raiseCalls != 1 {
		t.Fatalf("Raise called %d times, want 1", r.hud.raiseCalls)
	}
}

// Canvases mapping in one iteration share one raise.
func TestStackCoalescesSimultaneousMaps(t *testing.T) {
	r := newStackRig(t, outL, outR)
	r.showHUD()
	r.annotate(rectAnn(150, 10, 100, 50, 0)) // across the L|R seam
	r.loop.pump()
	r.wantTop("two canvases mapped")
	if len(r.layer.order) != 3 || r.soons != 1 || r.hud.raises != 1 {
		t.Fatalf("layer %v, %d raises queued, %d raised; want 3 surfaces, 1, 1", r.layer.order, r.soons, r.hud.raises)
	}
}

// remapAll unmaps every surface and maps them again in order, as the coordinator's restore
// does in whatever order its map gives it, then runs the main loop.
func (r *stackRig) remapAll(order ...string) {
	r.t.Helper()
	set := func(name string, on bool) {
		if name == "hud" {
			r.hud.setMapped(on)
			return
		}
		w := r.set.wins[name]
		if w == nil {
			r.t.Fatalf("no canvas %s", name)
		}
		r.set.setMapped(name, w, on)
	}
	for _, name := range order {
		set(name, false)
	}
	for _, name := range order {
		set(name, true)
	}
	r.loop.pump()
}

// Whatever order a restore maps the surfaces in, the HUD ends on top: one raise when a
// canvas mapped after it, none when it mapped last.
func TestStackRestoreKeepsTheHUDOnTopInEitherOrder(t *testing.T) {
	for _, tc := range []struct {
		order []string
		raise bool
	}{
		{[]string{"hud", "L", "R"}, true},
		{[]string{"L", "hud", "R"}, true},
		{[]string{"R", "L", "hud"}, false},
	} {
		r := newStackRig(t, outL, outR)
		r.showHUD()
		r.annotate(rectAnn(150, 10, 100, 50, 0))
		r.loop.pump()
		r.wantTop("before the restore")
		raises, soons := r.hud.raises, r.soons
		r.remapAll(tc.order...)
		r.wantTop(fmt.Sprintf("after the restore %v", tc.order))
		if got := r.hud.raises - raises; got != map[bool]int{false: 0, true: 1}[tc.raise] {
			t.Errorf("restore %v raised %d times", tc.order, got)
		}
		if r.soons-soons != 1 {
			t.Errorf("restore %v queued %d raises, want 1", tc.order, r.soons-soons)
		}
	}
}

// A real capture restores in the coordinator's order: the HUD ends on top, raised exactly
// when a canvas mapped after it.
func TestStackCaptureRestoreKeepsTheHUDOnTop(t *testing.T) {
	r := newStackRig(t, outL, outR)
	r.showHUD()
	r.annotate(rectAnn(150, 10, 100, 50, 0))
	r.loop.pump()
	raises, logged := r.hud.raises, len(r.layer.log)
	release := r.hold()
	if len(r.layer.order) != 0 || r.hud.raises != raises {
		t.Fatalf("during the capture: %v mapped, %d raises", r.layer.order, r.hud.raises-raises)
	}
	release()
	r.wantTop("after the restore")
	if len(r.layer.log) < logged+3 {
		t.Fatalf("the restore mapped %v, want all three surfaces", r.layer.log[logged:])
	}
	restore := r.layer.log[logged : logged+3]
	want := 0
	if restore[2] != "hud" {
		want = 1
	}
	if got := r.hud.raises - raises; got != want {
		t.Fatalf("restore %v raised %d times, want %d", restore, got, want)
	}
}

// A raise queued by a canvas that really mapped can run after a capture hid everything: it
// finds the HUD unmapped, declines, and the HUD stays hidden until the restore.
func TestStackRaiseNeverUndoesACaptureHide(t *testing.T) {
	r := newStackRig(t, outL)
	r.showHUD()
	r.holdSoon = true
	r.annotate(rectAnn(10, 10, 20, 20, 0))
	r.loop.pump()
	if !r.set.mapped("L") || len(r.held) != 1 || r.hud.raiseCalls != 0 {
		t.Fatalf("before the capture: canvas mapped %v, %d raises held, Raise called %d times; want true, 1, 0",
			r.set.mapped("L"), len(r.held), r.hud.raiseCalls)
	}
	release := r.hold()
	if r.hud.shown || r.set.mapped("L") || len(r.layer.order) != 0 {
		t.Fatalf("during the capture: HUD %v, canvas %v, layer %v", r.hud.shown, r.set.mapped("L"), r.layer.order)
	}
	r.runHeld() // the raise runs after the hide
	if r.hud.raiseCalls != 1 || r.hud.raises != 0 || r.hud.shown || len(r.layer.order) != 0 {
		t.Fatalf("raise after the hide: called %d, remapped %d, HUD shown %v, layer %v; want 1, 0, false, empty",
			r.hud.raiseCalls, r.hud.raises, r.hud.shown, r.layer.order)
	}
	r.holdSoon = false
	release()
	r.wantTop("after the capture")
}

// A canvas shown while a capture is starting stays unmapped until the restore (the
// coordinator reads its state when the show runs), so it queues no raise until then.
func TestStackCanvasQueuedBehindACaptureNeverMaps(t *testing.T) {
	r := newStackRig(t, outL)
	r.showHUD()
	r.annotate(rectAnn(10, 10, 20, 20, 0)) // the canvas show is queued
	release := r.hold()                    // the hide is queued behind it
	if r.hud.shown || r.set.mapped("L") || len(r.layer.order) != 0 {
		t.Fatalf("during the capture: HUD %v, canvas %v, layer %v", r.hud.shown, r.set.mapped("L"), r.layer.order)
	}
	if r.soons != 0 || r.hud.raiseCalls != 0 {
		t.Fatalf("an unmapped canvas queued %d raises, Raise called %d times", r.soons, r.hud.raiseCalls)
	}
	release()
	r.wantTop("after the capture")
	if !r.set.mapped("L") {
		t.Fatal("the canvas wanted during the capture did not map after it")
	}
}

// Nested captures restore once, after the outer one; the host closing during a capture drops
// its queued raise and its canvases, and the HUD restores alone.
func TestStackNestedRestoreAndTeardown(t *testing.T) {
	r := newStackRig(t, outL, outR)
	r.showHUD()
	r.annotate(rectAnn(150, 10, 100, 50, 0))
	r.loop.pump()

	release := r.hold()
	soons := r.soons
	ctx, cancel := context.WithTimeout(t.Context(), stackBudget)
	defer cancel()
	innerDone := make(chan error, 1)
	go func() {
		innerDone <- r.coord.HideForCapture(ctx, func() error { return nil })
	}()
	select {
	case err := <-innerDone:
		if err != nil {
			t.Fatalf("nested capture: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("nested capture never returned")
	}
	r.loop.pump()
	if len(r.layer.order) != 0 || r.soons != soons {
		t.Fatalf("after the inner release: layer %v, %d raises queued", r.layer.order, r.soons-soons)
	}
	release()
	r.wantTop("after the outer release")
	if r.soons != soons+1 {
		t.Fatalf("%d raises queued for one restore, want 1", r.soons-soons)
	}

	// Teardown during a capture with a raise queued: the raise never runs, the canvases are
	// gone, and the HUD restores alone.
	release = r.hold()
	calls := r.hud.raiseCalls
	r.set.cb.Mapped(outL)
	r.h.close()
	if r.cancels != 1 {
		t.Fatalf("close cancelled %d queued raises, want 1", r.cancels)
	}
	release()
	if r.hud.raiseCalls != calls {
		t.Fatalf("Raise called %d times after close", r.hud.raiseCalls-calls)
	}
	if want := []string{"hud"}; !slices.Equal(r.layer.order, want) {
		t.Fatalf("after teardown the layer holds %v, want %v", r.layer.order, want)
	}
	r.h.canvasMapped(outL)
	r.h.hudMapped()
	r.h.hudPlaced(topPlacement(r.mons["L"]))
	r.loop.pump()
	if r.hud.raiseCalls != calls {
		t.Fatal("a closed host raised the HUD")
	}
}

// A faded-out HUD declines the raise and the canvas stays where it mapped.
func TestStackFadedHUDIsNotRaised(t *testing.T) {
	r := newStackRig(t, outL)
	r.showHUD()
	r.hud.gone = true
	r.annotate(rectAnn(10, 10, 20, 20, 0))
	r.loop.pump()
	if r.hud.raiseCalls != 1 || r.hud.raises != 0 || r.layer.top() != "L" {
		t.Fatalf("faded HUD: %d calls, %d raises, top %q", r.hud.raiseCalls, r.hud.raises, r.layer.top())
	}
}

// --- cut-out -------------------------------------------------------------------

// The cut-out is the capsule plus Space8 on the HUD's own monitor, at either edge, and the
// other output keeps its dim at the same local coordinates.
func TestStackCutOutFollowsTheHUDAcrossMonitorsAndEdges(t *testing.T) {
	r := newStackRig(t, bigA, bigB)
	r.showHUD()
	r.annotate(highlight())
	r.loop.pump()
	r.wantDim("before any placement", bigA, 400, 30, true)

	// Top of A: the island is x 280..520, y 12..52, the cut x 272..528, y 4..60.
	r.hud.placed(topPlacement(r.mons["A"]))
	r.wantDim("capsule", bigA, 400, 30, false)
	r.wantDim("left margin", bigA, 273, 30, false)
	r.wantDim("past the left margin", bigA, 270, 30, true)
	r.wantDim("bottom margin", bigA, 400, 59, false)
	r.wantDim("below the margin", bigA, 400, 61, true)
	r.wantDim("same place on B", bigB, 400, 30, true)

	// Bottom of A: y = 600 - 88 + 24 = 536..576, the cut 528..584.
	r.hud.placed(bottomPlacement(r.mons["A"]))
	r.wantDim("bottom capsule", bigA, 400, 560, false)
	r.wantDim("old top capsule", bigA, 400, 30, true)
	r.wantDim("same place on B", bigB, 400, 560, true)

	// Moving to B clears A and cuts B.
	drawsA, drawsB := r.set.draws["A"], r.set.draws["B"]
	r.hud.placed(bottomPlacement(r.mons["B"]))
	r.wantDim("A after the move", bigA, 400, 560, true)
	r.wantDim("B after the move", bigB, 400, 560, false)
	if r.set.draws["A"] != drawsA+1 || r.set.draws["B"] != drawsB+1 {
		t.Fatalf("draws A +%d, B +%d; want one each", r.set.draws["A"]-drawsA, r.set.draws["B"]-drawsB)
	}

	// Gone: the dim is back everywhere.
	r.hud.placed(hud.Placement{})
	r.wantDim("A once gone", bigA, 400, 560, true)
	r.wantDim("B once gone", bigB, 400, 560, true)

	// A placement that cannot be put on its output (no window size) cuts nothing.
	r.hud.placed(hud.Placement{Monitor: r.mons["A"], Rect: layout.Rect{X: 24, Y: 12, W: 240, H: 40}})
	r.wantDim("unplaceable", bigA, 400, 30, true)
}

// A monitor resized under a still HUD recentres the cut-out with the compositor's centring,
// though the HUD reports nothing new.
func TestStackCutOutRecentresWhenTheMonitorResizes(t *testing.T) {
	r := newStackRig(t, bigA)
	r.showHUD()
	r.annotate(highlight())
	r.loop.pump()
	r.hud.placed(topPlacement(r.mons["A"]))
	r.wantDim("at 800 wide", bigA, 300, 30, false)

	wide := bigA
	wide.Logical.W = 1000
	r.set.hotplug([]desktop.Output{wide})
	r.loop.pump()
	// The island is now x 380..620, the cut 372..628.
	r.wantDim("old capsule place", wide, 300, 30, true)
	r.wantDim("new capsule place", wide, 600, 30, false)
	r.wantDim("new left margin", wide, 374, 30, false)
}

// The HUD's monitor may join the set after the HUD placed itself there; it leaves with it.
func TestStackCutOutFollowsHotplug(t *testing.T) {
	r := newStackRig(t, bigA, bigB)
	r.showHUD()
	r.annotate(highlight())
	r.loop.pump()
	r.hud.placed(topPlacement(r.mons["B"]))
	r.set.hotplug([]desktop.Output{bigA})
	r.loop.pump()
	r.wantDim("A while B is gone", bigA, 400, 30, true)

	r.set.hotplug([]desktop.Output{bigA, bigB})
	r.loop.pump()
	r.wantDim("B back", bigB, 400, 30, false)
	r.wantDim("A with B back", bigA, 400, 30, true)
}

// A morphing capsule reports a new placement every frame: each moves the cut-out with one
// redraw of its own output and queues no raise, so remap and placement never feed each other.
func TestStackMorphPlacementsRedrawOnlyAndNeverRaise(t *testing.T) {
	r := newStackRig(t, bigA, bigB)
	r.showHUD()
	r.annotate(highlight())
	r.loop.pump()
	soons, raises := r.soons, r.hud.raises
	drawsA, drawsB := r.set.draws["A"], r.set.draws["B"]
	p := topPlacement(r.mons["A"])
	for i := range 30 {
		p.WinW, p.WinH = 288+2*i, 76+i
		p.Rect.W, p.Rect.H = 240+2*i, 40+i
		r.hud.placed(p)
		r.hud.placed(p) // the same placement again is free
		r.loop.pump()
	}
	if r.soons != soons || r.hud.raises != raises {
		t.Fatalf("morph queued %d raises and raised %d times", r.soons-soons, r.hud.raises-raises)
	}
	if r.set.draws["A"] != drawsA+30 || r.set.draws["B"] != drawsB {
		t.Fatalf("draws A +%d, B +%d; want 30 and 0", r.set.draws["A"]-drawsA, r.set.draws["B"]-drawsB)
	}
	// A raise in the middle of a morph remaps the HUD once and queues nothing more.
	r.set.cb.Mapped(bigB)
	r.loop.pump()
	if r.hud.raises != raises+1 || r.soons != soons+1 {
		t.Fatalf("raise mid-morph: %d raises from %d queued, want 1 and 1", r.hud.raises-raises, r.soons-soons)
	}
	r.hud.placed(p)
	r.loop.pump()
	if r.soons != soons+1 {
		t.Fatal("a placement after a raise queued another raise")
	}
}

// The cut-out stays through a capture: the canvases come back with the HUD's area clear,
// before the HUD resyncs its region.
func TestStackCutOutSurvivesACapture(t *testing.T) {
	r := newStackRig(t, bigA)
	r.showHUD()
	r.annotate(highlight())
	r.loop.pump()
	r.hud.placed(topPlacement(r.mons["A"]))
	release := r.hold()
	release()
	r.wantDim("capsule after the restore", bigA, 400, 30, false)
	r.wantTop("after the restore")
}
