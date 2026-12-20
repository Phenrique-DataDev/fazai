//go:build !windows

package hud

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/gtkcss"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	imeBudget = 4 * time.Second        // one wait for GTK to react to input
	imeQuiet  = 400 * time.Millisecond // how long nothing may happen after a key that must not act
	imeStep   = 150 * time.Millisecond // settle time after a Tab whose target is not known yet
	imeOffMax = 10 * time.Second       // bound of one input, capture or file write off the GTK thread
	// imeFrames is how many frames a capture waits for after GTK took a change in. Hover
	// and focus fills have no transition: they must be final within these frames (~50ms).
	imeFrames = 3
	// imePreeditMin is how many entry pixels the preedit ("ue7", underlined) must change
	// at least; imeSameMax how many may differ once it is gone (the caret does not blink).
	imePreeditMin = 20
	imeSameMax    = 6
	// imeFillTol is per channel, for solid CSS fills. It must stay below half the smallest
	// rest-to-hover step (#fafafa to #ffffff is 5), so a hover can never pass for rest.
	imeFillTol = 2
	imeRingTol = 40 // per channel, for the 2px focus ring an outline may tint
)

// The text the IME steps compose: "a", U+00E7 by hex, U+00E3 by hex, "o".
const (
	imeCommitted = "a\u00e7"
	imeComposed  = "a\u00e7\u00e3o"
)

type imeAnswer struct {
	id    string
	allow bool
}

// imeSpy is the core behind the model: it records what the HUD asked for and answers
// nothing, so every submit and answer the test sees came from a key it sent. The model
// only calls it on the GTK thread.
type imeSpy struct {
	submits []string
	answers []imeAnswer
	cancels int
	resumes int
}

func (s *imeSpy) Submit(text string)           { s.submits = append(s.submits, text) }
func (s *imeSpy) Answer(id string, allow bool) { s.answers = append(s.answers, imeAnswer{id, allow}) }
func (s *imeSpy) Cancel()                      { s.cancels++ }
func (s *imeSpy) Resume()                      { s.resumes++ }

// TestLiveIME drives the real HUD with real keys and pointer on the private sway of
// internal/ui/testdata/live-outputs.sh (ime mode). The virtual keyboard and pointer are
// warmed up before anything maps, and the outputs must match the layout before any click.
// The HUD gets the keyboard the way it does on sway, by a click, on the output and at the
// size the layout names; every chord is sent only while GTK reports the HUD window active
// (and, while composing, the entry focused), and none after that stops being true.
//
// The entry, typed through GTK's own composer (GTK_IM_MODULE pinned to
// gtk-im-context-simple, see below): Ctrl+Shift+U starts hex input (the preedit is drawn,
// the text is not touched), Escape cancels only the composition, Return commits only it,
// and the next Return submits the exact composed text once and gives the keyboard back to
// the window the user was in.
//
// The question: when it appears no actionable widget has the keyboard (nothing, or one of
// the two inert scrollers, the capsule's clip or the detail's), and a real stray Space
// answers, cancels and resumes nothing; Tab reaches Deny with a visible ring, Tab moves to
// Allow, Shift+Tab back; hovering a button changes its fill within a few frames and moves
// no focus; Space presses the focused Deny exactly once.
//
// A test-only capture-phase key controller logs every key GTK delivers to the window, so a failure
// shows the keyval and modifiers GTK saw. The question runs even when the entry steps
// fail: they are independent. GTK is single-threaded, so everything runs in this one test
// on one locked OS thread; input, captures and file writes run on goroutines while the
// loop turns.
func TestLiveIME(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	out, ok := env.Layout[env.Focus]
	if !ok {
		t.Fatalf("focused output %q is not in the layout", env.Focus)
	}
	// Pinned for this guarded test only, before GTK initialises. GTK’s simple input method
	// supports hex composition from ordinary key events. The default input method on the
	// private sway session did not start a preedit on Ctrl+Shift+U.
	t.Setenv("GTK_IM_MODULE", "gtk-im-context-simple")
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	settings := gtk.SettingsGetDefault()
	// Frames of the entry are compared, so the caret must hold still.
	settings.SetObjectProperty("gtk-cursor-blink", false)
	t.Logf("input method: GTK_IM_MODULE=%q gtk-im-module=%q", os.Getenv("GTK_IM_MODULE"), settings.ObjectProperty("gtk-im-module"))

	css, err := gtkcss.Load(style.HUDCSS())
	if err != nil {
		t.Fatalf("HUD CSS: %v", err)
	}
	gtk.StyleContextAddProviderForDisplay(display, css, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	defer gtk.StyleContextRemoveProviderForDisplay(display, css)

	app := gtk.NewApplication("dev.fazai.HUDIMELiveTest", gio.ApplicationNonUnique)
	regCtx, regCancel := context.WithTimeout(t.Context(), imeOffMax)
	err = app.Register(regCtx)
	regCancel()
	if err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()
	spy := &imeSpy{}
	model := hudmodel.New(core.Status{State: core.StateIdle, Settings: core.DefaultSettings()}, spy, nil)
	h, err := New(app, coord, model, "top")
	if err != nil {
		t.Fatalf("hud.New: %v", err)
	}
	defer h.Close()

	o := out.Logical
	l := &imeLive{
		t: t, env: env, out: out, h: h, rest: &liveHUD{t: t, h: h, coord: coord}, spy: spy,
		in: wayland.NewInput(), screen: &wayland.Screen{},
		park: desktop.Point{X: o.X + o.W - 8, Y: o.Y + o.H - 8},
		lost: true, // no key before focusHUD has seen the HUD take the keyboard
	}
	t.Cleanup(func() {
		// Bounded: release any modifier or button the test could still hold. t.Context is
		// already cancelled here, so this has its own.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := l.in.ReleaseAll(ctx); err != nil {
			t.Errorf("release the virtual keyboard and pointer: %v", err)
		}
	})
	l.warm(display)
	l.checkOutputs()
	l.openTarget(app)
	defer l.target.Destroy()
	l.logKeys()

	imeOK := l.checkIME()
	l.reset()
	l.checkApproval()
	if spy.cancels != 0 || spy.resumes != 0 {
		t.Errorf("the HUD cancelled %d and resumed %d times; no step asks for either", spy.cancels, spy.resumes)
	}
	if !imeOK {
		t.Log("the entry steps stopped at their first failure (above); the question steps ran anyway")
	}
}

type imeLive struct {
	t      *testing.T
	env    uitest.OutputEnv
	out    desktop.Output
	h      *HUD
	rest   *liveHUD
	spy    *imeSpy
	in     *wayland.Input
	screen *wayland.Screen
	park   desktop.Point
	// target is a plain private GTK window, the window the user was working in: it holds
	// the keyboard before the HUD takes it and must get it back after every step. On an
	// empty session the HUD window stays active after it gives the keyboard up, so only
	// the target shows that the keyboard really left the HUD.
	target *gtk.Window
	keylog []string // key presses GTK delivered to the window, capture phase
	// ready is what must hold, besides the window being active, before a chord is sent
	// (the entry focused, while composing); lost latches once a chord was refused, so no
	// key follows until focusHUD sees the HUD take the keyboard again.
	ready func() bool
	lost  bool
}

// --- main loop --------------------------------------------------------------------

// wait turns the main loop until done reports true or budget runs out.
func (l *imeLive) wait(budget time.Duration, done func() bool) bool {
	// A blocking iteration needs a source that is sure to fire if nothing else does.
	wake := coreglib.TimeoutAdd(20, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(budget)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		ctx.Iteration(true)
	}
	return true
}

// idle turns the main loop for d.
func (l *imeLive) idle(d time.Duration) {
	end := time.Now().Add(d)
	l.wait(d+time.Second, func() bool { return !time.Now().Before(end) })
}

// offErr runs fn on a goroutine, bounded by the test's context and imeOffMax, while the
// main loop turns: input, captures and writes must not stall GTK's answers to the
// compositor.
func (l *imeLive) offErr(fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(l.t.Context(), imeOffMax)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	var err error
	if !l.wait(imeOffMax+5*time.Second, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	}) {
		return errors.New("did not return within its bound")
	}
	return err
}

// off is offErr for work the test cannot go on without.
func (l *imeLive) off(what string, fn func(ctx context.Context) error) {
	l.t.Helper()
	if err := l.offErr(fn); err != nil {
		l.t.Fatalf("%s: %v", what, err)
	}
}

// frames waits for n frames of the shown capsule. It reports false when no frames come,
// which happens only while the capsule is hidden.
func (l *imeLive) frames(n int) bool {
	count := 0
	id := l.h.w.capsule.AddTickCallback(func(gtk.Widgetter, gdk.FrameClocker) bool {
		count++
		return true
	})
	defer l.h.w.capsule.RemoveTickCallback(id)
	return l.wait(imeBudget, func() bool { return count >= n })
}

// --- outputs and placement -----------------------------------------------------------

// checkOutputs requires the compositor's outputs to be exactly the layout's, before any
// click: every point below is computed from the layout.
func (l *imeLive) checkOutputs() {
	l.t.Helper()
	var outs []desktop.Output
	l.off("list outputs", func(ctx context.Context) error {
		var err error
		outs, err = l.screen.Outputs(ctx)
		return err
	})
	if err := l.env.CheckOutputs(outs, l.env.Names()); err != nil {
		l.t.Fatalf("the private outputs do not match the layout: %v", err)
	}
}

// openTarget maps the focus target, a plain normal window sway tiles on the focused
// output under the HUD, and requires it to hold the keyboard before the HUD shows.
func (l *imeLive) openTarget(app *gtk.Application) {
	l.t.Helper()
	w := gtk.NewWindow()
	w.SetApplication(app)
	w.SetTitle("fazai IME focus target")
	w.SetDefaultSize(320, 200)
	w.Present()
	l.target = w
	if !l.wait(imeBudget, func() bool { return w.IsActive() && !l.h.w.win.IsActive() }) {
		l.t.Fatalf("the focus target never held the keyboard (target active %v, HUD active %v)", w.IsActive(), l.h.w.win.IsActive())
	}
}

// returned waits for the keyboard to be back in the focus target and out of the HUD,
// with the HUD no longer asking for it.
func (l *imeLive) returned() bool {
	return l.wait(imeBudget, func() bool {
		return l.target.IsActive() && !l.h.w.win.IsActive() && l.h.keyboard == layout.KeyboardNone
	})
}

// monitor is the monitor GTK has the HUD's surface on, or nil before it is placed.
func (l *imeLive) monitor() *gdk.Monitor {
	native := l.h.w.win.Widget.Native()
	if native == nil || l.h.display == nil {
		return nil
	}
	surface := native.Surface()
	if surface == nil {
		return nil
	}
	return l.h.display.MonitorAtSurface(surface)
}

// placed requires the shown HUD to be on the layout's focused output, at its size and
// scale, before anything is clicked: rect places widgets on that output.
func (l *imeLive) placed(surface string) {
	l.t.Helper()
	m := l.monitor()
	if m == nil {
		l.t.Fatalf("%s: the HUD is on no monitor", surface)
	}
	g := m.Geometry()
	got := desktop.Rect{X: float64(g.X()), Y: float64(g.Y()), W: float64(g.Width()), H: float64(g.Height())}
	if connector(m) != l.out.Name || got != l.out.Logical || m.Scale() != l.out.Scale {
		l.t.Fatalf("%s: the HUD is on %s %+v @%v, want %s %+v @%v; nothing is clicked", surface,
			connector(m), got, m.Scale(), l.out.Name, l.out.Logical, l.out.Scale)
	}
	if w, ht := l.h.output(); w != int(l.out.Logical.W) || ht != int(l.out.Logical.H) {
		l.t.Fatalf("%s: the HUD sizes itself for a %dx%d output, want %gx%g", surface, w, ht, l.out.Logical.W, l.out.Logical.H)
	}
}

// rect returns w's box in desktop logical coordinates: its bounds in the window, placed on
// the output where the layer surface sits (layout.OnMonitor).
func (l *imeLive) rect(w gtk.Widgetter) desktop.Rect {
	l.t.Helper()
	b, ok := gtk.BaseWidget(w).ComputeBounds(l.h.w.win)
	if !ok {
		l.t.Fatalf("%s has no bounds in the HUD window", imeWidgetName(w))
	}
	o := l.out.Logical
	at := layout.OnMonitor(l.h.edge, int(o.W), int(o.H), l.h.w.win.Width(), l.h.w.win.Height(), layout.Rect{W: 1, H: 1})
	if at.Empty() {
		l.t.Fatalf("the HUD window (%dx%d) has no place on %s", l.h.w.win.Width(), l.h.w.win.Height(), l.out.Name)
	}
	return desktop.Rect{
		X: o.X + float64(at.X) + float64(b.X()), Y: o.Y + float64(at.Y) + float64(b.Y()),
		W: float64(b.Width()), H: float64(b.Height()),
	}
}

// --- input ----------------------------------------------------------------------

// warm gives the headless seat a keyboard (one inert Shift tap) and a pointer (a move to
// the parking spot) before anything maps, so GTK binds both before the HUD exists.
func (l *imeLive) warm(display *gdk.Display) {
	l.t.Helper()
	seat := display.DefaultSeat()
	if seat == nil {
		l.t.Fatal("the display has no seat")
	}
	l.off("keyboard warm-up", func(ctx context.Context) error { return l.in.Keys(ctx, []string{"shift"}) })
	l.off("pointer warm-up", func(ctx context.Context) error { return l.in.Move(ctx, l.park) })
	caps := func() gdk.SeatCapabilities { return gdk.BaseSeat(seat).Capabilities() }
	if !l.wait(imeBudget, func() bool {
		c := caps()
		return c.Has(gdk.SeatCapabilityKeyboard) && c.Has(gdk.SeatCapabilityPointer)
	}) {
		l.t.Fatalf("the seat never advertised a keyboard and a pointer (capabilities %v)", caps())
	}
}

// logKeys adds a test-only capture-phase key controller to the HUD window. It sees every
// key before the entry, its input method and the HUD's own handler do, and never takes one.
func (l *imeLive) logKeys() {
	keys := gtk.NewEventControllerKey()
	keys.SetPropagationPhase(gtk.PhaseCapture)
	keys.ConnectKeyPressed(func(keyval, keycode uint, state gdk.ModifierType) bool {
		if len(l.keylog) < 256 {
			l.keylog = append(l.keylog, fmt.Sprintf("%s(0x%x) code=%d mods=%s", gdk.KeyvalName(keyval), keyval, keycode, state))
		}
		return false
	})
	l.h.w.win.AddController(keys)
}

// keysSince lists the presses GTK delivered since mark.
func (l *imeLive) keysSince(mark int) string {
	if mark >= len(l.keylog) {
		return "(none)"
	}
	return strings.Join(l.keylog[mark:], ", ")
}

// keys sends one chord, only while GTK reports the HUD window active and l.ready holds.
// A refused chord latches lost: no key is sent again until focusHUD sees the HUD take the
// keyboard back.
func (l *imeLive) keys(chord ...string) bool {
	l.t.Helper()
	name := strings.Join(chord, "+")
	if l.lost {
		return false
	}
	if !l.h.w.win.IsActive() || l.target.IsActive() || (l.ready != nil && !l.ready()) {
		l.lost = true
		l.t.Errorf("not sending %s: the HUD does not hold the keyboard where the step needs it; %s", name, l.diag())
		return false
	}
	l.off("keys "+name, func(ctx context.Context) error { return l.in.Keys(ctx, chord) })
	return true
}

// typeKeys presses each character as its own base-layout key. Keys never swaps the
// keymap, unlike Type, so a composition in progress sees plain key events.
func (l *imeLive) typeKeys(s string) bool {
	l.t.Helper()
	for _, r := range s {
		if !l.keys(string(r)) {
			return false
		}
	}
	return true
}

func (l *imeLive) move(what string, p desktop.Point) {
	l.t.Helper()
	l.off(what, func(ctx context.Context) error { return l.in.Move(ctx, p) })
}

// focusHUD checks the HUD's placement, clicks it at at, as the user does on sway to type
// into it, and waits for GTK to report the window active and ready. Keys are allowed again
// only once that holds.
func (l *imeLive) focusHUD(surface string, at desktop.Point, ready func() bool) bool {
	l.t.Helper()
	l.placed(surface)
	l.lost, l.ready = true, nil
	if !l.target.IsActive() || l.h.w.win.IsActive() {
		l.t.Errorf("%s: before the click the focus target must hold the keyboard (target active %v, HUD active %v)",
			surface, l.target.IsActive(), l.h.w.win.IsActive())
		return false
	}
	l.off("click "+surface, func(ctx context.Context) error { return l.in.Click(ctx, at, desktop.ButtonLeft, 1) })
	ok := l.wait(imeBudget, func() bool {
		return l.h.w.win.IsActive() && !l.target.IsActive() && (ready == nil || ready())
	})
	l.t.Logf("FOCUS-RESULT surface=%s focused=%v target_active=%v at=(%.1f, %.1f)", surface, ok, l.target.IsActive(), at.X, at.Y)
	if !ok {
		l.t.Errorf("%s never got GTK keyboard focus after a click at %v: %s", surface, at, l.diag())
		return false
	}
	l.lost, l.ready = false, ready
	return true
}

// --- pixels ---------------------------------------------------------------------

// imeFillStrip is a patch of a button's left padding at mid-height: fill only, clear of the
// label (12 px in) and of the rounded corners.
func imeFillStrip(r desktop.Rect) desktop.Rect {
	return desktop.Rect{X: r.X + 3, Y: r.Y + r.H/2 - 2, W: 5, H: 4}
}

// imeRingStrip is the middle logical pixel of the 2px ring band left of a button's border
// box, at mid-height where the band is straight.
func imeRingStrip(r desktop.Rect) desktop.Rect {
	return desktop.Rect{X: r.X - 1.5, Y: r.Y + r.H/2 - 1, W: 1, H: 2}
}

func imeRGBA(c style.RGB) color.RGBA { return color.RGBA{c.R, c.G, c.B, 255} }

// imeMatch counts the pixels of area in c within tol of want, out of total, and returns one
// pixel that is not, for the message.
func imeMatch(c desktop.Capture, area desktop.Rect, want color.RGBA, tol uint8) (near, total int, other color.RGBA) {
	px := uitest.CaptureRect(c, area)
	for y := px.Min.Y; y < px.Max.Y; y++ {
		for x := px.Min.X; x < px.Max.X; x++ {
			total++
			if p := c.Image.RGBAAt(x, y); uitest.Near(p, want, tol) {
				near++
			} else {
				other = p
			}
		}
	}
	return near, total, other
}

// fill checks that the button r is filled with want.
func (l *imeLive) fill(c desktop.Capture, what string, r desktop.Rect, want style.RGB) bool {
	l.t.Helper()
	near, total, other := imeMatch(c, imeFillStrip(r), imeRGBA(want), imeFillTol)
	if total == 0 || near != total {
		l.t.Errorf("%s: %d of %d fill pixels are not %s (e.g. %v), rect %v", what, total-near, total, want.Hex(), other, r)
		return false
	}
	return true
}

// ring checks that r has the focus ring (want) or not.
func (l *imeLive) ring(c desktop.Capture, what string, r desktop.Rect, want bool) bool {
	l.t.Helper()
	near, total, other := imeMatch(c, imeRingStrip(r), imeRGBA(style.HUDFocus), imeRingTol)
	switch {
	case total == 0:
		l.t.Errorf("%s: the ring band of %v is outside the capture", what, r)
		return false
	case want && near != total:
		l.t.Errorf("%s: no focus ring (%d of %d band pixels near %s, e.g. %v)", what, near, total, style.HUDFocus.Hex(), other)
		return false
	case !want && near != 0:
		l.t.Errorf("%s: a focus ring is drawn (%d of %d band pixels near %s)", what, near, total, style.HUDFocus.Hex())
		return false
	}
	return true
}

// grab captures the HUD's output once imeFrames frames have passed. ok is false only when
// the capsule is not showing (no frames come). The capture must be of the layout's output,
// at its scale and place, and full size.
func (l *imeLive) grab(scene string) (desktop.Capture, bool) {
	l.t.Helper()
	if !l.h.w.win.Visible() || !l.frames(imeFrames) {
		return desktop.Capture{}, false
	}
	var c desktop.Capture
	l.off("capture "+scene, func(ctx context.Context) error {
		var err error
		c, err = l.screen.Capture(ctx, l.out.Name)
		return err
	})
	if c.Output.Name != l.out.Name || c.Output.Scale != l.out.Scale || c.Output.Logical != l.out.Logical {
		l.t.Fatalf("%s: captured %s %+v @%v, want %s %+v @%v", scene,
			c.Output.Name, c.Output.Logical, c.Output.Scale, l.out.Name, l.out.Logical, l.out.Scale)
	}
	if err := uitest.CheckFullSize(c); err != nil {
		l.t.Fatalf("%s: %v", scene, err)
	}
	return c, true
}

// mustGrab is grab for steps that need the capsule shown.
func (l *imeLive) mustGrab(scene string) desktop.Capture {
	l.t.Helper()
	c, ok := l.grab(scene)
	if !ok {
		l.t.Fatalf("%s: the HUD is not showing: %s", scene, l.diag())
	}
	return c
}

// save writes c for live-outputs.sh to export, off the GTK thread.
func (l *imeLive) save(scene string, c desktop.Capture) {
	l.t.Helper()
	if err := l.offErr(func(context.Context) error { return uitest.WriteCapture(l.env.Dir, scene, c) }); err != nil {
		l.t.Errorf("write %s: %v", scene, err)
	}
}

// diff counts the pixels of r that differ between a and b.
func (l *imeLive) diff(a, b desktop.Capture, r desktop.Rect) int {
	l.t.Helper()
	n, err := uitest.DiffPixels(a.Image, b.Image, uitest.CaptureRect(a, r), 8)
	if err != nil {
		l.t.Fatalf("diff %v: %v", r, err)
	}
	return n
}

// --- diagnostics -------------------------------------------------------------------

// imeSame reports whether a and b are the same GTK object, not merely the same type.
func imeSame(a, b gtk.Widgetter) bool {
	if a == nil || b == nil {
		return false
	}
	return coreglib.BaseObject(a).Native() == coreglib.BaseObject(b).Native()
}

func imeWidgetName(w gtk.Widgetter) string {
	if w == nil {
		return "nothing"
	}
	name := fmt.Sprintf("%T", w)
	if cls := gtk.BaseWidget(w).CSSClasses(); len(cls) > 0 {
		name += "." + strings.Join(cls, ".")
	}
	if b, ok := w.(*gtk.Button); ok {
		name += "(" + b.Label() + ")"
	}
	return name
}

func (l *imeLive) diag() string {
	v := l.h.model.View()
	last := max(0, len(l.keylog)-12)
	target := false
	if l.target != nil {
		target = l.target.IsActive()
	}
	return fmt.Sprintf("entry %q, entry open %v, scene entry %v, keyboard %v, HUD active %v, target active %v, focus %s, submits %q, answers %v, cancels %d, resumes %d, last keys GTK saw: %s",
		l.h.w.entry.Text(), v.EntryOpen, l.h.scene.Entry, l.h.keyboard, l.h.w.win.IsActive(), target, imeWidgetName(l.h.w.win.Focus()),
		l.spy.submits, l.spy.answers, l.spy.cancels, l.spy.resumes, l.keysSince(last))
}

// --- the entry ---------------------------------------------------------------------

// checkIME runs the entry steps in order and stops at the first failure, which it reports
// with the state, the keys GTK saw and a frame, if the capsule still shows.
func (l *imeLive) checkIME() bool {
	t := l.t
	entry := l.h.w.entry
	failed := false
	fail := func(format string, args ...any) bool {
		t.Helper()
		if !failed {
			failed = true
			t.Errorf("IME: %s; %s", fmt.Sprintf(format, args...), l.diag())
			if c, ok := l.grab("ime-failed"); ok {
				l.save("ime-failed", c)
			}
		}
		return false
	}
	// A refused chord has already been reported by keys.
	refused := func() bool { failed = true; return false }

	t.Log("STEP the entry opens and takes the keyboard on a click")
	if !l.h.model.OpenEntry() {
		return fail("the model refused to open the entry")
	}
	l.h.Refresh()
	l.rest.settle(nil)
	if !l.h.scene.Entry || l.h.scene.Keyboard != layout.KeyboardOnDemand {
		return fail("the entry scene does not ask for the keyboard")
	}
	er := l.rect(entry)
	focused := func() bool { return entry.StateFlags().Has(gtk.StateFlagFocusWithin) }
	if !l.focusHUD("entry", desktop.Point{X: er.X + er.W/2, Y: er.Y + er.H/2}, focused) {
		return refused()
	}

	t.Log("STEP a plain key types into the entry")
	if !l.keys("a") {
		return refused()
	}
	if !l.wait(imeBudget, func() bool { return entry.Text() == "a" }) {
		return fail("typed a, the entry holds %q", entry.Text())
	}
	plain := l.mustGrab("ime-plain")

	t.Log("STEP Ctrl+Shift+U e7 composes without touching the text")
	mark := len(l.keylog)
	if !l.keys("ctrl", "shift", "u") || !l.typeKeys("e7") {
		return refused()
	}
	l.idle(imeQuiet)
	if got := entry.Text(); got != "a" {
		return fail("after Ctrl+Shift+U e7 the entry holds %q, want \"a\" with the composition in preedit (GTK's composer starts hex input only on keyval U with Ctrl+Shift held); keys GTK saw: %s", got, l.keysSince(mark))
	}
	if len(l.spy.submits) != 0 || !l.h.model.View().EntryOpen {
		return fail("composing submitted or closed the entry")
	}
	pre := l.mustGrab("ime-preedit")
	l.save("ime-preedit", pre)
	if n := l.diff(plain, pre, er); n < imePreeditMin {
		return fail("no visible preedit: %d entry pixels changed, want at least %d; keys GTK saw: %s", n, imePreeditMin, l.keysSince(mark))
	}

	t.Log("STEP Escape cancels the composition only")
	mark = len(l.keylog)
	if !l.keys("esc") {
		return refused()
	}
	l.idle(imeQuiet)
	switch {
	case !l.h.model.View().EntryOpen || !l.h.scene.Entry:
		return fail("Escape closed the entry instead of cancelling the composition; keys GTK saw: %s", l.keysSince(mark))
	case entry.Text() != "a":
		return fail("Escape left %q in the entry, want \"a\"", entry.Text())
	case len(l.spy.submits) != 0:
		return fail("Escape submitted")
	case !l.h.w.win.IsActive() || l.target.IsActive() || !focused():
		return fail("Escape moved the keyboard off the entry")
	}
	if n := l.diff(plain, l.mustGrab("ime-cancelled"), er); n > imeSameMax {
		return fail("the preedit is still drawn after Escape: %d entry pixels differ from the plain entry", n)
	}

	t.Log("STEP Return commits the composition only")
	mark = len(l.keylog)
	if !l.keys("ctrl", "shift", "u") || !l.typeKeys("e7") || !l.keys("return") {
		return refused()
	}
	if !l.wait(imeBudget, func() bool { return entry.Text() == imeCommitted }) {
		return fail("Return after Ctrl+Shift+U e7 left %q, want %q; keys GTK saw: %s", entry.Text(), imeCommitted, l.keysSince(mark))
	}
	l.idle(imeQuiet)
	if len(l.spy.submits) != 0 || !l.h.model.View().EntryOpen {
		return fail("the Return that committed the composition also submitted or closed the entry")
	}

	t.Log("STEP a second composition and a plain key complete the text")
	if !l.keys("ctrl", "shift", "u") || !l.typeKeys("e3") || !l.keys("return") || !l.keys("o") {
		return refused()
	}
	if !l.wait(imeBudget, func() bool { return entry.Text() == imeComposed }) {
		return fail("the entry holds %q, want %q", entry.Text(), imeComposed)
	}
	if len(l.spy.submits) != 0 {
		return fail("composing submitted")
	}
	l.save("ime-composed", l.mustGrab("ime-composed"))

	t.Log("STEP the next Return submits the exact text once and gives the keyboard back")
	if !l.keys("return") {
		return refused()
	}
	if !l.wait(imeBudget, func() bool { return len(l.spy.submits) > 0 }) {
		return fail("Return did not submit")
	}
	l.idle(2 * imeQuiet)
	if !slices.Equal(l.spy.submits, []string{imeComposed}) {
		return fail("submitted %q, want exactly [%q] once", l.spy.submits, imeComposed)
	}
	if l.h.model.View().EntryOpen {
		return fail("the entry stayed open after submitting")
	}
	if !l.returned() {
		return fail("the keyboard did not go back to the focus target after submitting")
	}
	return true
}

// reset closes whatever the entry steps left open and waits for the keyboard to go, so
// the question starts from a HUD that does not hold it. No key is sent until the
// question's own click.
func (l *imeLive) reset() {
	l.t.Helper()
	l.lost, l.ready = true, nil
	if l.h.model.View().EntryOpen {
		l.h.model.CloseEntry()
		l.h.Refresh()
	}
	if !l.returned() {
		l.t.Errorf("the keyboard did not go back to the focus target after the entry closed: %s", l.diag())
	}
	l.move("park the pointer", l.park)
	l.idle(imeQuiet)
	if !l.target.IsActive() || l.h.w.win.IsActive() {
		l.t.Errorf("parking the pointer moved the keyboard: %s", l.diag())
	}
}

// --- the question ------------------------------------------------------------------

func (l *imeLive) checkApproval() {
	t := l.t
	const id = "ap-ime"
	m := l.h.model

	t.Log("STEP a question takes the keyboard on a click without focusing an action")
	m.Apply(core.Event{Kind: core.EvState, State: core.StateWaiting, Turn: 1})
	m.Apply(core.Event{Kind: core.EvApprovalRequested, Turn: 1, Approval: &core.Approval{
		ID: id, StepID: "step-ime", Title: "Star this repository?",
		Detail: "Click “Star” on github.com/nathabonfim59/fazai", Risk: "Changes something on your GitHub account",
		Expires: time.Now().Add(5 * time.Minute),
	}})
	l.h.Refresh()
	l.rest.settle(nil)
	if !l.h.scene.Approval.Enabled || l.h.scene.Approval.ID != id || l.h.w.deny == nil || l.h.w.allow == nil {
		t.Fatalf("the question is not live on the HUD: %s", l.diag())
	}
	deny, allow := l.h.w.deny, l.h.w.allow
	// The header's left rail (lead mark and state label) is inert: clear of Deny, Allow
	// and the close box at the right end.
	hr := l.rect(l.h.w.header)
	rail := desktop.Point{X: hr.X + 20, Y: hr.Y + hr.H/2}
	if !l.focusHUD("approval", rail, nil) {
		return
	}
	f := l.h.w.win.Focus()
	inert := ""
	switch {
	case f == nil:
		inert = "nothing"
	case imeSame(f, l.h.w.clip):
		inert = "the capsule's clip"
	case imeSame(f, l.h.w.detailScroll):
		inert = "the detail's scroller"
	}
	t.Logf("fresh question focus: %s (%s)", imeWidgetName(f), cmp.Or(inert, "not inert"))
	var actionable []string
	for _, b := range []*gtk.Button{deny, allow, l.h.w.close, l.h.w.stop, l.h.w.resume, l.h.w.expand} {
		if b.HasFocus() {
			actionable = append(actionable, imeWidgetName(b))
		}
	}
	if l.h.w.entry.StateFlags().Has(gtk.StateFlagFocusWithin) {
		actionable = append(actionable, "the entry")
	}
	// Nothing, or a scroller that only scrolls, identified as one of the HUD's own two: no
	// actionable widget, and no other target.
	if inert == "" || len(actionable) > 0 {
		t.Errorf("a new question may focus nothing or an inert scroller (the capsule's clip or the detail's) only, so a stray Space presses no button; focus is on %s (actionable focused: %v)",
			imeWidgetName(f), actionable)
	}

	t.Log("STEP a real Space before any Tab answers, cancels and resumes nothing")
	answers, cancels, resumes := len(l.spy.answers), l.spy.cancels, l.spy.resumes
	if !l.keys("space") {
		t.Errorf("the stray Space was not sent, so the fresh question is unproven: %s", l.diag())
	} else {
		l.idle(imeQuiet)
		v := m.View()
		if len(l.spy.answers) != answers || l.spy.cancels != cancels || l.spy.resumes != resumes ||
			!v.HasApproval || v.Approval.Answered || !l.h.scene.Approval.Enabled {
			t.Errorf("a Space before any Tab acted: answers %v, cancels %d, resumes %d, question live %v, answered %v; focus %s",
				l.spy.answers, l.spy.cancels, l.spy.resumes, v.HasApproval, v.Approval.Answered, imeWidgetName(l.h.w.win.Focus()))
		}
		t.Logf("focus after the stray Space: %s", imeWidgetName(l.h.w.win.Focus()))
	}

	dr, ar := l.rect(deny), l.rect(allow)
	rest := l.mustGrab("ime-approval")
	l.save("ime-approval", rest)
	if !l.fill(rest, "Deny at rest", dr, style.HUDButton) || !l.fill(rest, "Allow at rest", ar, style.HUDPrimaryFill) {
		t.Errorf("the button rects do not land on the button fills (Deny %v, Allow %v, window %dx%d on %s %v): the pixel checks below are unreliable",
			dr, ar, l.h.w.win.Width(), l.h.w.win.Height(), l.out.Name, l.out.Logical)
	}
	l.ring(rest, "Deny at rest", dr, false)
	l.ring(rest, "Allow at rest", ar, false)

	t.Log("STEP Tab reaches Deny with a visible focus ring")
	var chain []string
	for i := 0; i < 8 && !deny.HasFocus(); i++ {
		if !l.keys("tab") {
			break
		}
		l.idle(imeStep)
		chain = append(chain, imeWidgetName(l.h.w.win.Focus()))
	}
	t.Logf("Tab chain from the fresh question: %s", strings.Join(chain, " -> "))
	if !deny.HasFocus() {
		t.Errorf("Tab never focused Deny (chain %s): %s", strings.Join(chain, " -> "), l.diag())
	} else {
		if !deny.HasVisibleFocus() {
			t.Errorf("Deny has the focus after Tab but no visible focus")
		}
		c := l.mustGrab("ime-deny-focus")
		l.save("ime-deny-focus", c)
		l.ring(c, "Deny focused by Tab", dr, true)
		l.ring(c, "Allow while Deny is focused", ar, false)

		t.Log("STEP Tab moves to Allow")
		if l.keys("tab") {
			if !l.wait(imeBudget, allow.HasFocus) {
				t.Errorf("Tab from Deny focused %s, want Allow", imeWidgetName(l.h.w.win.Focus()))
			} else {
				c := l.mustGrab("ime-allow-focus")
				l.ring(c, "Allow focused by Tab", ar, true)
				l.ring(c, "Deny after Tab left it", dr, false)
			}
		}

		t.Log("STEP Shift+Tab moves back to Deny")
		mark := len(l.keylog)
		if l.keys("shift", "tab") && !l.wait(imeBudget, deny.HasFocus) {
			t.Errorf("Shift+Tab focused %s, want Deny; keys GTK saw: %s", imeWidgetName(l.h.w.win.Focus()), l.keysSince(mark))
			// Forward again, so Space can still be checked on Deny.
			for i := 0; i < 8 && !deny.HasFocus(); i++ {
				if !l.keys("tab") {
					break
				}
				l.idle(imeStep)
			}
		}
	}

	t.Log("STEP hover changes the fill at once and moves no focus")
	if uitest.Near(imeRGBA(style.HUDPrimaryFill), imeRGBA(style.HUDPrimaryHover), imeFillTol) ||
		uitest.Near(imeRGBA(style.HUDButton), imeRGBA(style.HUDSelected), imeFillTol) {
		t.Errorf("hover fills are within the fill tolerance of rest fills: primary %s/%s, button %s/%s",
			style.HUDPrimaryFill.Hex(), style.HUDPrimaryHover.Hex(), style.HUDButton.Hex(), style.HUDSelected.Hex())
	}
	denyFocused := deny.HasFocus()
	l.hover("Allow", allow, ar)
	c := l.mustGrab("ime-allow-hover")
	l.save("ime-allow-hover", c)
	l.fill(c, "Allow under the pointer", ar, style.HUDPrimaryHover)
	l.fill(c, "Deny while Allow is hovered", dr, style.HUDButton)
	l.contrast(rest, c, "Allow", ar, style.HUDPrimaryFill, style.HUDPrimaryHover)
	if !m.View().Hovered {
		t.Errorf("the capsule did not report the pointer over it")
	}
	if denyFocused {
		if !deny.HasFocus() {
			t.Errorf("hovering Allow moved the focus to %s", imeWidgetName(l.h.w.win.Focus()))
		}
		l.ring(c, "Deny focus while Allow is hovered", dr, true)
	}
	l.hover("Deny", deny, dr)
	c = l.mustGrab("ime-deny-hover")
	l.fill(c, "Deny under the pointer", dr, style.HUDSelected)
	l.fill(c, "Allow after the pointer left it", ar, style.HUDPrimaryFill)
	l.contrast(rest, c, "Deny", dr, style.HUDButton, style.HUDSelected)
	// Off the buttons onto the header rail: the pointer stays on the capsule, so it never
	// crosses into another window while the HUD holds the keyboard.
	l.move("pointer to the header rail", rail)
	if !l.wait(imeBudget, func() bool {
		return !deny.StateFlags().Has(gtk.StateFlagPrelight) && !allow.StateFlags().Has(gtk.StateFlagPrelight)
	}) {
		t.Errorf("the button hover did not end after the pointer left the buttons")
	}
	c = l.mustGrab("ime-unhovered")
	l.fill(c, "Deny after the pointer left", dr, style.HUDButton)
	l.fill(c, "Allow after the pointer left", ar, style.HUDPrimaryFill)

	t.Log("STEP Space presses the focused Deny once")
	if !deny.HasFocus() {
		t.Errorf("Deny is not focused (%s): Space on Deny cannot be checked", imeWidgetName(l.h.w.win.Focus()))
	} else if submits := len(l.spy.submits); l.keys("space") {
		if !l.wait(imeBudget, func() bool { return len(l.spy.answers) > 0 }) {
			t.Errorf("Space on the focused Deny answered nothing: %s", l.diag())
		} else {
			l.idle(imeQuiet)
			if want := []imeAnswer{{id, false}}; !slices.Equal(l.spy.answers, want) || len(l.spy.submits) != submits {
				t.Errorf("Space answered %v (submits %q), want exactly one deny of %s", l.spy.answers, l.spy.submits, id)
			}
		}
	}
	l.lost, l.ready = true, nil

	// The core resolves the question; the HUD must then give the keyboard back.
	allowed := false
	m.Apply(core.Event{Kind: core.EvApprovalResolved, Turn: 1, Approval: &core.Approval{ID: id, Allowed: &allowed}})
	m.Apply(core.Event{Kind: core.EvState, State: core.StateDone, Turn: 1})
	l.h.Refresh()
	if !l.returned() {
		t.Errorf("the keyboard did not go back to the focus target after the question was resolved: %s", l.diag())
	}
	l.move("park the pointer", l.park)
	if !l.wait(imeBudget, func() bool { return !m.View().Hovered }) {
		t.Errorf("the capsule still reports the pointer after it left")
	}
	if !l.target.IsActive() || l.h.w.win.IsActive() {
		t.Errorf("parking the pointer moved the keyboard: %s", l.diag())
	}
}

// contrast proves one hover change exactly: at the middle of the fill strip the rest
// frame shows from and the hovered frame to (within imeFillTol), and the measured
// contrast between the two pixels is the tokens' own. Both ratios are logged.
func (l *imeLive) contrast(rest, hovered desktop.Capture, what string, r desktop.Rect, from, to style.RGB) {
	l.t.Helper()
	px := uitest.CaptureRect(rest, imeFillStrip(r))
	if px.Empty() {
		l.t.Errorf("%s: the fill strip of %v is outside the capture", what, r)
		return
	}
	at := image.Pt(px.Min.X+px.Dx()/2, px.Min.Y+px.Dy()/2)
	a, b := rest.Image.RGBAAt(at.X, at.Y), hovered.Image.RGBAAt(at.X, at.Y)
	got := uitest.ContrastRatio(imeNRGBA(a), imeNRGBA(b))
	want := uitest.ContrastRatio(imeNRGBA(imeRGBA(from)), imeNRGBA(imeRGBA(to)))
	l.t.Logf("HOVER-CONTRAST %s rest %v hover %v measured %.4f tokens %s->%s %.4f", what, a, b, got, from.Hex(), to.Hex(), want)
	if !uitest.Near(a, imeRGBA(from), imeFillTol) || !uitest.Near(b, imeRGBA(to), imeFillTol) || got <= 1 || math.Abs(got-want) > 0.01 {
		l.t.Errorf("%s hover is not the token change %s -> %s: measured %v -> %v, contrast %.4f, want %.4f",
			what, from.Hex(), to.Hex(), a, b, got, want)
	}
}

// imeNRGBA reads an opaque capture pixel as the non-premultiplied colour it is.
func imeNRGBA(c color.RGBA) color.NRGBA { return color.NRGBA{c.R, c.G, c.B, c.A} }

// hover moves the pointer onto the button's fill strip and waits for GTK to mark it.
func (l *imeLive) hover(name string, b *gtk.Button, r desktop.Rect) {
	l.t.Helper()
	s := imeFillStrip(r)
	p := desktop.Point{X: s.X + s.W/2, Y: s.Y + s.H/2}
	l.move("pointer to "+name, p)
	if !l.wait(imeBudget, func() bool { return b.StateFlags().Has(gtk.StateFlagPrelight) }) {
		l.t.Errorf("%s never saw the pointer at %v", name, p)
	}
}

// TestIMEPixelHelpers pins the sampling geometry the live steps rely on, on a synthetic
// scale-2 capture of an output offset from the origin: the fill strip lands on the button's
// padding, the ring strip on the 2px band just left of it, and a rect off by a few logical
// pixels no longer matches.
func TestIMEPixelHelpers(t *testing.T) {
	out := desktop.Output{Name: "T-1", Logical: desktop.Rect{X: 100, Y: 0, W: 40, H: 20}, Scale: 2}
	button := desktop.Rect{X: 110, Y: 5, W: 20, H: 10}
	paint := func(ring bool) desktop.Capture {
		img := image.NewRGBA(image.Rect(0, 0, 80, 40))
		set := func(x0, y0, x1, y1 int, c color.RGBA) {
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					img.SetRGBA(x, y, c)
				}
			}
		}
		set(0, 0, 80, 40, color.RGBA{0, 0, 0, 255})
		if ring {
			set(16, 6, 64, 34, imeRGBA(style.HUDFocus)) // box-shadow: 2 logical px all round
		}
		set(20, 10, 60, 30, imeRGBA(style.HUDButton)) // the border box, logical 110,5 20x10
		return desktop.Capture{Output: out, Image: img}
	}
	all := func(c desktop.Capture, area desktop.Rect, want style.RGB) bool {
		near, total, _ := imeMatch(c, area, imeRGBA(want), imeFillTol)
		return total > 0 && near == total
	}
	none := func(c desktop.Capture, area desktop.Rect, want style.RGB) bool {
		near, total, _ := imeMatch(c, area, imeRGBA(want), imeFillTol)
		return total > 0 && near == 0
	}
	ringed, bare := paint(true), paint(false)
	if !all(ringed, imeFillStrip(button), style.HUDButton) {
		t.Error("the fill strip does not land on the button fill")
	}
	if !all(ringed, imeRingStrip(button), style.HUDFocus) {
		t.Error("the ring strip does not land on the focus ring")
	}
	if !none(bare, imeRingStrip(button), style.HUDFocus) {
		t.Error("the ring strip finds a ring that is not drawn")
	}
	right := button
	right.X += 2
	if !none(ringed, imeRingStrip(right), style.HUDFocus) {
		t.Error("a rect 2px right of the button still finds the ring: the strip is not tight to the edge")
	}
	left := button
	left.X -= 4
	if all(ringed, imeFillStrip(left), style.HUDButton) {
		t.Error("a rect 4px left of the button still matches its fill: the strip is too loose")
	}
	if uitest.Near(imeRGBA(style.HUDFocus), imeRGBA(style.HUDButton), imeRingTol) {
		t.Errorf("the focus ring %s is within the ring tolerance of the button fill %s", style.HUDFocus.Hex(), style.HUDButton.Hex())
	}
}
