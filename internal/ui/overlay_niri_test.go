//go:build !windows

package ui

// Live click-through overlay proof on a private niri winit session (Boat only,
// driven by internal/ui/testdata/live-niri.sh). One output, real App.NewApp,
// real wayland.Screen captures at full size — the same things the multi-output
// sway suite proves, independently, on niri — plus HUD/canvas stacking: both stay
// on the overlay layer, the HUD stacks above the canvas, and a highlight's dim
// spares the HUD and an 8 logical px margin around it.
//
// Scene flow: bare base -> paused HUD (static frame) -> arrow passing under the HUD
// -> highlight (dim with a hole) -> HideForCapture twice (all fazai surfaces hidden
// mid-fn, then the same dimmed frame back) -> highlight cleared (arrow frame) ->
// arrow cleared (paused HUD frame).

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"math"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// minAnnPixels is the diff count that counts as a meaningful annotation change.
const minAnnPixels = 256

// hudDimMargin is the logical room a highlight's dim leaves clear around the HUD.
const hudDimMargin = style.Space8

func TestLiveNiriOverlay(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireNiriOutputs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	// Runtime check before trusting the harness layout: the real Wayland
	// registry must report exactly the outputs live-niri.sh discovered via
	// niri IPC, and screencopy must work on the named output.
	screen := &wayland.Screen{}
	outs, err := screen.Outputs(ctx)
	if err != nil {
		t.Fatalf("wayland outputs: %v", err)
	}
	if len(outs) != 1 {
		t.Fatalf("private niri session has %d outputs, want 1", len(outs))
	}
	if err := env.CheckOutputs(outs, env.Names()); err != nil {
		t.Fatalf("wayland outputs disagree with harness layout: %v", err)
	}

	shotE := func() (desktop.Capture, error) {
		c, err := screen.Capture(ctx, env.Focus)
		if err != nil {
			return c, err
		}
		return c, uitest.CheckFullSize(c)
	}
	shot := func() desktop.Capture {
		c, err := shotE()
		if err != nil {
			t.Fatalf("capture %s: %v", env.Focus, err)
		}
		return c
	}
	// diff counts exactly-different pixels within the region.
	diff := func(a, b desktop.Capture, within image.Rectangle) int {
		n, err := uitest.DiffPixels(a.Image, b.Image, within, 0)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	save := func(scene string, c desktop.Capture) error {
		return uitest.WriteCapture(env.Dir, scene, c)
	}
	saveT := func(scene string, c desktop.Capture) {
		if err := save(scene, c); err != nil {
			t.Fatalf("write %s: %v", scene, err)
		}
	}
	full := func(c desktop.Capture) image.Rectangle { return c.Image.Bounds() }
	// same reports, without stopping, unless got equals want exactly within region; the
	// frame is already saved, and later steps still run so one red run shows every failure.
	same := func(what string, got, want desktop.Capture, region image.Rectangle) {
		t.Helper()
		if n := diff(got, want, region); n != 0 {
			t.Errorf("%s: %d pixels differ within %v", what, n, region)
		}
	}

	// stable returns a frame satisfying ok (nil = any) that is pixel-identical
	// to the previous frame: the settled state, not a mid-animation one.
	stable := func(what string, ok func(desktop.Capture) bool) desktop.Capture {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		var prev desktop.Capture
		for {
			c := shot()
			if ok == nil || ok(c) {
				if prev.Image != nil && diff(prev, c, full(c)) == 0 {
					return c
				}
				prev = c
			} else {
				prev = desktop.Capture{}
			}
			if time.Now().After(deadline) {
				if err := save("niri-stuck-"+what, c); err != nil {
					t.Logf("saving stuck frame: %v", err)
				}
				t.Fatalf("%s did not reach a stable frame", what)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	ctl := newTestController(core.Status{
		State:        core.StateIdle,
		Conversation: core.Conversation{ID: "niri-1"},
		Settings:     core.DefaultSettings(),
	})
	app := NewApp()
	ov := app.Overlay()
	stop := startTestApp(t, app, ctl, true)

	// Activation barrier: returns only after GTK is up and a hide/restore round
	// has presented, so every surface is in its intended state.
	actCtx, actCancel := context.WithTimeout(ctx, 10*time.Second)
	defer actCancel()
	if err := ov.HideForCapture(actCtx, func() error { return nil }); err != nil {
		t.Fatalf("activation barrier failed: %v", err)
	}

	base := stable("base", nil)
	saveT("niri-base", base)

	// A paused HUD is a static frame (no caret, no timers) once the morph ends.
	ctl.Publish(core.Event{Kind: core.EvState, Conversation: "niri-1", Turn: 1,
		State: core.StatePaused, Text: "You moved the mouse"})
	paused := stable("paused", func(c desktop.Capture) bool {
		return diff(c, base, full(c)) > 0
	})
	saveT("niri-paused", paused)

	// Every region below derives from the reported layout and the captured capsule;
	// nothing assumes a screen size or the HUD's metrics.
	lo := env.Layout[env.Focus].Logical
	capsule, err := niriCapsule(paused.Image, base.Image)
	if err != nil {
		t.Fatalf("finding the paused HUD capsule: %v", err)
	}
	capL := niriLogical(paused, capsule)
	excl := uitest.CaptureRect(paused, desktop.Rect{
		X: capL.X - hudDimMargin, Y: capL.Y - hudDimMargin,
		W: capL.W + 2*hudDimMargin, H: capL.H + 2*hudDimMargin,
	})
	t.Logf("HUD capsule %v px (logical %+v), dim exclusion %v px", capsule, capL, excl)

	// An arrow from the capsule's middle (its straight, opaque body: no corners, no
	// shadow, no top gap) straight down past it. The HUD must hide the part under it;
	// below the exclusion it must show.
	cx := math.Round(capL.X + capL.W/2)
	tipY := math.Round(capL.Y + capL.H + (lo.Y+lo.H-capL.Y-capL.H)*0.35)
	arrowID := ov.Annotate(core.Annotation{Kind: core.AnnArrow,
		From: desktop.Point{X: cx, Y: math.Round(capL.Y + capL.H/2)},
		To:   desktop.Point{X: cx, Y: tipY}, Color: "accent"})
	if arrowID == "" {
		t.Fatal("Overlay.Annotate(arrow) returned an empty id")
	}
	exclBottom := capL.Y + capL.H + hudDimMargin
	below := uitest.CaptureRect(paused, desktop.Rect{X: cx - 16, Y: exclBottom, W: 32, H: tipY - exclBottom})
	if below.Empty() || below.Overlaps(excl) {
		t.Fatalf("arrow band %v is empty or inside the HUD exclusion %v", below, excl)
	}
	annotated := stable("annotated", func(c desktop.Capture) bool {
		return diff(c, paused, below) >= minAnnPixels
	})
	saveT("niri-annotate", annotated)
	same("HUD capsule while the arrow passes under it", annotated, paused, capsule)
	ink := niriInk(annotated.Image, paused.Image)
	t.Logf("arrow ink %v px", ink)

	// A highlight whose hole sits in the lower left, clear of the HUD, its margin and
	// the arrow; probe is a corner the dim must reach.
	holeL := desktop.Rect{
		X: math.Round(lo.X + lo.W*0.08), Y: math.Round(lo.Y + lo.H*0.55),
		W: math.Round(lo.W * 0.25), H: math.Round(lo.H * 0.2),
	}
	hole := uitest.CaptureRect(paused, holeL)
	probe := uitest.CaptureRect(paused, desktop.Rect{X: lo.X + lo.W - 40, Y: lo.Y + lo.H - 40, W: 32, H: 32})
	for _, r := range []image.Rectangle{hole, probe} {
		if r.Empty() || r.Overlaps(excl) || r.Overlaps(ink) {
			t.Fatalf("region %v is empty or meets the HUD exclusion %v or the arrow %v", r, excl, ink)
		}
	}
	if hole.Overlaps(probe) {
		t.Fatalf("hole %v meets the dim probe %v", hole, probe)
	}
	hlID := ov.Annotate(core.Annotation{Kind: core.AnnHighlight, Rect: holeL, Color: "accent"})
	if hlID == "" {
		t.Fatal("Overlay.Annotate(highlight) returned an empty id")
	}
	isDimmed := func(c desktop.Capture) bool { return diff(c, annotated, probe) > 0 }
	dimmed := stable("dimmed", isDimmed)
	saveT("niri-dimmed", dimmed)
	if bad := niriDimViolations(dimmed.Image, annotated.Image, paused.Image, capsule, excl, hole, ink); len(bad) > 0 {
		t.Errorf("highlight dim (frame niri-dimmed): %s", strings.Join(bad, "; "))
	}
	niriRequireOverlayLayers(ctx, t, env.Focus)

	// Inside fn every fazai surface is hidden and presented: the frame must be
	// pixel-identical to the bare base (zero tolerance). Twice, with the dim active,
	// on the same canvas: each restore must bring back the exact dimmed frame.
	for i := 1; i <= 2; i++ {
		capCtx, capCancel := context.WithTimeout(ctx, 10*time.Second)
		err := ov.HideForCapture(capCtx, func() error {
			hidden, err := shotE()
			if err != nil {
				return err
			}
			if err := save(fmt.Sprintf("niri-hidden-%d", i), hidden); err != nil {
				return err
			}
			if n, err := uitest.DiffPixels(hidden.Image, base.Image, full(hidden), 0); err != nil {
				return err
			} else if n != 0 {
				return fmt.Errorf("%d fazai pixels leaked during HideForCapture", n)
			}
			return nil
		})
		capCancel()
		if err != nil {
			t.Fatalf("HideForCapture round %d: %v", i, err)
		}
		restored := stable(fmt.Sprintf("restored-%d", i), isDimmed)
		saveT(fmt.Sprintf("niri-restored-%d", i), restored)
		same(fmt.Sprintf("restored frame %d against the dimmed frame", i), restored, dimmed, full(restored))
	}

	// Clearing the highlight leaves the arrow frame exactly; clearing the arrow, the
	// paused HUD frame (the HUD stays up).
	ov.ClearAnnotations(hlID)
	undimmed := stable("undimmed", func(c desktop.Capture) bool { return diff(c, dimmed, probe) > 0 })
	saveT("niri-undimmed", undimmed)
	same("frame after clearing the highlight against the arrow frame", undimmed, annotated, full(undimmed))
	ov.ClearAnnotations(arrowID)
	cleared := stable("cleared", func(c desktop.Capture) bool { return diff(c, annotated, below) > 0 })
	saveT("niri-cleared", cleared)
	same("cleared frame against the paused frame", cleared, paused, full(cleared))

	if err := stop(); err != nil {
		t.Fatalf("App.Run returned error on shutdown: %v", err)
	}
	if ctl.unsubscribed.Load() != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", ctl.unsubscribed.Load())
	}
}

func niriRGBA(c style.RGB) color.RGBA { return color.RGBA{c.R, c.G, c.B, 0xff} }

// niriCapsule finds the HUD capsule's border box in paused from the palette: the bounding
// box of exact plate pixels the HUD put over base, grown through the hairline border at
// each edge's midpoint (the straight part, clear of the rounded corners and the shadow).
func niriCapsule(paused, base *image.RGBA) (image.Rectangle, error) {
	plate, hair := niriRGBA(style.HUDPlate), niriRGBA(style.HUDHairline)
	b := paused.Bounds()
	var box image.Rectangle
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if p := paused.RGBAAt(x, y); p == plate && p != base.RGBAAt(x, y) {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	if box.Empty() {
		return box, fmt.Errorf("no pixel of the HUD plate %v appeared over the base frame", plate)
	}
	mx, my := (box.Min.X+box.Max.X)/2, (box.Min.Y+box.Max.Y)/2
	for _, p := range []image.Point{{box.Min.X, my}, {box.Max.X - 1, my}, {mx, box.Min.Y}, {mx, box.Max.Y - 1}} {
		if paused.RGBAAt(p.X, p.Y) != plate {
			return box, fmt.Errorf("plate box %v is not one capsule: edge midpoint %v is %v", box, p, paused.RGBAAt(p.X, p.Y))
		}
	}
	isHair := func(x, y int) bool { return image.Pt(x, y).In(b) && paused.RGBAAt(x, y) == hair }
	for isHair(box.Min.X-1, my) {
		box.Min.X--
	}
	for isHair(box.Max.X, my) {
		box.Max.X++
	}
	for isHair(mx, box.Min.Y-1) {
		box.Min.Y--
	}
	for isHair(mx, box.Max.Y) {
		box.Max.Y++
	}
	// The paused HUD shows text: the capsule must hold fully covered label-colour pixels.
	label, text := niriRGBA(style.HUDLabel), 0
	for y := box.Min.Y; y < box.Max.Y; y++ {
		for x := box.Min.X; x < box.Max.X; x++ {
			if paused.RGBAAt(x, y) == label {
				text++
			}
		}
	}
	if text < 64 {
		return box, fmt.Errorf("capsule %v holds only %d pixels of the label colour %v", box, text, label)
	}
	return box, nil
}

// niriLogical maps a pixel rectangle of c to desktop logical coordinates.
func niriLogical(c desktop.Capture, r image.Rectangle) desktop.Rect {
	a := c.ToLogical(float64(r.Min.X), float64(r.Min.Y))
	z := c.ToLogical(float64(r.Max.X), float64(r.Max.Y))
	return desktop.Rect{X: a.X, Y: a.Y, W: z.X - a.X, H: z.Y - a.Y}
}

// niriInk is the bounding box of the pixels an annotation changed: its strokes and halos.
func niriInk(annotated, before *image.RGBA) image.Rectangle {
	var box image.Rectangle
	b := annotated.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if annotated.RGBAAt(x, y) != before.RGBAAt(x, y) {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return box
}

// niriDimViolations checks a highlighted frame hl pixel by pixel against pre, the frame just
// before the highlight, and paused, the frame with no canvas ink:
//   - the capsule (HUD text and opaque body) equals paused;
//   - the rest of the HUD exclusion is undimmed: pre, or paused where the canvas clips its ink;
//   - the hole equals pre;
//   - inside ink nothing is claimed: annotations are drawn above the dim;
//   - every other pixel is dimmed, so differs from pre, except a plate-coloured one, which a
//     plate-coloured dim cannot change.
//
// It returns one line per class with a violation: the count and the first pixels.
func niriDimViolations(hl, pre, paused *image.RGBA, capsule, excl, hole, ink image.Rectangle) []string {
	plate := niriRGBA(style.HUDPlate)
	type tally struct {
		n  int
		at []image.Point
	}
	var hud, gap, cut, dim tally
	add := func(t *tally, x, y int) {
		t.n++
		if len(t.at) < 4 {
			t.at = append(t.at, image.Pt(x, y))
		}
	}
	b := hl.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			p, got := image.Pt(x, y), hl.RGBAAt(x, y)
			was, bare := pre.RGBAAt(x, y), paused.RGBAAt(x, y)
			switch {
			case p.In(capsule):
				if got != bare {
					add(&hud, x, y)
				}
			case p.In(excl):
				if got != was && got != bare {
					add(&gap, x, y)
				}
			case p.In(hole):
				if got != was {
					add(&cut, x, y)
				}
			case p.In(ink):
			case got == was && !uitest.Near(was, plate, 1):
				add(&dim, x, y)
			}
		}
	}
	var bad []string
	for _, c := range []struct {
		what string
		t    tally
	}{
		{"HUD capsule changed", hud},
		{"dimmed inside the HUD margin", gap},
		{"hole changed", cut},
		{"desktop left undimmed", dim},
	} {
		if c.t.n > 0 {
			bad = append(bad, fmt.Sprintf("%s: %d px, first %v", c.what, c.t.n, c.t.at))
		}
	}
	return bad
}

// niriRequireOverlayLayers asks the private niri which layer surfaces exist: the HUD and the
// focus output's canvas must both be mapped on the overlay layer.
func niriRequireOverlayLayers(ctx context.Context, t *testing.T, output string) {
	t.Helper()
	out, err := exec.CommandContext(ctx, "niri", "msg", "--json", "layers").Output()
	if err != nil {
		t.Fatalf("niri msg layers: %v", err)
	}
	var layers []struct {
		Namespace string `json:"namespace"`
		Output    string `json:"output"`
		Layer     string `json:"layer"`
	}
	if err := json.Unmarshal(out, &layers); err != nil {
		t.Fatalf("niri msg layers: %v in %s", err, out)
	}
	seen := map[string]int{}
	for _, l := range layers {
		if l.Namespace != "fazai-hud" && l.Namespace != "fazai-canvas" {
			continue
		}
		if l.Layer != "Overlay" || l.Output != output {
			t.Errorf("%s is on layer %s of %s, want Overlay on %s (all: %s)", l.Namespace, l.Layer, l.Output, output, out)
		}
		seen[l.Namespace]++
	}
	if seen["fazai-hud"] != 1 || seen["fazai-canvas"] != 1 {
		t.Errorf("layer surfaces %v, want one fazai-hud and one fazai-canvas (all: %s)", seen, out)
	}
}
