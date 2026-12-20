//go:build !windows

package hud

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/glib/v2"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// quietWindow is how long the hidden capsule is watched for activity.
const quietWindow = 3 * time.Second

// TestLiveHUDPerf is the B-M4 measurement run, alone in its process (live-capture.sh
// hud-perf): frame timings while the real capsule morphs and a reply streams in, then the
// hidden capsule's quiet. Frames are read after paint by signal handlers on the HUD
// surface's frame clock, which request no frames. Timings are logged as measured; the run
// asserts only what the HUD guarantees once hidden: no frame, no tick callback, no timeout.
func TestLiveHUDPerf(t *testing.T) {
	l := startLiveHUD(t)
	l.show(layout.Present(hudmodel.View{Visible: true, State: core.StateThinking}), nil)
	mon, clock := l.monitor(), l.frameClock()
	g := mon.Geometry()
	t.Logf("perf scope: GSK_RENDERER=%s, output %s %d×%d at ×%d", os.Getenv("GSK_RENDERER"),
		mon.Connector(), g.Width(), g.Height(), mon.ScaleFactor())

	r := l.record(clock)
	present := func(v hudmodel.View) func() { return func() { l.h.apply(layout.Present(v)) } }
	morphs := []struct {
		name string
		view hudmodel.View
	}{
		{"island to step banner", hudmodel.View{Visible: true, State: core.StateActing, HasStep: true,
			Step: hudmodel.Step{ID: "s1", Title: "Opening the browser"}, StepCount: 1}},
		{"banner to error panel", hudmodel.View{Visible: true, State: core.StateError,
			Error: "The browser closed before the page loaded"}},
		{"error panel to reply panel", hudmodel.View{Visible: true, State: core.StateDone,
			AssistantMessage: reviewLine, AssistantComplete: true, Turn: 1}},
		{"reply panel to island", hudmodel.View{Visible: true, State: core.StateThinking}},
	}
	for _, m := range morphs {
		r.phase("morph "+m.name, time.Second, present(m.view))
	}

	// A reply streams in one word every 50 ms for 40 deltas, expanded from the 20th.
	words := strings.Fields(reviewLine)
	stream := func(n int) string {
		var b strings.Builder
		for i := range n {
			switch {
			case i == 0:
			case i%len(words) == 0:
				b.WriteByte('\n')
			default:
				b.WriteByte(' ')
			}
			b.WriteString(words[i%len(words)])
		}
		return b.String()
	}
	const deltas = 40
	delivered := 0
	var feed coreglib.SourceHandle
	defer func() { // still feeding when the window closed, or the test failed first
		if feed != 0 && delivered < deltas {
			coreglib.SourceRemove(feed)
		}
	}()
	r.phase("streaming", deltas*50*time.Millisecond+time.Second, func() {
		feed = coreglib.TimeoutAdd(50, func() bool {
			delivered++
			l.h.apply(layout.Present(hudmodel.View{Visible: true, State: core.StateThinking, Turn: 2,
				AssistantMessage: stream(delivered), Expanded: delivered >= deltas/2}))
			return delivered < deltas
		})
	})
	if delivered != deltas {
		t.Errorf("perf streaming: %d of %d deltas delivered within the window", delivered, deltas)
	}
	r.phase("final reply", 1500*time.Millisecond, present(hudmodel.View{Visible: true, State: core.StateDone,
		AssistantMessage: stream(deltas), AssistantComplete: true, Expanded: true, Turn: 2}))
	r.phase("hide", time.Second, func() { l.h.apply(layout.Scene{Shape: layout.Hidden}) })
	r.stop()

	l.hide(clock)
	native := l.h.w.win.Widget.Native()
	sameClock := native != nil && native.Surface() != nil &&
		gdk.BaseSurface(native.Surface()).FrameClock() != nil && l.frameClock().Native() == clock.Native()
	q := l.quiet(clock, quietWindow, 0)
	t.Logf("perf hidden: %v; the surface keeps the observed frame clock: %v", q, sameClock)
	if q.err != nil {
		t.Errorf("perf hidden: %v", q.err)
	}
	if q.paints != 0 || q.ticking {
		t.Errorf("perf hidden: %d after-paints, tick callback installed %v: the hidden capsule still renders", q.paints, q.ticking)
	}
	if l.h.timeout != 0 {
		t.Error("perf hidden: the HUD keeps a model timeout armed")
	}
	if l.h.w.win.Visible() {
		t.Error("perf hidden: the window is still mapped")
	}
}

func (l *liveHUD) frameClock() *gdk.FrameClock {
	l.t.Helper()
	native := l.h.w.win.Widget.Native()
	if native == nil || native.Surface() == nil {
		l.t.Fatal("the HUD has no surface")
	}
	fc := gdk.BaseSurface(native.Surface()).FrameClock()
	if fc == nil {
		l.t.Fatal("the HUD's surface has no frame clock")
	}
	return gdk.BaseFrameClock(fc)
}

// quietRun is what one quiet window saw, scoped to the GTK thread (the locked test thread)
// and its default main context. The window's own deadline source, and the iteration that
// dispatched it, are not counted. A wakeup is one return from a blocking iteration; a
// dispatch is a wakeup that dispatched at least one source. switches are the GTK thread's
// voluntary context switches, read when the window opens and first thing in its deadline,
// so they include the block that the deadline ended.
type quietRun struct {
	window                                time.Duration
	paints, wakeups, dispatches, switches int
	hits                                  int // probe timer callbacks in counted iterations
	ticking                               bool
	err                                   error
}

func (q quietRun) String() string {
	return fmt.Sprintf("%v window: %d after-paints, tick callback seen %v, %d main-context wakeups, %d of them dispatching, %d probe hits, %d voluntary context switches of the GTK thread",
		q.window, q.paints, q.ticking, q.wakeups, q.dispatches, q.hits, q.switches)
}

// quiet watches the main context for window with an after-paint handler on clock, which
// requests no frames, and no source but its deadline. A positive probe adds a timer of that
// period, for a control that the counters see a known source.
func (l *liveHUD) quiet(clock *gdk.FrameClock, window, probe time.Duration) quietRun {
	q := quietRun{window: window}
	paint := clock.ConnectAfterPaint(func() { q.paints++ })
	defer clock.HandlerDisconnect(paint)
	hits := 0
	if probe > 0 {
		src := coreglib.TimeoutAdd(uint(probe.Milliseconds()), func() bool { hits++; return true })
		defer coreglib.SourceRemove(src)
	}
	start, err := threadSwitches()
	fired, end := false, start
	deadline := coreglib.TimeoutAdd(uint(window.Milliseconds()), func() bool {
		var e error
		end, e = threadSwitches()
		err = errors.Join(err, e)
		fired = true
		return false
	})
	defer func() {
		if !fired {
			coreglib.SourceRemove(deadline)
		}
	}()
	ctx := glib.MainContextDefault()
	for {
		before := hits
		dispatched := ctx.Iteration(true)
		if fired {
			break
		}
		q.wakeups++
		if dispatched {
			q.dispatches++
		}
		q.hits += hits - before
		q.ticking = q.ticking || l.h.tickID != 0
	}
	q.ticking = q.ticking || l.h.tickID != 0
	q.switches, q.err = end-start, err
	return q
}

// threadSwitches reads the calling thread's voluntary context switches.
func threadSwitches() (int, error) {
	raw, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(raw)) {
		if v, ok := strings.CutPrefix(line, "voluntary_ctxt_switches:"); ok {
			return strconv.Atoi(strings.TrimSpace(v))
		}
	}
	return 0, errors.New("no voluntary_ctxt_switches in /proc/thread-self/status")
}

// frame is one painted frame of the HUD surface.
type frame struct {
	counter int64
	time    int64 // the clock's frame time, µs
	present int64 // presentation time, µs; 0 until the frame's timings are complete
	refresh int64 // refresh interval the complete timings report, µs
	at      time.Time
	// work is before-paint to after-paint on the GTK thread; -1 when this frame had no
	// before-paint, so its work went unmeasured.
	work      time.Duration
	animating bool // the HUD's tick callback stayed installed: it wants the next frame
	settled   bool // the pose was at rest
}

// recorder logs frames from signal handlers on the HUD surface's frame clock.
type recorder struct {
	l       *liveHUD
	clock   *gdk.FrameClock
	frames  []frame
	begin   time.Time // the pending before-paint; zero once an after-paint took it
	pending int       // frames before this have complete or expired timings
	handles []coreglib.SignalHandle
}

// record connects the recorder until stop, or the test's end if it fails first.
func (l *liveHUD) record(clock *gdk.FrameClock) *recorder {
	r := &recorder{l: l, clock: clock}
	r.handles = append(r.handles,
		clock.ConnectBeforePaint(func() { r.begin = time.Now() }),
		clock.ConnectAfterPaint(r.painted))
	l.t.Cleanup(r.stop)
	return r
}

func (r *recorder) painted() {
	f := frame{counter: r.clock.FrameCounter(), time: r.clock.FrameTime(), at: time.Now(),
		animating: r.l.h.tickID != 0, settled: r.l.h.pose.Settled(), work: -1}
	if !r.begin.IsZero() {
		f.work, r.begin = f.at.Sub(r.begin), time.Time{}
	}
	r.frames = append(r.frames, f)
	r.complete()
}

// complete fills in the timings of frames the compositor has reported on, while the clock
// still keeps them.
func (r *recorder) complete() {
	first := r.clock.HistoryStart()
	for ; r.pending < len(r.frames); r.pending++ {
		f := &r.frames[r.pending]
		if f.counter < first {
			continue
		}
		tm := r.clock.Timings(f.counter)
		if tm == nil || !tm.Complete() {
			return
		}
		f.present, f.refresh = tm.PresentationTime(), tm.RefreshInterval()
	}
}

// stop disconnects the recorder; it is idempotent.
func (r *recorder) stop() {
	if r.handles == nil {
		return
	}
	r.complete()
	for _, h := range r.handles {
		r.clock.HandlerDisconnect(h)
	}
	r.handles = nil
}

// phase runs start, then the main loop for window with no source but its deadline, and
// logs the frames painted meanwhile. Every phase changes the capsule, so a phase without
// frames, or a frame without its before-paint, means the observer is blind.
//
// An interval is an animation interval when the HUD's tick callback was still installed
// after the earlier frame, so the next frame was wanted; any other interval is a gap
// between updates, listed apart. Animation intervals between two presented frames come
// from their presentation times; a presented interval is missed when it spans two or more
// of the refresh intervals its frame's timings report, and one whose timings report no
// refresh interval is counted apart, unclassified. Intervals with a frame not presented
// come from the frame clock's frame times and are listed apart, unclassified.
func (r *recorder) phase(name string, window time.Duration, start func()) {
	t := r.l.t
	from := len(r.frames)
	t0 := time.Now()
	start()
	r.l.hold(window)
	r.complete()
	fs := r.frames[from:]
	if len(fs) == 0 {
		t.Errorf("perf %s: no frames observed in %v", name, window)
		return
	}
	settle := "not within the window"
	if i := slices.IndexFunc(fs, func(f frame) bool { return f.settled }); i >= 0 {
		settle = ms(fs[i].at.Sub(t0).Microseconds())
	}
	var presented, unpresented, gaps, missed, work []string
	blind, noRefresh, notPresented := 0, 0, 0
	for i, f := range fs {
		if f.work < 0 {
			blind++
		} else {
			work = append(work, ms(f.work.Microseconds()))
		}
		if f.present == 0 {
			notPresented++
		}
		if i == 0 {
			continue
		}
		prev := fs[i-1]
		both := prev.present > 0 && f.present > 0
		d := f.time - prev.time
		if both {
			d = f.present - prev.present
		}
		switch {
		case !prev.animating:
			gaps = append(gaps, ms(d))
		case !both:
			unpresented = append(unpresented, ms(d))
		case f.refresh == 0:
			presented = append(presented, ms(d))
			noRefresh++
		default:
			presented = append(presented, ms(d))
			if n := int(math.Round(float64(d) / float64(f.refresh))); n >= 2 {
				missed = append(missed, fmt.Sprintf("frame %d: %s ms = %d refresh intervals of %s ms", f.counter, ms(d), n, ms(f.refresh)))
			}
		}
	}
	if blind > 0 {
		t.Errorf("perf %s: %d of %d frames had no before-paint: their work is unmeasured", name, blind, len(fs))
	}
	t.Logf("perf %s: %d frames in %v, first painted after %s ms, pose at rest after %s ms, %d frames not presented",
		name, len(fs), window, ms(fs[0].at.Sub(t0).Microseconds()), settle, notPresented)
	t.Logf("perf %s: %d presented animation intervals ms: %s", name, len(presented), strings.Join(presented, " "))
	t.Logf("perf %s: %d missed: %s", name, len(missed), strings.Join(missed, "; "))
	t.Logf("perf %s: %d presented intervals without refresh metadata", name, noRefresh)
	t.Logf("perf %s: %d animation intervals with a frame not presented, frame-time ms: %s", name, len(unpresented), strings.Join(unpresented, " "))
	t.Logf("perf %s: %d gaps between updates ms: %s", name, len(gaps), strings.Join(gaps, " "))
	t.Logf("perf %s: before-paint to after-paint ms: %s", name, strings.Join(work, " "))
}

func ms(us int64) string { return strconv.FormatFloat(float64(us)/1000, 'f', 2, 64) }
