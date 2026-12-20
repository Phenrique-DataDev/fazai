//go:build !windows

package ui

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/ui/layershell"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	ovBudget   = 8 * time.Second       // one bounded wait: a settle, a restore, a tool or swaymsg call
	ovPoll     = 20 * time.Millisecond // pacing between polled captures
	minChanged = 4                     // pixels that must differ in a region for it to count as drawn
)

// The synthetic desktop: every output's fixture paints the top bgSplit of its height light and
// the rest dark, so outlines, dimming and pulses must show over both.
var (
	bgLight = color.RGBA{205, 205, 205, 255}
	bgDark  = color.RGBA{40, 44, 52, 255}
)

const bgSplit = 0.6

// TestLiveOverlay proves the click-through overlay end to end on the private three-output sway
// of internal/ui/testdata/live-outputs.sh (overlay mode). The real GTK loop runs App.Run with a
// test controller; everything else goes through the public App.Overlay and Show("hud"), and
// through the backend's own tools (screenshot, annotate, click, clear_annotations) with the real
// private wayland.Screen for captures and desktop/fake Input, so no input reaches any desktop.
//
// Every expectation is a full-size capture compared exactly with an earlier one: the fixture
// background, the HUD, and what was drawn. Where shapes must appear comes from the backend's
// grounding (the core.Annotation and pulse point it handed the overlay), never from the scene's
// geometry. Clean frames are only checked on outputs proven to show something just before.
func TestLiveOverlay(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	l := &liveOverlay{t: t, env: env, screen: &wayland.Screen{}, want: env.Names()}
	l.roles()

	l.ctl = newTestController(core.Status{
		State:        core.StateIdle,
		Conversation: core.Conversation{ID: "live-overlay"},
		Settings:     core.DefaultSettings(),
	})
	l.app = NewApp()
	l.ov = &recOverlay{Overlay: l.app.Overlay(), pulses: make(chan pulseRec, 8)}
	stop := startTestApp(t, l.app, l.ctl, true)
	t.Cleanup(func() {
		if !l.dropped {
			if err := l.onMain("destroy fixtures", l.dropFixtures); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})

	// Activation barrier: the HUD is registered with the capture coordinator once this returns.
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	if err := l.ov.HideForCapture(ctx, func() error { return nil }); err != nil {
		cancel()
		t.Fatalf("activation barrier: %v", err)
	}
	cancel()

	outs := l.outputs()
	l.in = &gateInput{Input: &fake.Input{Layout: outs}, clicks: make(chan clickRec, 8)}
	reg, err := tools.New(tools.Dependencies{Screen: l.screen, Input: l.in, Overlay: l.ov})
	if err != nil {
		t.Fatalf("tools.New: %v", err)
	}
	l.reg = reg

	bg := l.background()
	hud := l.showHUD(bg)
	seam := l.seams(hud)
	l.screenshotsClean(bg, seam)
	shown, dimmed := l.fiveKinds(seam)
	l.ttl(shown)
	l.pulseBeforeClick(bg, shown)

	l.requireShown(bg, shown)
	l.nestedHide(bg, shown)
	l.overlappingHides(bg, shown)
	l.failingHide(bg, shown)
	latest := l.latestAfterRelease(bg, shown)
	l.unplugDuringHide(bg, latest)
	l.clear(bg, hud, dimmed)
	l.turnEndClears(bg)

	if err := l.onMain("destroy fixtures", l.dropFixtures); err != nil {
		t.Fatal(err)
	}
	l.dropped = true
	if err := stop(); err != nil {
		t.Fatalf("App.Run: %v", err)
	}
}

type frames map[string]desktop.Capture

type liveOverlay struct {
	t      *testing.T
	env    uitest.OutputEnv
	screen *wayland.Screen
	app    *App
	ctl    *testController
	ov     *recOverlay
	in     *gateInput
	reg    *tools.Registry

	want             []string // the outputs every capture must cover, exactly, sorted
	focus, neg, side desktop.Output
	shots            map[string]image.Point // size of the last tool screenshot per output
	shapes           map[string]annRec      // by role, for later checks and clears
	fixtures         []*gtk.Window          // GTK thread only
	dropped          bool                   // fixtures destroyed while the loop still ran
}

// roles picks the outputs from the layout: the focused one (HiDPI), the one left of it with a
// negative origin at scale 1 (the cheap one the pulse is timed on), and the one right of it.
func (l *liveOverlay) roles() {
	l.t.Helper()
	l.focus = l.env.Layout[l.env.Focus]
	f := l.focus.Logical
	for _, o := range l.env.Layout {
		switch {
		case o.Logical.X+o.Logical.W == f.X && o.Logical.X < 0:
			l.neg = o
		case o.Logical.X == f.X+f.W:
			l.side = o
		}
	}
	if len(l.env.Layout) != 3 || l.neg.Name == "" || l.side.Name == "" {
		l.t.Fatalf("layout %v needs a negative-origin output left of %s and one right of it", l.env.Layout, l.focus.Name)
	}
	if !(l.focus.Scale > 1) || l.neg.Scale != 1 {
		l.t.Fatalf("layout needs a HiDPI focused output and a scale-1 left one, got %v and %v", l.focus.Scale, l.neg.Scale)
	}
	l.shots = map[string]image.Point{}
	l.shapes = map[string]annRec{}
}

// --- recording seams ------------------------------------------------------------------------

type annRec struct {
	id string
	a  core.Annotation
}

type pulseRec struct {
	p    desktop.Point
	kind core.PulseKind
	at   time.Time
}

// recOverlay forwards to the App's overlay and records what the backend handed it.
type recOverlay struct {
	core.Overlay
	mu     sync.Mutex
	anns   []annRec
	pulses chan pulseRec
}

func (r *recOverlay) Annotate(a core.Annotation) string {
	id := r.Overlay.Annotate(a)
	r.mu.Lock()
	r.anns = append(r.anns, annRec{id: id, a: a})
	r.mu.Unlock()
	return id
}

func (r *recOverlay) Pulse(p desktop.Point, kind core.PulseKind) {
	select {
	case r.pulses <- pulseRec{p: p, kind: kind, at: time.Now()}:
	default:
	}
	r.Overlay.Pulse(p, kind)
}

func (r *recOverlay) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.anns)
}

func (r *recOverlay) since(n int) []annRec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.anns[n:])
}

type clickRec struct {
	p  desktop.Point
	at time.Time
}

// gateInput is desktop/fake Input that also reports when each click is about to be sent.
type gateInput struct {
	*fake.Input
	clicks chan clickRec
}

func (g *gateInput) Click(ctx context.Context, p desktop.Point, b desktop.Button, n int) error {
	select {
	case g.clicks <- clickRec{p: p, at: time.Now()}:
	default:
	}
	return g.Input.Click(ctx, p, b, n)
}

// --- GTK, captures and tools -------------------------------------------------------------------

// onMain runs fn on the GTK loop of App.Run and waits for it, bounded.
func (l *liveOverlay) onMain(what string, fn func() error) error {
	done := make(chan error, 1)
	glib.IdleAdd(func() { done <- fn() })
	select {
	case err := <-done:
		return err
	case <-time.After(ovBudget):
		return fmt.Errorf("%s: the GTK loop did not run it within %v", what, ovBudget)
	}
}

func (l *liveOverlay) dropFixtures() error {
	for _, w := range l.fixtures {
		w.Destroy()
	}
	l.fixtures = nil
	return nil
}

// addFixtures puts one opaque bottom-layer surface on every GDK monitor: the synthetic desktop.
// They are not registered with the capture coordinator, so they stay while fazai hides.
func (l *liveOverlay) addFixtures() error {
	display := gdk.DisplayGetDefault()
	if display == nil {
		return errors.New("no default GDK display")
	}
	list := display.Monitors()
	var names []string
	for i := uint(0); i < list.NItems(); i++ {
		obj := list.Item(i)
		if obj == nil {
			continue
		}
		m := &gdk.Monitor{Object: obj}
		names = append(names, m.Connector())
		w := gtk.NewWindow()
		area := gtk.NewDrawingArea()
		area.SetDrawFunc(paintBackground)
		w.SetChild(area)
		layershell.Init(w, "fazai-overlay-fixture")
		layershell.SetLayer(w, layershell.LayerBottom)
		for _, e := range []layershell.Edge{layershell.EdgeLeft, layershell.EdgeRight, layershell.EdgeTop, layershell.EdgeBottom} {
			layershell.Anchor(w, e, true)
		}
		layershell.SetKeyboard(w, layershell.KeyboardNone)
		layershell.SetMonitor(w, m)
		w.SetVisible(true)
		l.fixtures = append(l.fixtures, w)
	}
	slices.Sort(names)
	if !slices.Equal(names, l.want) {
		return fmt.Errorf("GDK monitors %v, want %v", names, l.want)
	}
	return nil
}

func paintBackground(_ *gtk.DrawingArea, cr *cairo.Context, w, h int) {
	split := float64(h) * bgSplit
	for _, band := range []struct {
		c    color.RGBA
		y, h float64
	}{{bgLight, 0, split}, {bgDark, split, float64(h) - split}} {
		cr.SetSourceRGB(float64(band.c.R)/255, float64(band.c.G)/255, float64(band.c.B)/255)
		cr.Rectangle(0, band.y, float64(w), band.h)
		cr.Fill()
	}
}

// outputs lists the compositor's outputs and fails unless they are exactly l.want at their
// layout geometry.
func (l *liveOverlay) outputs() []desktop.Output {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	outs, err := l.screen.Outputs(ctx)
	if err == nil {
		err = l.env.CheckOutputs(outs, l.want)
	}
	if err != nil {
		l.t.Fatalf("outputs: %v", err)
	}
	return outs
}

// grab checks that the live outputs are exactly set, then captures names (a subset of set) at
// full size and layout geometry.
func (l *liveOverlay) grab(ctx context.Context, set, names []string) (frames, error) {
	for _, n := range names {
		if !slices.Contains(set, n) {
			return nil, fmt.Errorf("capture of %s outside the output set %v", n, set)
		}
	}
	outs, err := l.screen.Outputs(ctx)
	if err != nil {
		return nil, err
	}
	if err := l.env.CheckOutputs(outs, set); err != nil {
		return nil, err
	}
	fr := frames{}
	for _, name := range names {
		c, err := l.screen.Capture(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("capture %s: %w", name, err)
		}
		if err := l.env.CheckOutputs([]desktop.Output{c.Output}, []string{name}); err != nil {
			return nil, fmt.Errorf("capture %s: %w", name, err)
		}
		if err := uitest.CheckFullSize(c); err != nil {
			return nil, err
		}
		fr[name] = c
	}
	return fr, nil
}

func (l *liveOverlay) captureAll() frames {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	fr, err := l.grab(ctx, l.want, l.want)
	if err != nil {
		l.t.Fatal(err)
	}
	return fr
}

// waitFrames polls captures until check passes on two identical consecutive frames, so a
// scene is judged only once it has settled.
func (l *liveOverlay) waitFrames(what string, check func(frames) string) frames {
	l.t.Helper()
	deadline := time.Now().Add(ovBudget)
	var prev frames
	last := "no capture"
	for {
		cur := l.captureAll()
		if bad := check(cur); bad != "" {
			last, prev = bad, nil
		} else {
			if prev != nil {
				d := diffFrames(prev, cur, l.want)
				if d == "" {
					return cur
				}
				last = "not settled: " + d
			}
			prev = cur
		}
		if time.Now().After(deadline) {
			l.scene("stuck", cur)
			l.t.Fatalf("%s: not within %v: %s", what, ovBudget, last)
		}
		time.Sleep(ovPoll)
	}
}

// diffFrames names the outputs whose frames differ (exactly), "" when all are equal. Each
// differing output also reports the pixel bounds of what changed.
func diffFrames(a, b frames, names []string) string {
	var bad []string
	for _, n := range names {
		ca, cb := a[n], b[n]
		if ca.Image == nil || cb.Image == nil {
			bad = append(bad, n+" missing")
			continue
		}
		d, err := uitest.DiffPixels(ca.Image, cb.Image, ca.Image.Bounds(), 0)
		if err != nil {
			bad = append(bad, n+": "+err.Error())
		} else if d != 0 {
			if r, ok := diffBounds(ca.Image, cb.Image); ok {
				bad = append(bad, fmt.Sprintf("%s differs in %d pixels within %v", n, d, r))
			} else {
				bad = append(bad, fmt.Sprintf("%s differs in %d pixels", n, d))
			}
		}
	}
	return strings.Join(bad, "; ")
}

// diffBounds returns the device-pixel bounds of the pixels that differ between a and b, or
// false when they match or cannot be compared.
func diffBounds(a, b *image.RGBA) (image.Rectangle, bool) {
	if a == nil || b == nil || a.Bounds() != b.Bounds() {
		return image.Rectangle{}, false
	}
	var d image.Rectangle
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				d = d.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return d, !d.Empty()
}

// region counts the pixels of r (logical) that differ between two frames of one output.
func region(a, b desktop.Capture, r desktop.Rect) (int, error) {
	roi := uitest.CaptureRect(a, r)
	if roi.Empty() {
		return 0, fmt.Errorf("%+v is not on %s", r, a.Output.Name)
	}
	return uitest.DiffPixels(a.Image, b.Image, roi, 0)
}

// recv waits for one result from a goroutine, bounded.
func recv[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(ovBudget):
		t.Fatalf("%s: no result within %v", what, ovBudget)
	}
	var zero T
	return zero
}

// novel counts the pixels of r (logical) in cur that differ from both ref and bg: drawn by
// something new, not merely uncovered or undimmed.
func novel(cur, ref, bg desktop.Capture, r desktop.Rect) (int, error) {
	roi := uitest.CaptureRect(cur, r)
	if roi.Empty() {
		return 0, fmt.Errorf("%+v is not on %s", r, cur.Output.Name)
	}
	if cur.Image.Bounds() != ref.Image.Bounds() || cur.Image.Bounds() != bg.Image.Bounds() {
		return 0, fmt.Errorf("%s frames differ in size", cur.Output.Name)
	}
	n := 0
	for y := roi.Min.Y; y < roi.Max.Y; y++ {
		for x := roi.Min.X; x < roi.Max.X; x++ {
			c := cur.Image.RGBAAt(x, y)
			if c != ref.Image.RGBAAt(x, y) && c != bg.Image.RGBAAt(x, y) {
				n++
			}
		}
	}
	return n, nil
}

// shifted counts the pixels that differ between two equally sized regions of one image.
func shifted(img *image.RGBA, a, b image.Rectangle) (int, error) {
	if a.Size() != b.Size() || a.Empty() || !a.In(img.Bounds()) || !b.In(img.Bounds()) {
		return 0, fmt.Errorf("regions %v and %v are not equal and inside %v", a, b, img.Bounds())
	}
	n := 0
	for y := 0; y < a.Dy(); y++ {
		for x := 0; x < a.Dx(); x++ {
			if img.RGBAAt(a.Min.X+x, a.Min.Y+y) != img.RGBAAt(b.Min.X+x, b.Min.Y+y) {
				n++
			}
		}
	}
	return n, nil
}

func around(p desktop.Point, r float64) desktop.Rect {
	return desktop.Rect{X: p.X - r, Y: p.Y - r, W: 2 * r, H: 2 * r}
}

// expect is one region of one output that must differ (drawn) or match (clean) a reference.
type expect struct {
	what  string
	out   string
	r     desktop.Rect
	drawn bool
}

func checkRegions(cur, ref frames, es []expect) string {
	var bad []string
	for _, e := range es {
		n, err := region(cur[e.out], ref[e.out], e.r)
		switch {
		case err != nil:
			bad = append(bad, e.what+": "+err.Error())
		case e.drawn && n < minChanged:
			bad = append(bad, fmt.Sprintf("%s: %d pixels changed on %s, want at least %d", e.what, n, e.out, minChanged))
		case !e.drawn && n != 0:
			bad = append(bad, fmt.Sprintf("%s: %d pixels changed on %s, want none", e.what, n, e.out))
		}
	}
	return strings.Join(bad, "; ")
}

func (l *liveOverlay) scene(name string, fr frames) {
	l.t.Helper()
	for _, n := range slices.Sorted(maps.Keys(fr)) {
		if err := uitest.WriteCapture(l.env.Dir, name, fr[n]); err != nil {
			l.t.Fatal(err)
		}
	}
}

func (l *liveOverlay) swaymsg(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "swaymsg", append([]string{"-s", l.env.SwaySock}, args...)...)
	cmd.Env = append(os.Environ(), "SWAYSOCK="+l.env.SwaySock)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("swaymsg %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return nil
}

func resultText(res mcp.CallResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return b.String()
}

// tool prepares and runs one backend tool call, which must succeed.
func (l *liveOverlay) tool(name string, args map[string]any) mcp.CallResult {
	l.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		l.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	p, err := l.reg.Prepare(ctx, name, raw)
	if err != nil {
		l.t.Fatalf("prepare %s %s: %v", name, raw, err)
	}
	res, err := p.Run(ctx)
	if err != nil {
		l.t.Fatalf("%s %s: %v", name, raw, err)
	}
	if res.IsError {
		l.t.Fatalf("%s %s: %s", name, raw, resultText(res))
	}
	return res
}

// shoot takes a screenshot of one output through the backend tool and returns its image.
func (l *liveOverlay) shoot(name string) *image.RGBA {
	l.t.Helper()
	res := l.tool("screenshot", map[string]any{"output": name})
	for _, c := range res.Content {
		if c.Type != "image" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(c.Data)
		if err != nil {
			l.t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			l.t.Fatal(err)
		}
		rgba := image.NewRGBA(img.Bounds())
		draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
		l.shots[name] = rgba.Bounds().Size()
		return rgba
	}
	l.t.Fatalf("screenshot of %s returned no image", name)
	return nil
}

// box gives annotate arguments for a box at fractions of the output's last tool screenshot.
func (l *liveOverlay) box(kind, out string, fx0, fy0, fx1, fy1 float64) map[string]any {
	s := l.shots[out]
	if s == (image.Point{}) {
		l.t.Fatalf("no tool screenshot of %s yet", out)
	}
	return map[string]any{
		"kind": kind, "output": out,
		"x": fx0 * float64(s.X), "y": fy0 * float64(s.Y),
		"width": (fx1 - fx0) * float64(s.X), "height": (fy1 - fy0) * float64(s.Y),
	}
}

func (l *liveOverlay) at(out string, fx, fy float64) (float64, float64) {
	s := l.shots[out]
	if s == (image.Point{}) {
		l.t.Fatalf("no tool screenshot of %s yet", out)
	}
	return fx * float64(s.X), fy * float64(s.Y)
}

// annotate runs the backend's annotate tool and returns the one annotation it drew.
func (l *liveOverlay) annotate(args map[string]any) annRec {
	l.t.Helper()
	n := l.ov.count()
	res := l.tool("annotate", args)
	got := l.ov.since(n)
	if len(got) != 1 || got[0].id == "" || !strings.Contains(resultText(res), got[0].id) {
		l.t.Fatalf("annotate %v drew %+v: %s", args, got, resultText(res))
	}
	return got[0]
}

// direct draws through App.Overlay itself: shapes across outputs the tool cannot ground.
func (l *liveOverlay) direct(a core.Annotation) annRec {
	l.t.Helper()
	id := l.ov.Annotate(a)
	if id == "" {
		l.t.Fatalf("Overlay.Annotate(%+v) returned no id: nothing was drawn", a)
	}
	return annRec{id: id, a: a}
}

// --- regions derived from what the backend handed the overlay ------------------------------------

// outlineTop is a strip through the top middle of an outline around a.Rect, reaching above it
// for shapes drawn around the box.
func outlineTop(a core.Annotation, x float64) desktop.Rect {
	return desktop.Rect{X: x - 6, Y: a.Rect.Y - a.Rect.H/2, W: 12, H: a.Rect.H/2 + 8}
}

func along(a core.Annotation, t float64) desktop.Point {
	return desktop.Point{X: a.From.X + (a.To.X-a.From.X)*t, Y: a.From.Y + (a.To.Y-a.From.Y)*t}
}

// --- scenes ---------------------------------------------------------------------------------------

// background maps the fixtures and waits for every output to show the synthetic desktop.
func (l *liveOverlay) background() frames {
	l.t.Helper()
	if err := l.onMain("add fixtures", l.addFixtures); err != nil {
		l.t.Fatal(err)
	}
	bg := l.waitFrames("background", func(fr frames) string {
		var bad []string
		for _, n := range l.want {
			c := fr[n]
			r := c.Output.Logical
			for _, s := range []struct {
				fy   float64
				want color.RGBA
			}{{bgSplit / 2, bgLight}, {(1 + bgSplit) / 2, bgDark}} {
				p, err := uitest.CapturePixel(c, desktop.Point{X: r.X + r.W/2, Y: r.Y + r.H*s.fy})
				if err != nil {
					bad = append(bad, err.Error())
				} else if got := c.Image.RGBAAt(p.X, p.Y); !uitest.Near(got, s.want, 2) {
					bad = append(bad, fmt.Sprintf("%s at %v is %v, want %v", n, p, got, s.want))
				}
			}
		}
		return strings.Join(bad, "; ")
	})
	l.scene("background", bg)
	return bg
}

// showHUD opens the HUD with Show("hud"), then pauses the turn for a static HUD frame. Only the
// focused output may change.
func (l *liveOverlay) showHUD(bg frames) frames {
	l.t.Helper()
	others := slices.DeleteFunc(slices.Clone(l.want), func(n string) bool { return n == l.focus.Name })
	onlyFocus := func(fr frames) string {
		if diffFrames(fr, bg, []string{l.focus.Name}) == "" {
			return "the HUD is not on " + l.focus.Name
		}
		return diffFrames(fr, bg, others)
	}
	l.app.Show("hud")
	entry := l.waitFrames("HUD entry", onlyFocus)
	l.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "live-overlay", Turn: 1, State: core.StatePaused, Text: "You moved the mouse"})
	return l.waitFrames("paused HUD", func(fr frames) string {
		if diffFrames(fr, entry, []string{l.focus.Name}) == "" {
			return "the HUD did not leave the entry"
		}
		return onlyFocus(fr)
	})
}

// seams draws a rect across the focus|side seam and an arrow across the neg|focus seam through
// App.Overlay: each must show on both outputs it spans.
func (l *liveOverlay) seams(hud frames) frames {
	l.t.Helper()
	f, s, n := l.focus.Logical, l.side.Logical, l.neg.Logical
	right := f.X + f.W
	top, bottom := max(f.Y, s.Y), min(f.Y+f.H, s.Y+s.H)
	rect := l.direct(core.Annotation{Kind: core.AnnRect, Color: "warn",
		Rect: desktop.Rect{X: right - 60, Y: top + 0.6*(bottom-top), W: 120, H: 0.24 * (bottom - top)}})
	top, bottom = max(f.Y, n.Y), min(f.Y+f.H, n.Y+n.H)
	arrow := l.direct(core.Annotation{Kind: core.AnnArrow, Color: "ok",
		From: desktop.Point{X: f.X - 80, Y: top + 0.8*(bottom-top)}, To: desktop.Point{X: f.X + 80, Y: top + 0.88*(bottom-top)}})
	l.shapes["seam-rect"], l.shapes["seam-arrow"] = rect, arrow
	es := []expect{
		{"seam rect, left part", l.focus.Name, outlineTop(rect.a, right-30), true},
		{"seam rect, right part", l.side.Name, outlineTop(rect.a, right+30), true},
		{"seam arrow, left part", l.neg.Name, around(along(arrow.a, 0.2), 8), true},
		{"seam arrow, right part", l.focus.Name, around(along(arrow.a, 0.8), 8), true},
	}
	return l.waitFrames("seam-spanning shapes", func(fr frames) string { return checkRegions(fr, hud, es) })
}

// screenshotsClean takes a backend screenshot of every output while the HUD and the seam shapes
// show on all of them: each image the model would get, where it is not downscaled, is exactly
// the bare background.
func (l *liveOverlay) screenshotsClean(bg, seam frames) {
	l.t.Helper()
	l.requireShown(bg, seam)
	compared := 0
	for _, n := range l.want {
		img := l.shoot(n)
		if img.Bounds() != bg[n].Image.Bounds() {
			continue // downscaled for the model; the hidden frame is proven by the raw captures below
		}
		compared++
		if d, err := uitest.DiffPixels(img, bg[n].Image, img.Bounds(), 0); err != nil || d != 0 {
			r, _ := diffBounds(img, bg[n].Image)
			l.t.Fatalf("screenshot of %s shows fazai: %d pixels differ from the background within %v (%v)", n, d, r, err)
		}
	}
	if compared == 0 {
		l.t.Fatal("no screenshot came back at full size: nothing compared")
	}
	l.waitFrames("shapes back after the screenshots", func(fr frames) string { return diffFrames(fr, seam, l.want) })
}

// fiveKinds draws every annotation kind through the backend tool on the mixed-scale outputs.
// Outlines and labels are proven first; the highlight dims every output, so it is proven
// against that frame, and the arrow inside its box against the dimmed one. It returns the
// final frame and the dimmed frame before the arrow.
func (l *liveOverlay) fiveKinds(seam frames) (shown, dimmed frames) {
	l.t.Helper()
	f, n, s := l.focus.Name, l.neg.Name, l.side.Name
	args := l.box("circle", f, 0.3, 0.62, 0.5, 0.9)
	args["color"] = "accent"
	circle := l.annotate(args)
	args = l.box("rect", n, 0.1, 0.1, 0.4, 0.35)
	args["color"] = "warn"
	rect := l.annotate(args)
	lx, ly := l.at(n, 0.3, 0.7)
	label := l.annotate(map[string]any{"kind": "label", "output": n, "x": lx, "y": ly, "text": "Open settings here", "color": "ok"})
	lx, ly = l.at(n, 0.3, 0.85)
	short := l.annotate(map[string]any{"kind": "label", "output": n, "x": lx, "y": ly, "text": "No", "color": "ok"})
	l.shapes["rect"], l.shapes["label"] = rect, label
	es := []expect{
		{"circle on the HiDPI output", f, outlineTop(circle.a, circle.a.Rect.Center().X), true},
		{"rect at a negative origin", n, outlineTop(rect.a, rect.a.Rect.Center().X), true},
		{"long label", n, around(label.a.From, 48), true},
		{"short label", n, around(short.a.From, 48), true},
	}
	outlined := l.waitFrames("outlines and labels", func(fr frames) string { return checkRegions(fr, seam, es) })
	l.labelText(seam, outlined, label, short)
	l.scene("outlined", outlined)

	hl := l.annotate(l.box("highlight", s, 0.4, 0.2, 0.8, 0.7))
	h := hl.a.Rect
	es = []expect{{"highlight keeps its box", s, around(desktop.Point{X: h.X + 0.9*h.W, Y: h.Y + 0.1*h.H}, 6), false}}
	for _, name := range l.want {
		r := l.env.Layout[name].Logical
		es = append(es, expect{"highlight dims " + name, name, desktop.Rect{X: r.X + r.W - 60, Y: r.Y + r.H - 60, W: 40, H: 40}, true})
	}
	dimmed = l.waitFrames("highlight", func(fr frames) string { return checkRegions(fr, outlined, es) })
	l.hudTextUnderDim(outlined, dimmed)

	ax, ay := l.at(s, 0.45, 0.3)
	bx, by := l.at(s, 0.7, 0.6)
	arrow := l.annotate(map[string]any{"kind": "arrow", "output": s, "x": ax, "y": ay, "x2": bx, "y2": by, "color": "ok"})
	for _, p := range []desktop.Point{arrow.a.From, arrow.a.To} {
		if !h.Contains(p) {
			l.t.Fatalf("arrow end %v is outside the highlight box %+v", p, h)
		}
	}
	l.shapes["arrow"] = arrow
	es = []expect{
		{"arrow middle", s, around(along(arrow.a, 0.5), 8), true},
		{"arrow head", s, around(arrow.a.To, 10), true},
	}
	shown = l.waitFrames("arrow in the highlight", func(fr frames) string { return checkRegions(fr, dimmed, es) })
	l.scene("annotated", shown)
	return shown, dimmed
}

// hudTextUnderDim: the highlight's dim must not reach the paused HUD — every pixel of the
// HUD's top-center band that is exactly the opaque style.HUDLabel foreground (the message
// text) in before must be identical in after. A failure stays a report so the rest of the
// scene still exercises.
func (l *liveOverlay) hudTextUnderDim(before, after frames) {
	l.t.Helper()
	name := l.focus.Name
	c, d := before[name], after[name]
	if c.Image == nil || d.Image == nil || c.Image.Bounds() != d.Image.Bounds() {
		l.t.Errorf("HUD text under the dim: missing or mismatched frames on %s", name)
		return
	}
	r := c.Output.Logical
	band := uitest.CaptureRect(c, desktop.Rect{X: r.X + r.W/4, Y: r.Y + 10, W: r.W / 2, H: r.H / 8})
	fg := srgba(style.HUDLabel)
	base, moved := 0, 0
	var mb image.Rectangle
	for y := band.Min.Y; y < band.Max.Y; y++ {
		for x := band.Min.X; x < band.Max.X; x++ {
			p := c.Image.RGBAAt(x, y)
			if p != fg {
				continue
			}
			base++
			if d.Image.RGBAAt(x, y) != p {
				moved++
				mb = mb.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if base < minChanged {
		l.t.Errorf("HUD text under the dim: %d text pixels in %v on %s, want at least %d", base, band, name, minChanged)
	}
	if moved > 0 {
		l.t.Errorf("the highlight dim changed %d of %d HUD text pixels on %s within %v", moved, base, name, mb)
	}
}

// labelText: each label must render its text — at least minChanged pixels near the light
// style.HUDLabel foreground inside its own crop, absent there before the labels and neither
// the anchor dot nor the backing plate. Counting differing crop pixels alone would not prove
// text: two different plate widths produce them with the text removed.
func (l *liveOverlay) labelText(seam, outlined frames, a, b annRec) {
	l.t.Helper()
	name := l.neg.Name
	c := outlined[name]
	half := int(48 * c.Output.Scale)
	var rs [2]image.Rectangle
	for i, rec := range []annRec{a, b} {
		px, err := uitest.CapturePixel(c, rec.a.From)
		if err != nil {
			l.t.Fatal(err)
		}
		rs[i] = image.Rect(px.X-half, px.Y-half, px.X+half, px.Y+half)
	}
	if same, err := shifted(seam[name].Image, rs[0], rs[1]); err != nil || same != 0 {
		l.t.Fatalf("label regions differ before the labels (%d pixels, %v): the crops do not start over the same background", same, err)
	}
	for i, rec := range []annRec{a, b} {
		n, err := labelPixels(seam[name].Image, outlined[name].Image, rs[i])
		if err != nil {
			l.t.Fatal(err)
		}
		if n < minChanged {
			l.t.Fatalf("label %q drew %d text pixels near its anchor, want at least %d", rec.a.Text, n, minChanged)
		}
	}
}

// labelTol is the channel tolerance for recognizing rendered text: glyph cores composite the
// opaque foreground exactly, and the dot, the plate and both background bands stay far
// outside it.
const labelTol = 8

// labelPixels counts the pixels of r that can only be rendered text: near the style.HUDLabel
// foreground in after, not near it in before, and near neither the ok anchor dot nor the
// backing plate — so a wider plate alone can never satisfy it.
func labelPixels(before, after *image.RGBA, r image.Rectangle) (int, error) {
	if before == nil || after == nil {
		return 0, errors.New("diff of a missing image")
	}
	if before.Bounds() != after.Bounds() {
		return 0, fmt.Errorf("label frames differ in size: %v vs %v", before.Bounds(), after.Bounds())
	}
	if r.Empty() || !r.In(after.Bounds()) {
		return 0, fmt.Errorf("label region %v is empty or outside %v", r, after.Bounds())
	}
	accent, ok := style.Accent(core.StateDone) // both labels annotate with color "ok"
	if !ok {
		return 0, errors.New("the done state has no accent")
	}
	fg, dot, plate := srgba(style.HUDLabel), srgba(accent.Dot), srgba(style.HUDPlate)
	if uitest.Near(fg, dot, labelTol) || uitest.Near(fg, plate, labelTol) {
		return 0, fmt.Errorf("label foreground %v within %d of the dot %v or plate %v cannot prove text", fg, labelTol, dot, plate)
	}
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			p := after.RGBAAt(x, y)
			if uitest.Near(p, fg, labelTol) && !uitest.Near(before.RGBAAt(x, y), fg, labelTol) &&
				!uitest.Near(p, dot, labelTol) && !uitest.Near(p, plate, labelTol) {
				n++
			}
		}
	}
	return n, nil
}

func srgba(c style.RGB) color.RGBA {
	return color.RGBA{R: c.R, G: c.G, B: c.B, A: 0xff}
}

// ttl draws a one-second rect: it shows before its TTL runs out, then goes, leaving the frame
// exactly as before.
func (l *liveOverlay) ttl(shown frames) {
	l.t.Helper()
	args := l.box("rect", l.focus.Name, 0.6, 0.65, 0.72, 0.85)
	args["ttl_seconds"] = 1
	start := time.Now()
	rec := l.annotate(args)
	if rec.a.TTL != time.Second {
		l.t.Fatalf("annotate handed the overlay TTL %v, want 1s", rec.a.TTL)
	}
	e := []expect{{"TTL rect", l.focus.Name, outlineTop(rec.a, rec.a.Rect.Center().X), true}}
	deadline := start.Add(rec.a.TTL)
	for {
		if checkRegions(l.captureAll(), shown, e) == "" {
			break
		}
		if time.Now().After(deadline) {
			l.t.Fatal("the TTL rect was not seen before its TTL ran out")
		}
		time.Sleep(ovPoll)
	}
	l.waitFrames("TTL rect gone", func(fr frames) string { return diffFrames(fr, shown, l.want) })
}

// pulseBeforeClick clicks through the backend on the scale-1 output: a capture that finished
// before the fake input was handed the click must already show the pulse at the click point.
// A frame only counts when a region beside the pulse matches the shown frame (not hidden, not
// remapping) and the pulse region has pixels that are neither the shown frame nor the bare
// background (drawn, not merely undimmed).
func (l *liveOverlay) pulseBeforeClick(bg, shown frames) {
	l.t.Helper()
	name := l.neg.Name
	l.shoot(name)
	l.restored("restored after the screenshot", shown)
	x, y := l.at(name, 0.75, 0.3)
	raw, err := json.Marshal(map[string]any{"x": x, "y": y, "output": name})
	if err != nil {
		l.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	p, err := l.reg.Prepare(ctx, "click", raw)
	if err != nil {
		l.t.Fatalf("prepare click: %v", err)
	}
	type result struct {
		res mcp.CallResult
		err error
	}
	ran := make(chan result, 1)
	go func() {
		res, err := p.Run(ctx)
		ran <- result{res, err}
	}()

	var pulse pulseRec
	select {
	case pulse = <-l.ov.pulses:
	case r := <-ran:
		l.t.Fatalf("click ran without a pulse: %v %s", r.err, resultText(r.res))
	case <-ctx.Done():
		l.t.Fatal("no pulse before the click")
	}
	if p.Step.Target == nil || pulse.p != *p.Step.Target || pulse.kind != core.PulseClick {
		l.t.Fatalf("pulse %+v, want a click pulse at the step target %v", pulse, p.Step.Target)
	}
	ring := around(pulse.p, 40)
	beside := desktop.Rect{X: pulse.p.X + 60, Y: pulse.p.Y - 20, W: 40, H: 40}
	var (
		seen      time.Time
		seenFrame desktop.Capture
		click     clickRec
		r         result
		ranDone   bool
	)
	for clicked := false; !clicked; {
		select {
		case click = <-l.in.clicks:
			clicked = true
		case r = <-ran:
			ranDone = true
			select {
			case click = <-l.in.clicks:
				clicked = true
			default:
				l.t.Fatalf("click finished without sending input: %v %s", r.err, resultText(r.res))
			}
		case <-ctx.Done():
			l.t.Fatalf("no click within %v", ovBudget)
		default:
		}
		if clicked {
			break // a frame now finishes after the click and can never satisfy seen.Before(click.at)
		}
		fr, err := l.grab(ctx, l.want, []string{name})
		if err != nil {
			l.t.Fatal(err)
		}
		end := time.Now()
		c := fr[name]
		same, err1 := region(c, shown[name], beside)
		drawn, err2 := novel(c, shown[name], bg[name], ring)
		if err := errors.Join(err1, err2); err != nil {
			l.t.Fatal(err)
		}
		if seen.IsZero() && same == 0 && drawn >= minChanged {
			seen, seenFrame = end, c
		}
		time.Sleep(ovPoll / 4) // cadence: a few captures fit the pre-input delay
	}
	if !ranDone {
		r = recv(l.t, "click", ran)
	}
	if r.err != nil || r.res.IsError {
		l.t.Fatalf("click: %v %s", r.err, resultText(r.res))
	}
	if seen.IsZero() || !seen.Before(click.at) {
		l.t.Fatalf("no capture finished before the input showed the pulse (seen %v, click %v after the pulse)",
			seen.Sub(pulse.at), click.at.Sub(pulse.at))
	}
	if click.p != pulse.p {
		l.t.Fatalf("clicked %v, pulsed %v", click.p, pulse.p)
	}
	if got := l.in.Lines(); len(got) != 1 || !strings.HasPrefix(got[0], "click ") {
		l.t.Fatalf("fake input got %q, want one click", got)
	}
	l.scene("pulse", frames{name: seenFrame})
	l.restored("pulse gone", shown)
}

// requireShown: every output shows the HUD or an annotation, so a clean frame during a hide is
// never vacuous.
func (l *liveOverlay) requireShown(bg, shown frames) {
	l.t.Helper()
	for _, n := range l.want {
		if diffFrames(shown, bg, []string{n}) == "" {
			l.t.Fatalf("%s shows nothing of fazai before the hides", n)
		}
	}
}

// hidden checks a frame grabbed inside HideForCapture: exactly the bare background.
func (l *liveOverlay) hidden(ctx context.Context, bg frames, names []string) (frames, error) {
	fr, err := l.grab(ctx, names, names)
	if err != nil {
		return nil, err
	}
	if d := diffFrames(fr, bg, names); d != "" {
		return fr, fmt.Errorf("fazai on screen inside HideForCapture: %s", d)
	}
	return fr, nil
}

func (l *liveOverlay) restored(what string, ref frames) frames {
	l.t.Helper()
	return l.waitFrames(what, func(fr frames) string { return diffFrames(fr, ref, l.want) })
}

// nestedHide: frames before, inside and after an inner HideForCapture are all clean.
func (l *liveOverlay) nestedHide(bg, shown frames) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	var inner frames
	err := l.ov.HideForCapture(ctx, func() error {
		if _, err := l.hidden(ctx, bg, l.want); err != nil {
			return fmt.Errorf("outer, before: %w", err)
		}
		if err := l.ov.HideForCapture(ctx, func() error {
			var err error
			inner, err = l.hidden(ctx, bg, l.want)
			return err
		}); err != nil {
			return fmt.Errorf("inner: %w", err)
		}
		if _, err := l.hidden(ctx, bg, l.want); err != nil {
			return fmt.Errorf("outer, after the inner release: %w", err)
		}
		return nil
	})
	if err != nil {
		l.t.Fatalf("nested hide: %v", err)
	}
	l.scene("hidden", inner)
	l.restored("restored after the nested hide", shown)
}

// overlappingHides: two holders from different goroutines; after the first releases the
// second still keeps everything hidden.
func (l *liveOverlay) overlappingHides(bg, shown frames) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	type holder struct {
		in, rel chan struct{}
		res     chan error
		once    sync.Once
	}
	hold := func() *holder {
		h := &holder{in: make(chan struct{}), rel: make(chan struct{}), res: make(chan error, 1)}
		go func() {
			h.res <- l.ov.HideForCapture(ctx, func() error {
				close(h.in)
				select {
				case <-h.rel:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
		}()
		return h
	}
	release := func(h *holder) { h.once.Do(func() { close(h.rel) }) }
	wait := func(what string, ch <-chan struct{}) {
		select {
		case <-ch:
		case <-ctx.Done():
			l.t.Fatalf("overlapping hides: %s not within %v", what, ovBudget)
		}
	}
	h1 := hold()
	defer release(h1)
	wait("first hide", h1.in)
	if _, err := l.hidden(ctx, bg, l.want); err != nil {
		l.t.Fatalf("first hide: %v", err)
	}
	h2 := hold()
	defer release(h2)
	wait("second hide", h2.in)
	release(h1)
	if err := recv(l.t, "first hide", h1.res); err != nil {
		l.t.Fatalf("first hide: %v", err)
	}
	if _, err := l.hidden(ctx, bg, l.want); err != nil {
		l.t.Fatalf("second hide after the first released: %v", err)
	}
	release(h2)
	if err := recv(l.t, "second hide", h2.res); err != nil {
		l.t.Fatalf("second hide: %v", err)
	}
	l.restored("restored after the overlapping hides", shown)
}

// failingHide: fn's error comes back unchanged, and the surfaces are restored.
func (l *liveOverlay) failingHide(bg, shown frames) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	boom := errors.New("capture failed on purpose")
	err := l.ov.HideForCapture(ctx, func() error {
		if _, err := l.hidden(ctx, bg, l.want); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		l.t.Fatalf("failing hide returned %v, want %v", err, boom)
	}
	l.restored("restored after a failing hide", shown)
}

// latestAfterRelease draws and clears while hidden: nothing shows during the hide, and the
// release shows the newest state, not the one from before the hide.
func (l *liveOverlay) latestAfterRelease(bg, shown frames) frames {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	f := l.focus.Logical
	added := core.Annotation{Kind: core.AnnRect, Color: "accent", Rect: desktop.Rect{X: f.X + 0.08*f.W, Y: f.Y + 0.5*f.H, W: 0.12 * f.W, H: 0.12 * f.H}}
	gone := l.shapes["rect"]
	var addedID string
	err := l.ov.HideForCapture(ctx, func() error {
		addedID = l.ov.Annotate(added)
		l.ov.ClearAnnotations(gone.id)
		// Let the GTK loop take both before looking.
		if err := l.onMain("barrier", func() error { return nil }); err != nil {
			return err
		}
		_, err := l.hidden(ctx, bg, l.want)
		return err
	})
	if err != nil {
		l.t.Fatalf("hide with changes: %v", err)
	}
	if addedID == "" {
		l.t.Fatal("Overlay.Annotate during a hide returned no id")
	}
	// The highlight still dims everything, so nothing here is compared with the background:
	// the label region was proven drawn and must be unchanged, the others must change.
	n := l.neg.Name
	es := []expect{
		{"rect added while hidden", l.focus.Name, outlineTop(added, added.Rect.Center().X), true},
		{"rect cleared while hidden", n, outlineTop(gone.a, gone.a.Rect.Center().X), true},
		{"label kept", n, around(l.shapes["label"].a.From, 48), false},
	}
	fr := l.waitFrames("newest state after the release", func(fr frames) string { return checkRegions(fr, shown, es) })
	l.scene("latest", fr)
	return fr
}

// unplugDuringHide disables the negative-origin output inside a hide: the remaining outputs stay
// clean until the release and then come back as they were.
func (l *liveOverlay) unplugDuringHide(bg, latest frames) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), ovBudget)
	defer cancel()
	rest := slices.DeleteFunc(slices.Clone(l.want), func(n string) bool { return n == l.neg.Name })
	var inside frames
	err := l.ov.HideForCapture(ctx, func() error {
		if err := l.swaymsg(ctx, "output", l.neg.Name, "disable"); err != nil {
			return err
		}
		for {
			outs, err := l.screen.Outputs(ctx)
			if err == nil && l.env.CheckOutputs(outs, rest) == nil {
				break
			}
			select {
			case <-ctx.Done():
				return fmt.Errorf("%s still listed after disable: %w", l.neg.Name, ctx.Err())
			case <-time.After(ovPoll):
			}
		}
		var err error
		inside, err = l.hidden(ctx, bg, rest)
		return err
	})
	if err != nil {
		l.t.Fatalf("unplug during a hide: %v", err)
	}
	l.want = rest
	l.scene("unplugged", inside)
	l.restored("restored after the unplug", latest)
}

// clear removes the arrow by id through the backend, then everything.
func (l *liveOverlay) clear(bg, hud, dimmed frames) {
	l.t.Helper()
	s := l.side.Name
	arrow := l.shapes["arrow"]
	l.tool("clear_annotations", map[string]any{"id": arrow.id})
	sr := l.side.Logical
	// dimmed is the highlighted frame just before the arrow: where the arrow was it must match.
	es := []expect{
		{"cleared arrow, middle", s, around(along(arrow.a, 0.5), 8), false},
		{"cleared arrow, head", s, around(arrow.a.To, 10), false},
		{"highlight kept", s, desktop.Rect{X: sr.X + sr.W - 60, Y: sr.Y + sr.H - 60, W: 40, H: 40}, false},
	}
	l.waitFrames("arrow cleared by id", func(fr frames) string { return checkRegions(fr, dimmed, es) })
	l.tool("clear_annotations", map[string]any{})
	l.waitFrames("everything cleared", func(fr frames) string {
		if d := diffFrames(fr, bg, []string{s}); d != "" {
			return d
		}
		return diffFrames(fr, hud, []string{l.focus.Name})
	})
}

// turnEndClears: an annotation without TTL goes when the turn ends.
func (l *liveOverlay) turnEndClears(bg frames) {
	l.t.Helper()
	s := l.side.Logical
	a := l.direct(core.Annotation{Kind: core.AnnCircle, Color: "accent",
		Rect: desktop.Rect{X: s.X + 0.1*s.W, Y: s.Y + 0.75*s.H, W: 0.1 * s.W, H: 0.1 * s.H}})
	e := []expect{{"turn circle", l.side.Name, outlineTop(a.a, a.a.Rect.Center().X), true}}
	l.waitFrames("annotation before the turn ends", func(fr frames) string { return checkRegions(fr, bg, e) })
	l.ctl.Publish(core.Event{Kind: core.EvTurnDone, Conversation: "live-overlay", Turn: 1, Usage: &core.Usage{}})
	l.waitFrames("annotations cleared at turn end", func(fr frames) string { return diffFrames(fr, bg, []string{l.side.Name}) })
}
