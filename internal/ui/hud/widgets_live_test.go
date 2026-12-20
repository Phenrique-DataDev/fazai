//go:build !windows

package hud

import (
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/gtkcss"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// settleBudget bounds one wait for the capsule to come to rest.
const settleBudget = 5 * time.Second

// TestLiveWidgets builds the real HUD on the private headless compositor, as the host
// does, and drives its scene engine (apply, then resize, present and the frame tick) on
// the live output. Sizes and positions are read back from GTK once the capsule is at
// rest. GTK is single-threaded, so every check runs in this one test on one locked OS
// thread.
//
// Run on Boat inside the private sway of internal/ui/testdata/live-capture.sh
// (FAZAI_LIVE_UI=1, FAZAI_LIVE_PRIVATE=1); it never opens a window on the user's session.
func TestLiveWidgets(t *testing.T) {
	l := startLiveHUD(t)
	l.checkFixedHeights()
	l.checkOverflow()
	l.checkCloseRail()
	l.checkReplyCard()
	l.checkOutputResize() // puts the output back as it was
	l.checkReducedSwitch()
	l.checkRaise() // last: it ends with the capsule faded out
}

// startLiveHUD builds the real HUD, hidden, on the private display, as the host does. It
// locks the test to one OS thread for GTK; cleanups run on that goroutine, so the HUD, the
// coordinator and the stylesheet go away on the thread GTK lives on, before it is unlocked.
func startLiveHUD(t *testing.T) *liveHUD {
	t.Helper()
	uitest.Live(t)
	uitest.RequirePrivateWayland(t)
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	css, err := gtkcss.Load(style.HUDCSS())
	if err != nil {
		t.Fatalf("load the HUD stylesheet: %v", err)
	}
	gtk.StyleContextAddProviderForDisplay(display, css, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	t.Cleanup(func() { gtk.StyleContextRemoveProviderForDisplay(display, css) })

	app := gtk.NewApplication("dev.fazai.HUDLiveTest", gio.ApplicationNonUnique)
	ctx, cancel := context.WithTimeout(t.Context(), commandBudget)
	defer cancel()
	if err := app.Register(ctx); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coord.Close)
	model := hudmodel.New(core.Status{State: core.StateIdle, Settings: core.DefaultSettings()}, nil, nil)
	h, err := New(app, coord, model, "top")
	if err != nil {
		t.Fatalf("hud.New: %v", err)
	}
	t.Cleanup(h.Close)
	return &liveHUD{t: t, h: h, coord: coord}
}

type liveHUD struct {
	t     *testing.T
	h     *HUD
	coord *capture.Coordinator
}

// show hands s to the HUD's scene engine and waits for the capsule to come to rest.
// onFrame, if set, runs on every frame until then.
func (l *liveHUD) show(s layout.Scene, onFrame func()) {
	l.t.Helper()
	l.h.apply(s)
	l.settle(onFrame)
}

// settle iterates the main loop until the window is mapped, the pose has settled and
// layoutLag+1 frames have been laid out since, so the allocation is the settled one.
func (l *liveHUD) settle(onFrame func()) {
	l.t.Helper()
	rest := 0
	id := l.h.w.capsule.AddTickCallback(func(gtk.Widgetter, gdk.FrameClocker) bool {
		if onFrame != nil {
			onFrame()
		}
		if l.h.w.win.Visible() && l.h.pose.Settled() {
			rest++
		} else {
			rest = 0
		}
		return true
	})
	defer l.h.w.capsule.RemoveTickCallback(id)
	// A blocking iteration needs a source that is sure to fire if frames stop.
	wake := coreglib.TimeoutAdd(50, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(settleBudget)
	for rest <= layoutLag {
		if time.Now().After(deadline) {
			l.t.Fatalf("capsule not at rest within %v (mapped %v, settled %v)", settleBudget,
				l.h.w.win.Visible(), l.h.pose.Settled())
		}
		ctx.Iteration(true)
	}
}

// height is the capsule's laid-out height, hairline included: what the captures measure.
func (l *liveHUD) height() int {
	l.t.Helper()
	b, ok := l.h.w.capsule.ComputeBounds(l.h.w.win)
	if !ok {
		l.t.Fatal("capsule has no bounds in its window")
	}
	return int(math.Round(float64(b.Height())))
}

func (l *liveHUD) outputH() int {
	_, oh := l.h.output()
	if oh <= 0 {
		l.t.Fatal("the HUD is not on an output")
	}
	return oh
}

func vPolicy(w *widgets) gtk.PolicyType {
	_, v := w.clip.Policy()
	return v
}

// Island and banner have exact heights: the capsule's minimum must fit inside them, or
// GTK allocates the minimum instead. B-M1 captured the listening banner at 48: the clip's
// automatic vertical scrollbar demanded its own minimum height.
func (l *liveHUD) checkFixedHeights() {
	for _, c := range []struct {
		name  string
		scene layout.Scene
	}{
		{"island", layout.Scene{Shape: layout.Island, StateClass: "fazai-thinking", Label: "Thinking"}},
		{"listening banner", layout.Scene{Shape: layout.Banner, StateClass: "fazai-listening",
			Stable: "open the fazai repo on github", Tentative: "and"}},
		{"step banner", layout.Scene{Shape: layout.Banner, StateClass: "fazai-acting",
			Label: "Opening the browser", Count: "Step 2"}},
	} {
		l.show(c.scene, nil)
		want := layout.Height(c.scene.Shape, 0, 0)
		if got := l.height(); got != want {
			l.t.Errorf("%s: capsule is %d high, want %d", c.name, got, want)
		}
		if minH, _, _, _ := l.h.w.capsule.Measure(gtk.OrientationVertical, l.h.sizeW); minH > want {
			l.t.Errorf("%s: capsule minimum height %d exceeds its fixed height %d", c.name, minH, want)
		}
	}
}

// A panel taller than the output allows is capped, gets its scrollbar once it has stopped
// moving, and scrolls. The next banner drops the scrollbar before it starts to shrink, so
// the scrollbar's minimum never holds the morph or the banner open.
func (l *liveHUD) checkOverflow() {
	long := strings.Repeat("The request failed and the error goes on for many lines. ", 120)
	panel := layout.Scene{Shape: layout.Panel, StateClass: "fazai-error", Label: "Error", Close: true, Error: long}
	scrollbarMoving := false
	l.show(panel, func() {
		if !l.h.pose.Settled() && vPolicy(l.h.w) != gtk.PolicyExternal {
			scrollbarMoving = true
		}
	})
	if scrollbarMoving {
		l.t.Error("overflowing panel: the scrollbar came while the capsule was still moving")
	}
	capped := layout.Height(layout.Panel, math.MaxInt32/2, l.outputH())
	if got := l.height(); got != capped {
		l.t.Errorf("overflowing panel: capsule is %d high, want the output cap %d", got, capped)
	}
	if v := vPolicy(l.h.w); v != gtk.PolicyAutomatic {
		l.t.Errorf("overflowing panel at rest: vertical scrollbar policy %v, want automatic", v)
	}
	if !gtk.BaseWidget(l.h.w.clip.VScrollbar()).ChildVisible() {
		l.t.Error("overflowing panel at rest: the scrollbar is not shown")
	}
	adj := l.h.w.clip.VAdjustment()
	if adj.Upper() <= adj.PageSize() {
		l.t.Fatalf("overflowing panel: content %.0f fits the page %.0f", adj.Upper(), adj.PageSize())
	}
	adj.SetValue(adj.Upper())
	l.settle(nil)
	if adj.Value() <= 0 {
		l.t.Error("overflowing panel does not scroll")
	}

	banner := layout.Scene{Shape: layout.Banner, StateClass: "fazai-listening", Stable: "open the fazai repo"}
	l.h.apply(banner)
	if v := vPolicy(l.h.w); v != gtk.PolicyExternal {
		l.t.Errorf("banner after an overflowing panel: vertical scrollbar policy %v as the morph starts, want external", v)
	}
	l.settle(nil)
	if got := l.height(); got != style.BannerH {
		l.t.Errorf("banner after an overflowing panel: capsule is %d high, want %d", got, style.BannerH)
	}
}

// The close button sits at the header's right end whether or not a label fills the
// header: the entry (no label) must put it where the result does, never beside the
// lead mark.
func (l *liveHUD) checkCloseRail() {
	right := map[string]float32{}
	for _, c := range []struct {
		name  string
		scene layout.Scene
	}{
		{"result", layout.Scene{Shape: layout.Panel, StateClass: "fazai-done", Label: "Done", Count: "5 steps",
			Close: true, Reply: "Done.", ReplyFinal: true}},
		{"entry", layout.Scene{Shape: layout.Panel, Close: true, Entry: true, Keyboard: layout.KeyboardOnDemand}},
	} {
		l.show(c.scene, nil)
		b, ok := l.h.w.close.ComputeBounds(l.h.w.capsule)
		if !ok {
			l.t.Fatalf("%s: close button has no bounds in the capsule", c.name)
		}
		right[c.name] = b.X() + b.Width()
		f, ok := l.h.w.field.ComputeBounds(l.h.w.capsule)
		if !ok {
			l.t.Fatalf("%s: lead mark has no bounds in the capsule", c.name)
		}
		// Anything less than half the capsule between them is hugging the mark.
		if gap := b.X() - (f.X() + f.Width()); gap < float32(l.h.sizeW)/2 {
			l.t.Errorf("%s: close button is %.0f px from the lead mark", c.name, gap)
		}
	}
	if d := right["entry"] - right["result"]; d < -0.5 || d > 0.5 {
		l.t.Errorf("entry close right edge %.1f, result %.1f: want the same rail", right["entry"], right["result"])
	}
}

// replyScene is a reply panel: final, closable and done unless streaming.
func replyScene(turn int, text string, final, expanded bool) layout.Scene {
	s := layout.Scene{Shape: layout.Panel, StateClass: "fazai-done", Label: "Done", Close: final,
		Reply: text, ReplyTurn: turn, ReplyFinal: final, Expanded: expanded}
	if !final {
		s.StateClass, s.Label = "fazai-thinking", "Thinking"
	}
	return s
}

// replyCard is the reply as laid out: the card's height in the capsule, the text's own
// height at the card's width and its line count.
type replyCard struct {
	height, text, lines int
}

func (l *liveHUD) replyCard() replyCard {
	l.t.Helper()
	w := l.h.w
	b, ok := w.replyScroll.ComputeBounds(w.capsule)
	if !ok {
		l.t.Fatal("reply card has no bounds in the capsule")
	}
	_, text, _, _ := w.reply.Measure(gtk.OrientationVertical, max(1, w.reply.Width()))
	return replyCard{
		height: int(math.Round(float64(b.Height()))),
		text:   text,
		lines:  w.reply.Layout().LineCount(),
	}
}

// fitsText checks that the card is exactly as tall as its text: no blank band below a
// short reply.
func (l *liveHUD) fitsText(name string) replyCard {
	l.t.Helper()
	c := l.replyCard()
	if c.height != c.text {
		l.t.Errorf("%s: reply card is %d high for %d of text (%d lines)", name, c.height, c.text, c.lines)
	}
	return c
}

// capped checks that the card stops at want and the rest of the text scrolls.
func (l *liveHUD) capped(name string, want int) {
	l.t.Helper()
	c := l.replyCard()
	if c.height != want {
		l.t.Errorf("%s: reply card is %d high, want the cap %d (text %d, %d lines)", name, c.height, want, c.text, c.lines)
	}
	if c.text <= want {
		l.t.Fatalf("%s: text %d fits the cap %d; the case needs a longer reply", name, c.text, want)
	}
	adj := l.h.w.replyScroll.VAdjustment()
	if adj.Upper() <= adj.PageSize() {
		l.t.Errorf("%s: reply content %.0f fits the page %.0f", name, adj.Upper(), adj.PageSize())
	}
}

func (l *liveHUD) expandShown(name string, want bool) {
	l.t.Helper()
	if got := l.h.w.expand.Visible(); got != want {
		l.t.Errorf("%s: expand button shown %v, want %v", name, got, want)
	}
}

// The reply card is as tall as its text, from one line up to the collapsed cap; expanded,
// up to the open cap; past a cap it scrolls. M1 showed a one-line reply in a fixed
// three-line block: the collapsed cap was also the card's minimum, and the vertical
// scrollbar's own minimum (46 under Adwaita) held a short card open too.
func (l *liveHUD) checkReplyCard() {
	const oneLine = "Done."
	l.show(replyScene(10, oneLine, true, false), nil)
	if c := l.fitsText("one-line reply on a fresh capsule"); c.lines != 1 {
		l.t.Errorf("one-line reply: laid out in %d lines", c.lines)
	}
	l.expandShown("one-line reply", false)
	short := l.height()
	l.screenshot("widgets-reply-one-line")

	// Literal lines stay lines, verbatim; two of them fit the collapsed cap.
	const twoLines = "First line\nsecond line"
	l.show(replyScene(11, twoLines, true, false), nil)
	if got := l.h.w.reply.Text(); got != twoLines {
		l.t.Errorf("multiline reply: label shows %q, want %q", got, twoLines)
	}
	if c := l.fitsText("two-line reply"); c.lines != 2 {
		l.t.Errorf("two-line reply: laid out in %d lines", c.lines)
	}
	l.expandShown("two-line reply", false)

	// Streaming in one turn: the card grows with the text, then stops at the collapsed cap.
	l.show(replyScene(12, "Sure", false, false), nil)
	l.fitsText("first delta")
	l.show(replyScene(12, "Sure\nopening the browser", false, false), nil)
	if c := l.fitsText("second delta"); c.lines != 2 {
		l.t.Errorf("second delta: laid out in %d lines", c.lines)
	}
	many := "Sure\nopening the browser\n" + strings.Repeat("then the next step of the plan\n", 6)
	l.show(replyScene(12, many, false, false), nil)
	l.capped("streamed past the collapsed cap", replyClosed)
	l.expandShown("streamed past the collapsed cap", true)

	// A reply between the caps opens to its own height, not to the open cap.
	l.show(replyScene(12, many, true, true), nil)
	l.fitsText("expanded medium reply")

	// A long reply: collapsed at its cap, expanded at the open cap and scrolling, collapsed again.
	long := strings.Repeat("The page lists every open issue with its labels and the last comment. ", 60)
	l.show(replyScene(13, long, true, false), nil)
	l.capped("long reply", replyClosed)
	l.expandShown("long reply", true)
	l.show(replyScene(13, long, true, true), nil)
	l.opened("expanded long reply")
	l.screenshot("widgets-reply-expanded")
	adj := l.h.w.replyScroll.VAdjustment()
	adj.SetValue(adj.Upper())
	l.settle(nil)
	if adj.Value() <= 0 {
		l.t.Error("expanded long reply does not scroll")
	}
	l.show(replyScene(13, long, true, false), nil)
	l.capped("collapsed long reply", replyClosed)

	// Expanded and scrolled, then the next turn answers in one line: the card closes onto
	// that line, at the top, with no expand button, and never shows a blank band while the
	// capsule shrinks.
	l.show(replyScene(14, long, true, true), nil)
	adj.SetValue(adj.Upper())
	l.settle(nil)
	frames, blank := 0, 0
	l.show(replyScene(15, oneLine, true, false), func() {
		if frames++; frames <= layoutLag {
			return
		}
		if c := l.replyCard(); c.height > c.text {
			blank = max(blank, c.height-c.text)
		}
	})
	if blank > 0 {
		l.t.Errorf("one-line reply after a long one: a %d px blank band showed while shrinking", blank)
	}
	if c := l.fitsText("one-line reply after a long one"); c.lines != 1 {
		l.t.Errorf("one-line reply after a long one: laid out in %d lines", c.lines)
	}
	l.expandShown("one-line reply after a long one", false)
	if v := l.h.w.replyScroll.VAdjustment().Value(); v != 0 {
		l.t.Errorf("one-line reply after a long one: scrolled to %.0f, want the top", v)
	}
	if got := l.height(); got != short {
		l.t.Errorf("one-line reply after a long one: capsule is %d high, a fresh one is %d", got, short)
	}
	l.screenshot("widgets-reply-after-long")
}

// opened checks an expanded long reply: the card opens to the open cap. A panel the
// output caps first has less room: the capsule stops at the output's cap, the card takes
// what is left past the collapsed cap, and the reply scrolls inside the card, not the panel.
func (l *liveHUD) opened(name string) {
	l.t.Helper()
	c := l.replyCard()
	if c.text <= replyOpen {
		l.t.Fatalf("%s: text %d fits the open cap %d; the case needs a longer reply", name, c.text, replyOpen)
	}
	outCap := layout.Height(layout.Panel, math.MaxInt32/2, l.outputH())
	if got := l.height(); got < outCap {
		if c.height != replyOpen {
			l.t.Errorf("%s: reply card is %d high in a %d capsule, want the open cap %d", name, c.height, got, replyOpen)
		}
	} else {
		if got > outCap {
			l.t.Errorf("%s: capsule is %d high, past the output cap %d", name, got, outCap)
		}
		if c.height <= replyClosed || c.height > replyOpen {
			l.t.Errorf("%s: reply card is %d high in the output-capped capsule, want past %d and at most %d",
				name, c.height, replyClosed, replyOpen)
		}
		if clip := l.h.w.clip.VAdjustment(); clip.Upper() > clip.PageSize()+0.5 {
			l.t.Errorf("%s: the panel scrolls (content %.0f, page %.0f) instead of the reply card", name,
				clip.Upper(), clip.PageSize())
		}
	}
	adj := l.h.w.replyScroll.VAdjustment()
	if adj.Upper() <= adj.PageSize() {
		l.t.Errorf("%s: reply content %.0f fits the page %.0f", name, adj.Upper(), adj.PageSize())
	}
}

// screenshot captures the output the HUD is on with grim, checks that the capsule in the
// frame is as tall as GTK laid it out, and writes the PNG to the log between the
// live-capture.sh markers, so uitest.Extract recovers it from the Boat log. The capsule is
// the band of rows with a pixel off the background (the output's bottom-left corner, far from
// the top-centered capsule); the shadow on the private sway's black background stays black.
func (l *liveHUD) screenshot(scene string) {
	l.t.Helper()
	native := l.h.w.win.Widget.Native()
	if native == nil || native.Surface() == nil {
		l.t.Fatalf("%s: the HUD has no surface to capture", scene)
	}
	monitor := l.h.display.MonitorAtSurface(native.Surface())
	if monitor == nil {
		l.t.Fatalf("%s: the HUD is not on an output", scene)
	}
	output, scale := monitor.Connector(), monitor.ScaleFactor()
	path := filepath.Join(l.t.TempDir(), uitest.PNGName(scene, output))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "grim", "-o", output, path).CombinedOutput(); err != nil {
		l.t.Fatalf("%s: grim -o %s: %v (%s)", scene, output, err, strings.TrimSpace(string(out)))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		l.t.Fatalf("%s: read capture: %v", scene, err)
	}
	fmt.Printf("%sscene=%s output=%s scale=%d\n%s\n%s\n", uitest.BeginMarker, scene, output, scale,
		base64.StdEncoding.EncodeToString(raw), uitest.EndMarker)

	s, err := uitest.LoadPNG(path)
	if err != nil {
		l.t.Fatalf("%s: %v", scene, err)
	}
	size := s.Size()
	bg, err := s.At(image.Pt(0, size.Y-1))
	if err != nil {
		l.t.Fatalf("%s: %v", scene, err)
	}
	off := func(a, b uint8) bool { return max(a, b)-min(a, b) > 2 }
	top, bottom := -1, -1
	for y := range size.Y {
		for x := range size.X {
			c, err := s.At(image.Pt(x, y))
			if err != nil {
				l.t.Fatalf("%s: %v", scene, err)
			}
			if off(c.R, bg.R) || off(c.G, bg.G) || off(c.B, bg.B) {
				if top < 0 {
					top = y
				}
				bottom = y
				break
			}
		}
	}
	if top < 0 {
		l.t.Fatalf("%s: the capture shows no capsule", scene)
	}
	got, want := bottom-top+1, l.height()*scale
	if got < want-1 || got > want+1 {
		l.t.Errorf("%s: the capsule is %d px high in the capture, GTK laid out %d px", scene, got, want)
	}
}
