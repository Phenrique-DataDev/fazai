//go:build linux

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
	"strings"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// resizeOutputName is the output live-capture.sh's private sway runs TestLiveWidgets on.
const resizeOutputName = "HEADLESS-1"

// outputSize is a logical output size; the output keeps its scale while it is resized.
type outputSize struct{ w, h int }

func (s outputSize) String() string { return fmt.Sprintf("%dx%d", s.w, s.h) }

// checkOutputResize resizes the HUD's own output under a shown, settled capsule and checks
// the capsule by its pixels: centred across the output, flush with the top margin, as wide
// as layout.Width and as tall as layout.Height allow on the output's new size, and exactly
// where the Placement it reports puts it (the overlay keeps that rect clear). Resizing an
// output sends the surface no enter, so this is the case a monitor change does not cover.
//
// Each capped panel goes through: shown on the original output; grown under it; shrunk under
// it, narrower than the open panel and short; hidden and shown fresh on the shrunk output;
// grown back to the original under it. A still capsule must match what a fresh map on the
// same size shows. The original size is restored on exit and the capsule is hidden.
//
// Every step is captured and checked; only the error panel's two still captures are
// exported, which keeps the Boat log small enough to arrive whole.
func (l *liveHUD) checkOutputResize() {
	l.t.Helper()
	h := l.h
	errPanel := layout.Scene{Shape: layout.Panel, StateClass: "fazai-error", Label: "Error", Close: true,
		Error: strings.Repeat("The request failed and the error goes on for many lines. ", 120)}
	longReply := replyScene(20, strings.Repeat("The page lists every open issue with its labels and the last comment. ", 60), true, true)

	l.show(errPanel, nil)
	mon := h.placed.Monitor
	if mon == nil {
		l.t.Fatal("resize: the shown capsule has no placement")
	}
	name, scale := mon.Connector(), mon.ScaleFactor()
	// live-capture.sh's one private output; anything else is not this harness's to resize.
	if name != resizeOutputName {
		l.t.Fatalf("resize: the capsule is on %q, want the harness output %s", name, resizeOutputName)
	}
	g := mon.Geometry()
	orig := outputSize{g.Width(), g.Height()}
	// Wider than any capsule, taller than an open reply needs; then narrower than the open
	// panel with its shadow room, and short enough to cap every panel.
	grow := outputSize{1280, 800}
	shrink := outputSize{400, 300}
	if orig == grow || orig == shrink {
		l.t.Fatalf("resize: the output already is %v", orig)
	}
	defer l.resizeOutput(mon, name, scale, orig)

	// tallCapped: the grown output still caps the panel; the reply opens to its own height.
	// The scene names are the exported captures; "" captures without exporting.
	for _, c := range []struct {
		name        string
		scene       layout.Scene
		tallCapped  bool
		grownPNG    string
		shrunkenPNG string
	}{
		{"error panel", errPanel, true, "resize-error-still-grown", "resize-error-still-shrunk"},
		{"expanded long reply", longReply, false, "", ""},
	} {
		l.show(c.scene, nil)
		base := l.placedOK(c.name+" on "+orig.String(), "", mon, scale, true)
		if want := layout.Height(layout.Panel, math.MaxInt32/2, orig.h) * scale; base.Dy() != want {
			l.t.Fatalf("resize: %s on %v: %d px high, want the output cap %d; the case needs a capped panel",
				c.name, orig, base.Dy(), want)
		}

		l.resizeOutput(mon, name, scale, grow)
		still := l.placedOK(c.name+" still, grown to "+grow.String(), c.grownPNG, mon, scale, c.tallCapped)
		l.wantFresh(c.name, c.scene, grow, mon, scale, c.tallCapped, still)
		if still.Dy() <= base.Dy() {
			l.t.Errorf("resize: %s grown to %v: %d px high, was %d capped on %v; want it to grow",
				c.name, grow, still.Dy(), base.Dy(), orig)
		}

		l.resizeOutput(mon, name, scale, shrink)
		still = l.placedOK(c.name+" still, shrunk to "+shrink.String(), c.shrunkenPNG, mon, scale, true)
		l.wantFresh(c.name, c.scene, shrink, mon, scale, true, still)

		l.resizeOutput(mon, name, scale, orig)
		still = l.placedOK(c.name+" still, back to "+orig.String(), "", mon, scale, true)
		if !nearRect(still, base) {
			l.t.Errorf("resize: %s back on %v at %v, first shown at %v", c.name, orig, still, base)
		}
	}
	l.resizeOutput(mon, name, scale, shrink)
	l.checkYoloNarrow()
	h.apply(layout.Scene{Shape: layout.Hidden})
	l.iterate("resize: final fade out", func() bool { return !h.w.win.Visible() })
}

// checkYoloNarrow checks the Yolo marker on the narrowed output, where the panel and banner
// are bounded by the output: the marker stays inside the capsule and does not overlap the
// lead, counter, close control, or an approval's controls.
func (l *liveHUD) checkYoloNarrow() {
	l.t.Helper()
	w := l.h.w
	step := hudmodel.View{Visible: true, State: core.StateActing, Turn: 7, Yolo: true,
		HasStep: true, Step: hudmodel.Step{ID: "s7", Title: "Clicking the button in a very long window title that will not fit"},
		StepCount: 12}
	question := hudmodel.View{Visible: true, State: core.StateWaiting, Turn: 8, Yolo: true,
		HasApproval: true, Approval: hudmodel.Approval{
			ID: "a-narrow", Title: "Run a command?", Risk: "Changes files",
			Detail: "rm -rf ./build && make all",
		}}
	reply := hudmodel.View{Visible: true, State: core.StateDone, Turn: 9, Yolo: true,
		AssistantMessage:  "Done. The page lists every open issue with its labels and the last comment.",
		AssistantComplete: true, HasUsage: true, Usage: core.Usage{Steps: 5}}

	l.show(layout.Present(hudmodel.View{Visible: false, State: core.StateIdle, Yolo: true}), nil)
	l.checkHeaderFits("empty idle")
	l.widgetInCapsule("empty idle", "yolo marker", w.yolo)
	for _, c := range []struct {
		name string
		wd   gtk.Widgetter
	}{
		{"status label", w.label}, {"live words", w.words}, {"counter", w.count}, {"close", w.close},
	} {
		if gtk.BaseWidget(c.wd).Visible() {
			l.t.Errorf("empty idle: %s is shown", c.name)
		}
	}

	l.show(layout.Present(step), nil)
	l.checkHeaderFits("long step")
	l.widgetInCapsule("long step", "yolo marker", w.yolo)
	l.widgetInCapsule("long step", "step title", w.label)
	l.widgetInCapsule("long step", "step count", w.count)
	if got := w.label.Text(); got != step.Step.Title {
		l.t.Errorf("long step: title shows %q, want %q", got, step.Step.Title)
	}
	if got := w.count.Text(); got != copybook.StepN(12) {
		l.t.Errorf("long step: count shows %q, want %q", got, copybook.StepN(12))
	}

	l.show(layout.Present(question), nil)
	l.checkHeaderFits("approval question")
	l.widgetInCapsule("approval question", "yolo marker", w.yolo)
	l.widgetInCapsule("approval question", "approval title", w.approvalTitle)
	l.widgetInCapsule("approval question", "approval detail", w.detailScroll)
	l.widgetInCapsule("approval question", "answer row", w.answer)
	if got := w.label.Text(); got != copybook.Text(copybook.HUDWaiting) {
		l.t.Errorf("approval question: label shows %q, want %q", got, copybook.Text(copybook.HUDWaiting))
	}
	if w.deny == nil || w.allow == nil {
		l.t.Error("approval question: Deny and Allow are not built")
	} else {
		l.widgetInCapsule("approval question", "deny button", w.deny)
		l.widgetInCapsule("approval question", "allow button", w.allow)
	}

	l.show(layout.Present(reply), nil)
	l.checkHeaderFits("reply")
	l.widgetInCapsule("reply", "yolo marker", w.yolo)
	l.widgetInCapsule("reply", "reply text", w.replyScroll)
	l.widgetInCapsule("reply", "counter", w.count)
	l.widgetInCapsule("reply", "close", w.close)
}

// checkHeaderFits checks the visible header children lie inside the capsule in order with
// no overlap.
func (l *liveHUD) checkHeaderFits(scene string) {
	l.t.Helper()
	w := l.h.w
	cw := float32(gtk.BaseWidget(w.capsule).Width())
	prevRight, prevName := float32(0), ""
	for _, c := range []struct {
		name string
		wd   gtk.Widgetter
	}{
		{"lead mark", w.field}, {"status label", w.label}, {"live words", w.words},
		{"yolo marker", w.yolo}, {"counter", w.count}, {"close", w.close},
	} {
		wd := gtk.BaseWidget(c.wd)
		if !wd.Visible() {
			continue
		}
		r, ok := wd.ComputeBounds(w.capsule)
		if !ok || r.Width() <= 0 || r.Height() <= 0 {
			l.t.Errorf("%s: %s has no bounds in the capsule", scene, c.name)
			continue
		}
		if r.X() < -0.5 || r.X()+r.Width() > cw+0.5 {
			l.t.Errorf("%s: %s at x %.1f..%.1f is outside the %.1f capsule", scene, c.name,
				r.X(), r.X()+r.Width(), cw)
		}
		if prevName != "" && r.X() < prevRight-0.5 {
			l.t.Errorf("%s: %s at x %.1f overlaps %s ending at %.1f", scene, c.name, r.X(), prevName, prevRight)
		}
		prevRight, prevName = r.X()+r.Width(), c.name
	}
}

// widgetInCapsule checks wd is visible and lies inside the capsule's width.
func (l *liveHUD) widgetInCapsule(scene, name string, wd gtk.Widgetter) {
	l.t.Helper()
	w := gtk.BaseWidget(wd)
	if !w.Visible() {
		l.t.Errorf("%s: %s is hidden", scene, name)
		return
	}
	r, ok := w.ComputeBounds(l.h.w.capsule)
	if !ok || r.Width() <= 0 || r.Height() <= 0 {
		l.t.Errorf("%s: %s has no bounds in the capsule", scene, name)
		return
	}
	cw := float32(gtk.BaseWidget(l.h.w.capsule).Width())
	if r.X() < -0.5 || r.Y() < -0.5 || r.X()+r.Width() > cw+0.5 {
		l.t.Errorf("%s: %s at %.1f,%.1f %.1fx%.1f is outside the %.1f-wide capsule",
			scene, name, r.X(), r.Y(), r.Width(), r.Height(), cw)
	}
}

// wantFresh hides the capsule, shows s again from scratch on the resized output and checks
// that the still capsule, at still, matched it; the fresh one stays shown.
func (l *liveHUD) wantFresh(name string, s layout.Scene, size outputSize, mon *gdk.Monitor, scale int, capped bool, still image.Rectangle) {
	l.t.Helper()
	h := l.h
	h.apply(layout.Scene{Shape: layout.Hidden})
	l.iterate("resize: fade out on "+size.String(), func() bool { return !h.w.win.Visible() })
	l.show(s, nil)
	fresh := l.placedOK(name+" fresh on "+size.String(), "", mon, scale, capped)
	if !nearRect(still, fresh) {
		l.t.Errorf("resize: %s on %v: still at %v px, a fresh map at %v px", name, size, still, fresh)
	}
}

// resizeOutput sets the private sway's output to size, at the same scale, and waits for GDK
// to see it and the capsule to come to rest.
func (l *liveHUD) resizeOutput(mon *gdk.Monitor, name string, scale int, size outputSize) {
	l.t.Helper()
	// One argument, as live-capture.sh sends it: split up, swaymsg would parse --custom as
	// its own option.
	cmd := fmt.Sprintf("output %s mode --custom %dx%d scale %d pos 0 0", name, size.w*scale, size.h*scale, scale)
	l.run("swaymsg "+cmd, "swaymsg", "-s", l.swaySock(), cmd)
	l.iterate("resize: monitor "+name+" at "+size.String(), func() bool {
		g := mon.Geometry()
		return g != nil && g.Width() == size.w && g.Height() == size.h
	})
	if l.h.w.win.Visible() {
		l.settle(nil)
	}
}

// placedOK captures the capsule's output and checks the capsule's pixels against the
// output's current size, the HUD's own layout and the placement it reports. capped asks
// for the panel's output cap as its exact height. A scene name exports the capture. It
// returns the capsule in device px.
func (l *liveHUD) placedOK(what, scene string, mon *gdk.Monitor, scale int, capped bool) image.Rectangle {
	l.t.Helper()
	h := l.h
	g := mon.Geometry()
	outW, outH := g.Width(), g.Height()
	c := l.grab("resize: "+what, mon.Connector(), scale, scene != "")
	if want := image.Pt(outW*scale, outH*scale); c.size != want {
		l.t.Fatalf("resize: %s: the capture is %v px, want the %d×%d output at ×%d, %v px",
			what, c.size, outW, outH, scale, want)
	}
	if scene != "" {
		fmt.Printf("%sscene=%s output=%s scale=%d\n%s\n%s\n", uitest.BeginMarker, scene, mon.Connector(), scale,
			base64.StdEncoding.EncodeToString(c.raw), uitest.EndMarker)
	}
	px := c.drawn
	if px.Empty() {
		l.t.Fatalf("resize: %s: the capture shows no capsule", what)
	}
	near := func(got, want int) bool { return got >= want-1 && got <= want+1 }

	wantW := layout.Width(layout.Panel, outW)
	if !near(px.Dx(), wantW*scale) {
		l.t.Errorf("resize: %s: capsule %d px wide on a %d wide output, want %d (×%d)", what, px.Dx(), outW, wantW, scale)
	}
	if d := outW*scale - (px.Min.X + px.Max.X); d < -scale || d > scale {
		l.t.Errorf("resize: %s: capsule at x %d..%d px on a %d px wide output, want centred", what,
			px.Min.X, px.Max.X, outW*scale)
	}
	if !near(px.Min.Y, style.HUDMarginTop*scale) {
		l.t.Errorf("resize: %s: capsule top at %d px, want %d", what, px.Min.Y, style.HUDMarginTop*scale)
	}
	outCap := layout.Height(layout.Panel, math.MaxInt32/2, outH)
	if capped && !near(px.Dy(), outCap*scale) {
		l.t.Errorf("resize: %s: capsule %d px high, want the output cap %d (×%d)", what, px.Dy(), outCap, scale)
	}
	if !capped && px.Dy() > outCap*scale+1 {
		l.t.Errorf("resize: %s: capsule %d px high, past the output cap %d (×%d)", what, px.Dy(), outCap, scale)
	}

	// The overlay keeps Placement.On, on the output's current size, clear for the capsule.
	p := h.placed
	if monitorID(p.Monitor) != monitorID(mon) {
		l.t.Errorf("resize: %s: placement on monitor %s, want %s", what, connector(p.Monitor), mon.Connector())
		return px
	}
	on := p.On(outW, outH)
	logical := image.Rect(on.X*scale, on.Y*scale, (on.X+on.W)*scale, (on.Y+on.H)*scale)
	if !nearRect(px, logical) {
		l.t.Errorf("resize: %s: placement puts the capsule at %+v (%v px), the capture shows %v px",
			what, on, logical, px)
	}
	if p.Rect != h.region {
		l.t.Errorf("resize: %s: placement rect %+v, input region %+v", what, p.Rect, h.region)
	}
	return px
}

// resizeCapture is one grim frame of an output: its size, the bounds of every pixel off the
// background, and the PNG itself when it is to be exported.
type resizeCapture struct {
	size  image.Point
	drawn image.Rectangle
	raw   []byte
}

// grab captures output with grim, at scale when it is positive, and scans the frame, both
// off the GTK thread while the main loop keeps iterating. keep holds on to the PNG.
func (l *liveHUD) grab(what, output string, scale int, keep bool) resizeCapture {
	l.t.Helper()
	path := filepath.Join(l.t.TempDir(), output+".png")
	args := []string{"-o", output}
	if scale > 0 {
		args = append(args, "-s", fmt.Sprint(scale))
	}
	args = append(args, path)
	var c resizeCapture
	l.offThread(what+": grim -o "+output, func() error {
		ctx, cancel := context.WithTimeout(l.t.Context(), commandBudget)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "grim", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
		}
		var err error
		c, err = scanCapture(path, keep)
		return err
	})
	return c
}

// scanCapture reads a capture and bounds every pixel off the background, the output's
// bottom-left corner, far from the top-centred capsule. Nothing else is drawn on the
// private sway's outputs, and the capsule's shadow stays black on their black background.
func scanCapture(path string, keep bool) (resizeCapture, error) {
	var c resizeCapture
	s, err := uitest.LoadPNG(path)
	if err != nil {
		return c, err
	}
	if keep {
		if c.raw, err = os.ReadFile(path); err != nil {
			return c, err
		}
	}
	c.size = s.Size()
	bg, err := s.At(image.Pt(0, c.size.Y-1))
	if err != nil {
		return c, err
	}
	off := func(a, b uint8) bool { return max(a, b)-min(a, b) > 2 }
	for y := range c.size.Y {
		for x := range c.size.X {
			px, err := s.At(image.Pt(x, y))
			if err != nil {
				return c, err
			}
			if off(px.R, bg.R) || off(px.G, bg.G) || off(px.B, bg.B) {
				c.drawn = c.drawn.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return c, nil
}

// nearRect reports two rectangles within one device pixel on every side.
func nearRect(a, b image.Rectangle) bool {
	d := func(x, y int) bool { return x-y >= -1 && x-y <= 1 }
	return d(a.Min.X, b.Min.X) && d(a.Min.Y, b.Min.Y) && d(a.Max.X, b.Max.X) && d(a.Max.Y, b.Max.Y)
}
