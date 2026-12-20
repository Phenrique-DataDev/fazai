//go:build !windows

package canvas

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"maps"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/layershell"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	liveBudget = 10 * time.Second       // one wait on the main loop
	offBudget  = 8 * time.Second        // one off-thread input, capture or swaymsg call
	pressQuiet = 250 * time.Millisecond // how long a click is watched for extra presses
)

var (
	fixtureColor = color.RGBA{40, 120, 200, 255}
	squareColor  = color.RGBA{255, 0, 255, 255}
)

// liveClicks are the click points in desktop logical coordinates. HEADLESS-1 (scale 2)
// and HEADLESS-2 paint an opaque square around theirs, so input must pass through painted
// pixels; HEADLESS-3 (negative origin) paints nothing, so a blank canvas must not eat
// input either.
var liveClicks = map[string]desktop.Point{
	"HEADLESS-1": {X: 200, Y: 150},
	"HEADLESS-2": {X: 1100, Y: 200},
	"HEADLESS-3": {X: -512, Y: 384},
}

var livePainted = map[string]bool{"HEADLESS-1": true, "HEADLESS-2": true}

// TestLiveCanvas proves the canvas windows on the private three-output sway of
// internal/ui/testdata/live-outputs.sh (canvas mode): output keys and logical geometry,
// lazy windows, paint per output (placed from the Output and size it is handed),
// click-through to a fixture below on every output before and after a capture and a
// remap, the hidden frame during HideForCapture, frame-clock ticks only while mapped, and
// hotplug (disable with teardown, enable, rescale) through swaymsg. Every proof of
// painting is in the captured pixels; draw callbacks only draw.
//
// GTK runs on this test's locked OS thread only; pointer input, screen captures, PNG
// writes and swaymsg run on goroutines with bounded contexts while the main loop turns.
// It never opens a window or injects input outside the private compositor.
func TestLiveCanvas(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	all := slices.Sorted(maps.Keys(liveClicks))
	if !slices.Equal(env.Names(), all) {
		t.Fatalf("layout outputs %v, the test clicks on %v", env.Names(), all)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	app := gtk.NewApplication("dev.fazai.CanvasLiveTest", gio.ApplicationNonUnique)
	if err := app.Register(context.Background()); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	l := &liveCanvas{
		t: t, env: env, display: display, app: app, coord: coord, in: wayland.NewInput(), screen: &wayland.Screen{},
		ticks: map[string]int{}, fixtures: map[string]*fixture{}, want: all, start: time.Now(),
	}
	set, err := New(app, coord, paintLive, Callbacks{
		Tick:    func(out desktop.Output, _ int64) { l.ticks[out.Name]++ },
		Changed: func(outs []desktop.Output) { l.changes = append(l.changes, outs) },
	})
	if err != nil {
		t.Fatalf("canvas.New: %v", err)
	}
	l.set = set
	l.phase("canvas set built")
	defer func() {
		for _, f := range l.fixtures {
			f.win.Destroy()
		}
		set.Close()
	}()

	l.checkLayout()
	for _, k := range all {
		l.fixture(k)
	}
	l.warmPointer()
	// Control: the fixtures take the clicks while no canvas exists.
	l.expect("control", false)
	l.clickAll()

	l.showAll(true)
	l.expect("shown", true)
	l.clickAll()

	l.checkCapture("hidden")
	l.expect("restored", true)
	l.clickAll()

	l.showAll(false)
	l.expect("unmapped", false)
	l.showAll(true)
	l.expect("remapped", true)
	l.clickAll()

	l.checkTicks("HEADLESS-1")
	l.checkHotplug()
	l.checkRescale()
}

// paintLive is the renderer stand-in, pure: on painted outputs an opaque square around
// the click point, placed from out, and a corner mark placed from the canvas size.
func paintLive(out desktop.Output, cr *cairo.Context, w, h int) {
	p, ok := liveClicks[out.Name]
	if !ok || !livePainted[out.Name] {
		return
	}
	cr.SetSourceRGBA(1, 0, 1, 1)
	cr.Rectangle(p.X-out.Logical.X-100, p.Y-out.Logical.Y-100, 200, 200)
	cr.Rectangle(float64(w)-20, float64(h)-20, 20, 20)
	cr.Fill()
}

type fixture struct {
	win     *gtk.Window
	presses int
	last    desktop.Point // local position of the last press
	enters  int
	motions int
	moved   desktop.Point // local position of the last enter or motion
}

type liveCanvas struct {
	t       *testing.T
	env     uitest.OutputEnv
	display *gdk.Display
	app     *gtk.Application
	coord   *capture.Coordinator
	in      *wayland.Input
	screen  *wayland.Screen
	set     *Set

	start    time.Time
	want     []string // the outputs every round must cover, sorted
	ticks    map[string]int
	changes  [][]desktop.Output
	fixtures map[string]*fixture
}

// phase logs the step about to run with the wall clock (GLib stamps its warnings the same
// way, so they can be placed) and the time since the test started. Every call site is a
// fixed step, so the log stays bounded.
func (l *liveCanvas) phase(format string, args ...any) {
	l.t.Helper()
	now := time.Now()
	l.t.Logf("PHASE %s +%.3fs %s", now.Format("15:04:05.000"), now.Sub(l.start).Seconds(), fmt.Sprintf(format, args...))
}

// pump turns the main loop until done reports true.
func (l *liveCanvas) pump(what string, done func() bool) {
	l.t.Helper()
	l.pumpDiag(what, done, nil)
}

// pumpDiag is pump with diag's report added to a timeout.
func (l *liveCanvas) pumpDiag(what string, done func() bool, diag func() string) {
	l.t.Helper()
	// A blocking iteration needs a source that is sure to fire if nothing else does.
	wake := coreglib.TimeoutAdd(20, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(liveBudget)
	for !done() {
		if time.Now().After(deadline) {
			if diag != nil {
				l.t.Fatalf("%s: not within %v; %s", what, liveBudget, diag())
			}
			l.t.Fatalf("%s: not within %v", what, liveBudget)
		}
		ctx.Iteration(true)
	}
}

// idle turns the main loop for d.
func (l *liveCanvas) idle(d time.Duration) {
	l.t.Helper()
	end := time.Now().Add(d)
	l.pump("idle", func() bool { return time.Now().After(end) })
}

// off runs fn on a goroutine with a bounded context while the main loop turns.
func (l *liveCanvas) off(what string, fn func(ctx context.Context) error) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), offBudget)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	var err error
	l.pump(what, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	})
	if err != nil {
		l.t.Fatalf("%s: %v", what, err)
	}
}

func (l *liveCanvas) swaymsg(args ...string) {
	l.t.Helper()
	l.phase("swaymsg %s", strings.Join(args, " "))
	sock := l.env.SwaySock
	l.off("swaymsg "+strings.Join(args, " "), func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, "swaymsg", append([]string{"-s", sock}, args...)...)
		cmd.Env = append(os.Environ(), "SWAYSOCK="+sock)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	})
}

func (l *liveCanvas) win(key string) *canvasWindow {
	e := l.set.ents[key]
	if e == nil || e.win == nil {
		return nil
	}
	return e.win.(*canvasWindow)
}

func (l *liveCanvas) platform() *gtkPlatform { return l.set.p.(*gtkPlatform) }

func (l *liveCanvas) gdkMonitor(key string) *gdk.Monitor {
	l.t.Helper()
	e := l.set.ents[key]
	if e == nil {
		l.t.Fatalf("no output %s", key)
	}
	m := l.platform().mons[e.mon.id]
	if m == nil {
		l.t.Fatalf("no GDK monitor for %s", key)
	}
	return m
}

// outputs returns the set's outputs and fails unless they are exactly l.want.
func (l *liveCanvas) outputs() map[string]desktop.Output {
	l.t.Helper()
	outs := map[string]desktop.Output{}
	var names []string
	for _, o := range l.set.Outputs() {
		outs[o.Name] = o
		names = append(names, o.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, l.want) {
		l.t.Fatalf("outputs %v, want %v", names, l.want)
	}
	return outs
}

// checkLayout: keys are the connectors, geometry and scale are the harness layout, the
// constructor reported nothing and built no window.
func (l *liveCanvas) checkLayout() {
	l.t.Helper()
	l.phase("layout")
	if err := l.env.CheckOutputs(l.set.Outputs(), l.want); err != nil {
		l.t.Fatal(err)
	}
	for name := range l.outputs() {
		if l.win(name) != nil {
			l.t.Errorf("%s has a window before it was shown", name)
		}
	}
	if len(l.changes) != 0 {
		l.t.Errorf("Changed called %d times by New", len(l.changes))
	}
}

// fixture puts an opaque, clickable layer surface on the bottom layer of the output, under
// where its canvas goes.
func (l *liveCanvas) fixture(key string) {
	l.t.Helper()
	l.phase("fixture %s", key)
	f := &fixture{win: gtk.NewWindow()}
	area := gtk.NewDrawingArea()
	area.SetHExpand(true)
	area.SetVExpand(true)
	area.SetDrawFunc(func(_ *gtk.DrawingArea, cr *cairo.Context, _, _ int) {
		cr.SetSourceRGBA(float64(fixtureColor.R)/255, float64(fixtureColor.G)/255, float64(fixtureColor.B)/255, 1)
		cr.Paint()
	})
	click := gtk.NewGestureClick()
	click.ConnectPressed(func(_ int, x, y float64) {
		f.presses++
		f.last = desktop.Point{X: x, Y: y}
	})
	area.AddController(click)
	motion := gtk.NewEventControllerMotion()
	motion.ConnectEnter(func(x, y float64) {
		f.enters++
		f.moved = desktop.Point{X: x, Y: y}
	})
	motion.ConnectMotion(func(x, y float64) {
		f.motions++
		f.moved = desktop.Point{X: x, Y: y}
	})
	area.AddController(motion)
	f.win.SetApplication(l.app)
	// Undecorated: a decorated window gets a CSD input region that GTK re-applies on every
	// allocation, and each re-apply commits a frame GDK never paints.
	f.win.SetDecorated(false)
	f.win.SetChild(area)
	layershell.Init(f.win, "fazai-canvas-fixture")
	layershell.SetLayer(f.win, layershell.LayerBottom)
	for _, e := range []layershell.Edge{layershell.EdgeLeft, layershell.EdgeRight, layershell.EdgeTop, layershell.EdgeBottom} {
		layershell.Anchor(f.win, e, true)
	}
	layershell.SetKeyboard(f.win, layershell.KeyboardNone)
	layershell.SetMonitor(f.win, l.gdkMonitor(key))
	f.win.SetVisible(true)
	l.fixtures[key] = f
	l.pump("fixture on "+key, f.win.Mapped)
}

func (l *liveCanvas) dropFixture(key string) {
	if f := l.fixtures[key]; f != nil {
		f.win.Destroy()
		delete(l.fixtures, key)
	}
}

// show maps the output's canvas (or hides it) and waits for the window to follow.
func (l *liveCanvas) show(key string, on bool) {
	l.t.Helper()
	if err := l.set.SetVisible(key, on); err != nil {
		l.t.Fatalf("SetVisible(%s, %v): %v", key, on, err)
	}
	l.pump(fmt.Sprintf("%s mapped=%v", key, on), func() bool {
		w := l.win(key)
		return (w == nil && !on) || (w != nil && w.mapped == on)
	})
}

func (l *liveCanvas) showAll(on bool) {
	l.t.Helper()
	l.phase("show all %v", on)
	for _, name := range l.want {
		l.show(name, on)
	}
}

// expect captures every output, retrying while frames settle, until the pixels pass
// checkCaptures, then writes that frame once as <scene>.<output>.png. On a timeout the last
// frame is written before the test fails.
func (l *liveCanvas) expect(scene string, shown bool) {
	l.t.Helper()
	l.phase("expect %s", scene)
	outs := l.outputs()
	deadline := time.Now().Add(liveBudget)
	for {
		caps := l.captureAll(scene)
		bad := l.checkCaptures(caps, outs, shown)
		if bad == "" || time.Now().After(deadline) {
			l.write(scene, caps)
			if bad != "" {
				l.t.Fatalf("scene %s: %s", scene, bad)
			}
			return
		}
		l.idle(100 * time.Millisecond)
	}
}

func (l *liveCanvas) captureAll(scene string) []desktop.Capture {
	l.t.Helper()
	names := slices.Clone(l.want)
	var caps []desktop.Capture
	l.off("capture "+scene, func(ctx context.Context) error {
		var err error
		caps, err = l.capture(ctx, names)
		return err
	})
	return caps
}

// capture grabs the outputs. It runs off the GTK thread.
func (l *liveCanvas) capture(ctx context.Context, names []string) ([]desktop.Capture, error) {
	caps := make([]desktop.Capture, 0, len(names))
	for _, name := range names {
		c, err := l.screen.Capture(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("capture %s: %w", name, err)
		}
		caps = append(caps, c)
	}
	return caps, nil
}

// write saves one scene's frames, off the GTK thread. A scene is written once.
func (l *liveCanvas) write(scene string, caps []desktop.Capture) {
	l.t.Helper()
	dir := l.env.Dir
	l.off("write "+scene, func(context.Context) error {
		var errs []error
		for _, c := range caps {
			errs = append(errs, uitest.WriteCapture(dir, scene, c))
		}
		return errors.Join(errs...)
	})
}

// checkCaptures wants one capture of every expected output, each at the geometry the set
// reports, showing the square at the click point and the corner mark on painted outputs
// when shown, else the fixture, and the fixture away from both.
func (l *liveCanvas) checkCaptures(caps []desktop.Capture, outs map[string]desktop.Output, shown bool) string {
	var bad, names []string
	for _, c := range caps {
		name := c.Output.Name
		names = append(names, name)
		if o, ok := outs[name]; !ok || o.Logical != c.Output.Logical {
			bad = append(bad, fmt.Sprintf("%s captured at %+v, the set has %+v", name, c.Output.Logical, o.Logical))
			continue
		}
		if err := uitest.CheckFullSize(c); err != nil {
			bad = append(bad, err.Error())
			continue
		}
		r := c.Output.Logical
		mark := fixtureColor
		if shown && livePainted[name] {
			mark = squareColor
		}
		for _, s := range []struct {
			at   desktop.Point
			want color.RGBA
		}{
			{liveClicks[name], mark},
			{desktop.Point{X: r.X + r.W - 10, Y: r.Y + r.H - 10}, mark},
			{desktop.Point{X: r.X + 20, Y: r.Y + 20}, fixtureColor},
		} {
			px, err := uitest.CapturePixel(c, s.at)
			if err != nil {
				bad = append(bad, err.Error())
			} else if got := c.Image.RGBAAt(px.X, px.Y); !uitest.Near(got, s.want, 8) {
				bad = append(bad, fmt.Sprintf("%s at %v is %v, want %v", name, s.at, got, s.want))
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, l.want) {
		bad = append(bad, fmt.Sprintf("captured %v, want %v", names, l.want))
	}
	return strings.Join(bad, "; ")
}

func (l *liveCanvas) presses() map[string]int {
	n := map[string]int{}
	for k, f := range l.fixtures {
		n[k] = f.presses
	}
	return n
}

// pointerDiag reports what the pointer did, for a failed wait.
func (l *liveCanvas) pointerDiag() string {
	var b strings.Builder
	caps := "no seat"
	if seat := l.display.DefaultSeat(); seat != nil {
		caps = fmt.Sprintf("seat caps %v", gdk.BaseSeat(seat).Capabilities())
	}
	b.WriteString(caps)
	for _, k := range slices.Sorted(maps.Keys(l.fixtures)) {
		f := l.fixtures[k]
		fmt.Fprintf(&b, "; fixture %s mapped %v enters %d motions %d at %v presses %d at %v",
			k, f.win.Mapped(), f.enters, f.motions, f.moved, f.presses, f.last)
		if w := l.win(k); w != nil {
			fmt.Fprintf(&b, " canvas mapped %v", w.mapped)
		}
	}
	return b.String()
}

// warmPointer creates the virtual pointer with a motion only, then waits for GTK to see
// the seat gain a pointer: on a seat that had none, a press sent before the client binds
// its wl_pointer reaches nobody.
func (l *liveCanvas) warmPointer() {
	l.t.Helper()
	l.phase("pointer warm-up")
	seat := l.display.DefaultSeat()
	if seat == nil {
		l.t.Fatal("the display has no seat")
	}
	p := liveClicks[l.want[0]]
	l.off("pointer warm-up", func(ctx context.Context) error { return l.in.Move(ctx, p) })
	l.pumpDiag("the seat to advertise a pointer", func() bool {
		return gdk.BaseSeat(seat).Capabilities().Has(gdk.SeatCapabilityPointer)
	}, l.pointerDiag)
}

func nearPoint(a, b desktop.Point) bool { return math.Abs(a.X-b.X) <= 1.5 && math.Abs(a.Y-b.Y) <= 1.5 }

// click moves the pointer onto the output's point (by way of a point beside it, so there
// is always motion) and waits for the fixture there to have it, then clicks: the fixture
// must see exactly one press, at that point, and no other fixture any.
func (l *liveCanvas) click(key string) {
	l.t.Helper()
	f := l.fixtures[key]
	p := liveClicks[key]
	o := l.outputs()[key]
	local := desktop.Point{X: p.X - o.Logical.X, Y: p.Y - o.Logical.Y}
	what := func(s string) string { return fmt.Sprintf("%s on %s at %v (local %v)", s, key, p, local) }
	l.off(what("move"), func(ctx context.Context) error {
		if err := l.in.Move(ctx, desktop.Point{X: p.X + 8, Y: p.Y + 8}); err != nil {
			return err
		}
		return l.in.Move(ctx, p)
	})
	l.pumpDiag(what("pointer over the fixture"), func() bool { return nearPoint(f.moved, local) }, l.pointerDiag)
	before := l.presses()
	l.off(what("click"), func(ctx context.Context) error {
		return l.in.Click(ctx, p, desktop.ButtonLeft, 1)
	})
	l.pumpDiag(what("fixture press"), func() bool { return f.presses > before[key] }, l.pointerDiag)
	l.idle(pressQuiet)
	for k, n := range l.presses() {
		want := before[k]
		if k == key {
			want++
		}
		if n != want {
			l.t.Errorf("%s: fixture on %s has %d presses, want %d; %s", what("click"), k, n, want, l.pointerDiag())
		}
	}
	if !nearPoint(f.last, local) {
		l.t.Errorf("%s: pressed at %v", what("click"), f.last)
	}
}

func (l *liveCanvas) clickAll() {
	l.t.Helper()
	l.phase("clicks on %v", l.want)
	l.outputs()
	for _, name := range l.want {
		l.click(name)
	}
}

// checkCapture grabs every output inside HideForCapture: no canvas may be in the frame.
// Afterwards every canvas maps again.
func (l *liveCanvas) checkCapture(scene string) {
	l.t.Helper()
	l.phase("capture %s", scene)
	outs := l.outputs()
	names := slices.Clone(l.want)
	var caps []desktop.Capture
	l.off("HideForCapture", func(ctx context.Context) error {
		return l.coord.HideForCapture(ctx, func() error {
			var err error
			caps, err = l.capture(ctx, names)
			return err
		})
	})
	l.write(scene, caps)
	if bad := l.checkCaptures(caps, outs, false); bad != "" {
		l.t.Fatalf("scene %s: a canvas was on screen during the capture: %s", scene, bad)
	}
	l.pump("canvases back after the capture", func() bool {
		for _, name := range names {
			if w := l.win(name); w == nil || !w.mapped {
				return false
			}
		}
		return true
	})
}

// checkTicks: ticks run while ticking and mapped, stop while hidden, resume on remap and
// stop when switched off.
func (l *liveCanvas) checkTicks(key string) {
	l.t.Helper()
	l.phase("ticks %s", key)
	l.set.SetTicking(key, true)
	n := l.ticks[key]
	l.pump("ticks on "+key, func() bool { return l.ticks[key] >= n+3 })
	l.show(key, false)
	n = l.ticks[key]
	l.idle(300 * time.Millisecond)
	if l.ticks[key] != n {
		l.t.Errorf("%d ticks while %s was hidden", l.ticks[key]-n, key)
	}
	l.show(key, true)
	l.pump("ticks after remapping "+key, func() bool { return l.ticks[key] >= n+3 })
	l.set.SetTicking(key, false)
	n = l.ticks[key]
	l.idle(300 * time.Millisecond)
	if l.ticks[key] != n {
		l.t.Errorf("%d ticks after ticking was switched off on %s", l.ticks[key]-n, key)
	}
}

func (l *liveCanvas) lastChange() []desktop.Output {
	if len(l.changes) == 0 {
		return nil
	}
	return l.changes[len(l.changes)-1]
}

func find(outs []desktop.Output, name string) (desktop.Output, bool) {
	for _, o := range outs {
		if o.Name == name {
			return o, true
		}
	}
	return desktop.Output{}, false
}

// checkHotplug disables HEADLESS-3: Changed drops it and everything of its canvas and
// monitor is torn down, while the others keep working. Enabled again it comes back under
// the same key with its geometry, and a new canvas on it is click-through.
func (l *liveCanvas) checkHotplug() {
	l.t.Helper()
	const key = "HEADLESS-3"
	old := l.win(key)
	if old == nil {
		l.t.Fatalf("%s has no canvas", key)
	}
	oldID := l.set.ents[key].mon.id
	p := l.platform()
	n := len(l.changes)
	l.swaymsg("output", key, "disable")
	l.pump(key+" removed", func() bool {
		_, ok := find(l.lastChange(), key)
		return len(l.changes) > n && !ok && p.mons[oldID] == nil && p.w.subs[oldID] == nil
	})
	gs := old.s.(*gtkSurface)
	if !old.dead || old.untick != nil || gs.conns != nil || gs.visible() {
		l.t.Errorf("canvas of the removed %s not torn down: dead %v, tick %v, handlers %d, visible %v",
			key, old.dead, old.untick != nil, len(gs.conns), gs.visible())
	}
	if l.set.ents[key] != nil {
		l.t.Errorf("the set still has the removed %s", key)
	}
	if err := l.set.SetVisible(key, true); !errors.Is(err, ErrUnknownOutput) {
		l.t.Errorf("SetVisible on the removed %s = %v, want ErrUnknownOutput", key, err)
	}
	l.dropFixture(key)
	l.want = slices.DeleteFunc(slices.Clone(l.want), func(s string) bool { return s == key })
	l.expect("unplugged", true)
	l.checkCapture("unplugged-hidden")
	l.clickAll()

	l.swaymsg("output", key, "enable")
	l.pump(key+" back", func() bool {
		_, ok := find(l.lastChange(), key)
		return ok
	})
	l.want = append(l.want, key)
	slices.Sort(l.want)
	if err := l.env.CheckOutputs(l.set.Outputs(), l.want); err != nil {
		l.t.Errorf("after %s came back: %v", key, err)
	}
	l.fixture(key)
	l.click(key) // control on the new fixture
	l.show(key, true)
	l.expect("replugged", true)
	l.clickAll()
}

// checkRescale sets HEADLESS-2 to scale 2: Changed reports the halved logical size, and
// the canvas follows it (the corner mark sits in the new corner).
func (l *liveCanvas) checkRescale() {
	l.t.Helper()
	const key = "HEADLESS-2"
	o := l.env.Layout[key]
	want := desktop.Rect{X: o.Logical.X, Y: o.Logical.Y, W: o.Logical.W * o.Scale / 2, H: o.Logical.H * o.Scale / 2}
	l.swaymsg("output", key, "scale", "2")
	l.pump(key+" rescaled", func() bool {
		got, ok := find(l.lastChange(), key)
		return ok && got.Logical == want && got.Scale == 2
	})
	l.expect("rescaled", true)
	l.clickAll()
}
