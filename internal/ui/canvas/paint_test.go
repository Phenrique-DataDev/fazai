//go:build !windows

package canvas

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image/color"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// frame is a painted test target. Its user space is the output's logical space, as GTK's
// draw callback gives it.
type frame struct {
	surf  *cairo.Surface
	scale float64
}

func newPainter(t *testing.T) *Painter {
	t.Helper()
	p := NewPainter()
	t.Cleanup(p.Close)
	return p
}

func update(t *testing.T, p *Painter, list *scene.DrawList, w, h, scale float64) {
	t.Helper()
	if err := p.Update(list, w, h, scale); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

// paintOn paints p onto a fresh w × h output at scale, over an opaque backdrop when one is given.
func paintOn(t *testing.T, p *Painter, w, h, scale float64, rings []scene.Ring, backdrop *rgb) frame {
	t.Helper()
	surf := cairo.CreateImageSurface(cairo.FormatARGB32, int(math.Ceil(w*scale)), int(math.Ceil(h*scale)))
	t.Cleanup(surf.Close)
	cr := cairo.Create(surf)
	defer cr.Close()
	cr.Scale(scale, scale)
	if backdrop != nil {
		cr.SetSourceRGB(backdrop.r, backdrop.g, backdrop.b)
		cr.Paint()
	}
	p.Paint(cr, rings)
	if err := cr.Status().ToError(); err != nil {
		t.Fatalf("paint: %v", err)
	}
	surf.Flush()
	return frame{surf: surf, scale: scale}
}

func paint(t *testing.T, p *Painter, w, h, scale float64, rings []scene.Ring) frame {
	t.Helper()
	return paintOn(t, p, w, h, scale, rings, nil)
}

// at samples the device pixel holding logical point (x, y), unpremultiplied. A point outside the
// frame fails the test: it must never pass for a transparent sample.
func (f frame) at(t *testing.T, x, y float64) color.NRGBA {
	t.Helper()
	fx, fy := math.Floor(x*f.scale), math.Floor(y*f.scale)
	if !(fx >= 0 && fy >= 0 && fx < float64(f.surf.Width()) && fy < float64(f.surf.Height())) {
		t.Fatalf("sample (%v, %v) at scale %v is outside the %d×%d frame", x, y, f.scale, f.surf.Width(), f.surf.Height())
	}
	dx, dy := int(fx), int(fy)
	v := binary.NativeEndian.Uint32(f.surf.Data()[dy*f.surf.Stride()+dx*4:])
	a := v >> 24
	if a == 0 {
		return color.NRGBA{}
	}
	// Premultiplied channels never exceed alpha, so each result fits a byte.
	un := func(c uint32) uint8 { return uint8(((c&0xff)*255 + a/2) / a) }
	return color.NRGBA{R: un(v >> 16), G: un(v >> 8), B: un(v), A: uint8(a)}
}

func (f frame) transparent() bool {
	for _, b := range f.surf.Data() {
		if b != 0 {
			return false
		}
	}
	return true
}

func nearChannel(a, b, tol int) bool { return a-b <= tol && b-a <= tol }

func channel(v float64) int { return int(math.Round(v * 255)) }

// want checks that the pixel at (x, y) is colour c at alpha (0..1), within a small tolerance.
func (f frame) want(t *testing.T, what string, x, y float64, c rgb, alpha float64) {
	t.Helper()
	got := f.at(t, x, y)
	const tol = 3
	if !nearChannel(int(got.A), channel(alpha), tol) || !nearChannel(int(got.R), channel(c.r), tol) ||
		!nearChannel(int(got.G), channel(c.g), tol) || !nearChannel(int(got.B), channel(c.b), tol) {
		t.Errorf("%s at (%v, %v) scale %v: got %+v, want rgb(%d,%d,%d) alpha %d", what, x, y, f.scale,
			got, channel(c.r), channel(c.g), channel(c.b), channel(alpha))
	}
}

func (f frame) wantClear(t *testing.T, what string, x, y float64) {
	t.Helper()
	if got := f.at(t, x, y); got.A != 0 {
		t.Errorf("%s at (%v, %v) scale %v: got %+v, want transparent", what, x, y, f.scale, got)
	}
}

var t0 = time.Unix(1_700_000_000, 0)

// sceneList builds outputs and annotations through the real scene and returns its lists.
func sceneList(t *testing.T, outs []desktop.Output, anns ...core.Annotation) *scene.Model {
	t.Helper()
	m := scene.New()
	m.SetOutputs(outs)
	for i, a := range anns {
		if !m.Add(string(rune('a'+i)), a, t0) {
			t.Fatalf("scene rejected annotation %d: %+v", i, a)
		}
	}
	return m
}

var oneOutput = []desktop.Output{{Name: "A", Logical: desktop.Rect{W: 400, H: 300}, Scale: 1}}

func TestPaintPaletteRoles(t *testing.T) {
	for _, s := range []core.State{core.StateThinking, core.StateWaiting, core.StateDone} {
		if _, ok := style.Accent(s); !ok {
			t.Fatalf("style has no accent for %s", s)
		}
	}
	want := map[scene.Color]style.RGB{
		scene.ColorAccent: {R: 0x3b, G: 0x6c, B: 0xff},
		scene.ColorWarn:   {R: 0xf5, G: 0xa5, B: 0x24},
		scene.ColorOk:     {R: 0x30, G: 0xd1, B: 0x58},
	}
	for c, w := range want {
		if roleColor(c) != unitRGB(w) {
			t.Errorf("role %d: got %+v, want %s", c, roleColor(c), w.Hex())
		}
	}
	if roleColor(scene.Color(99)) != roleColor(scene.ColorAccent) {
		t.Error("an unknown role must paint as the accent, as the scene maps it")
	}
	if ringColor != roleColor(scene.ColorAccent) {
		t.Error("pulse rings use the accent")
	}
	if haloWidth/2 > scene.StrokePad || dotRadius+dotHalo > scene.StrokePad {
		t.Errorf("halo bleeds past scene.StrokePad: halo %v, dot %v", haloWidth/2, dotRadius+dotHalo)
	}
}

func TestPaintKindsAndRoles(t *testing.T) {
	roles := []struct {
		name string
		c    scene.Color
	}{{"accent", scene.ColorAccent}, {"warn", scene.ColorWarn}, {"ok", scene.ColorOk}}
	halo := plateColor
	for _, role := range roles {
		for _, scale := range []float64{1, 2, 1.5} {
			t.Run(fmt.Sprintf("%s/scale%v", role.name, scale), func(t *testing.T) {
				col := roleColor(role.c)
				m := sceneList(t, oneOutput,
					core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 20, W: 200, H: 60}, Color: role.name},
					core.Annotation{Kind: core.AnnCircle, Rect: desktop.Rect{X: 100, Y: 100, W: 200, H: 100}, Color: role.name},
					core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 50, Y: 250}, To: desktop.Point{X: 350, Y: 250}, Color: role.name},
					core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 20, Y: 120}, Text: "Save", Color: role.name},
				)
				p := newPainter(t)
				update(t, p, m.List("A"), 400, 300, scale)
				f := paint(t, p, 400, 300, scale, nil)

				f.want(t, "rect left edge core", 100, 50, col, 1)
				f.want(t, "rect left edge halo", 102.2, 50, halo, haloAlpha)
				f.wantClear(t, "rect inside", 200, 50)
				f.wantClear(t, "rect outside", 90, 50)

				f.want(t, "circle top", 200, 100, col, 1)
				f.want(t, "circle left", 100, 150, col, 1)
				f.wantClear(t, "circle centre", 200, 150)
				f.wantClear(t, "circle bounding-box corner", 103, 103)

				f.want(t, "arrow shaft", 200, 250, col, 1)
				f.want(t, "arrow shaft halo", 200, 247.2, halo, haloAlpha)
				f.wantClear(t, "beside the arrow shaft", 200, 245)
				f.wantClear(t, "past the arrow tip", 360, 250)

				f.want(t, "label anchor dot", 20, 120, col, 1)
				f.want(t, "label plate", 20+labelGap+labelRadius, 120+labelGap+1, plateColor, plateAlpha)
			})
		}
	}
}

func TestPaintLabelText(t *testing.T) {
	m := sceneList(t, oneOutput, core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 20, Y: 20}, Text: "Open settings"})
	p := newPainter(t)
	update(t, p, m.List("A"), 400, 300, 1)
	f := paint(t, p, 400, 300, 1, nil)
	l := p.layoutLabel(m.List("A").Items[0], 400, 300)
	// Some pixel inside the text box is the light label colour over the dark plate.
	lit := false
	for y := l.plate.y + labelPadY; y < l.plate.y+l.plate.h-labelPadY && !lit; y++ {
		for x := l.plate.x + labelPadX; x < l.plate.x+l.plate.w-labelPadX; x++ {
			if c := f.at(t, x, y); c.A >= 250 && c.R > 120 && c.G > 120 && c.B > 120 {
				lit = true
				break
			}
		}
	}
	if !lit {
		t.Errorf("no label-coloured text pixel inside plate %+v", l.plate)
	}
}

func TestLabelKeepsFullTextWhereItFits(t *testing.T) {
	text := strings.Repeat("Click the blue Save button in the lower right corner. ", 4)
	p := newPainter(t)
	it := scene.Item{Kind: core.AnnLabel, From: desktop.Point{X: 100, Y: 100}, Text: text}
	l := p.layoutLabel(it, 1920, 1080)
	if l.layout.Text() != text {
		t.Errorf("layout text changed: %q", l.layout.Text())
	}
	if l.layout.IsEllipsized() {
		t.Error("label ellipsized although the output has room for all of it")
	}
	if l.layout.LineCount() < 2 {
		t.Errorf("long label did not wrap: %d line(s)", l.layout.LineCount())
	}
	if l.plate.w > labelWrapW+2*labelPadX+1 {
		t.Errorf("plate %v wider than the wrap measure", l.plate.w)
	}

	// On a tiny output the same text is cut at the output's bounds and the plate stays inside.
	l = p.layoutLabel(it, 120, 60)
	if !l.layout.IsEllipsized() {
		t.Error("a label taller than its output must be cut at the output bounds")
	}
	inside(t, "tiny output", l.plate, 120, 60)
}

func inside(t *testing.T, what string, r rect, w, h float64) {
	t.Helper()
	if r.x < 0 || r.y < 0 || r.x+r.w > w || r.y+r.h > h {
		t.Errorf("%s: plate %+v leaves the %v×%v output", what, r, w, h)
	}
}

func TestPlacePlateStaysInsideOutput(t *testing.T) {
	sizes := []struct{ w, h, pw, ph float64 }{
		{1920, 1080, 200, 28},
		{400, 300, 120, 44},
		{120, 60, 80, 28},
		{40, 30, 20, 16},
	}
	for _, s := range sizes {
		for ax := 0.0; ax <= s.w; ax += s.w / 8 {
			for ay := 0.0; ay <= s.h; ay += s.h / 8 {
				r := placePlate(desktop.Point{X: ax, Y: ay}, s.pw, s.ph, s.w, s.h)
				inside(t, "placed plate", r, s.w, s.h)
			}
		}
	}
	// Default below-right, flipped at the edges.
	if r := placePlate(desktop.Point{X: 100, Y: 100}, 80, 28, 400, 300); r.x != 100+labelGap || r.y != 100+labelGap {
		t.Errorf("default placement %+v, want below-right of the anchor", r)
	}
	if r := placePlate(desktop.Point{X: 390, Y: 290}, 80, 28, 400, 300); r.x != 390-labelGap-80 || r.y != 290-labelGap-28 {
		t.Errorf("corner placement %+v, want flipped above-left of the anchor", r)
	}
	// A plate wider than the output is pinned to the inset rather than pushed off the left.
	if r := placePlate(desktop.Point{X: 10, Y: 10}, 500, 28, 400, 300); r.x != labelInset(400, 300) {
		t.Errorf("oversized plate at x %v, want the inset", r.x)
	}
}

func TestPaintLabelNegativeOriginOutput(t *testing.T) {
	outs := []desktop.Output{
		{Name: "L", Logical: desktop.Rect{X: -400, Y: 0, W: 400, H: 300}, Scale: 1},
		{Name: "R", Logical: desktop.Rect{X: 0, Y: 0, W: 400, H: 300}, Scale: 1},
	}
	m := sceneList(t, outs, core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: -10, Y: 290}, Text: "Here", Color: "ok"})
	if len(m.List("R").Items) != 0 {
		t.Fatal("label anchored on L must not be drawn on R")
	}
	p := newPainter(t)
	list := m.List("L")
	update(t, p, list, 400, 300, 1)
	l := p.layoutLabel(list.Items[0], 400, 300)
	inside(t, "negative-origin output", l.plate, 400, 300)
	if l.plate.x+l.plate.w > 390 || l.plate.y+l.plate.h > 290 {
		t.Errorf("plate %+v not flipped above-left of a bottom-right anchor", l.plate)
	}
	f := paint(t, p, 400, 300, 1, nil)
	f.want(t, "anchor dot", 390, 290, roleColor(scene.ColorOk), 1)
	f.want(t, "plate bottom padding", l.plate.x+l.plate.w/2, l.plate.y+l.plate.h-2, plateColor, plateAlpha)
}

func TestPaintDimUnionsOverlappingHoles(t *testing.T) {
	list := &scene.DrawList{Output: "A", Scale: 1, Dim: true, Holes: []desktop.Rect{
		{X: 100, Y: 100, W: 100, H: 100},
		{X: 150, Y: 150, W: 100, H: 100},
	}}
	for _, scale := range []float64{1, 2} {
		p := newPainter(t)
		update(t, p, list, 400, 300, scale)
		f := paint(t, p, 400, 300, scale, nil)
		f.wantClear(t, "overlap of both holes", 175, 175)
		f.wantClear(t, "first hole only", 120, 120)
		f.wantClear(t, "second hole only", 230, 230)
		f.want(t, "outside every hole", 20, 20, plateColor, dimAlpha)
		f.want(t, "in neither hole between them", 240, 110, plateColor, dimAlpha)
		f.want(t, "far corner", 399, 299, plateColor, dimAlpha)
	}
}

func TestPaintDimLeavesCallerBackdrop(t *testing.T) {
	list := &scene.DrawList{Dim: true, Holes: []desktop.Rect{{X: 100, Y: 100, W: 50, H: 50}}}
	p := newPainter(t)
	update(t, p, list, 400, 300, 1)
	white := rgb{1, 1, 1}
	f := paintOn(t, p, 400, 300, 1, nil, &white)
	// The cut-out is cleared in the cached layer only: the caller's content shows through.
	f.want(t, "hole over backdrop", 120, 120, white, 1)
	d := 1 - dimAlpha
	f.want(t, "dim over backdrop", 20, 20, rgb{d + dimAlpha*plateColor.r, d + dimAlpha*plateColor.g, d + dimAlpha*plateColor.b}, 1)
}

func TestPaintHighlightElsewhereDimsWholeOutput(t *testing.T) {
	outs := []desktop.Output{
		{Name: "L", Logical: desktop.Rect{X: -400, Y: 0, W: 400, H: 300}, Scale: 1},
		{Name: "R", Logical: desktop.Rect{X: 0, Y: 0, W: 400, H: 300}, Scale: 1},
	}
	m := sceneList(t, outs, core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: -300, Y: 100, W: 100, H: 50}})
	p := newPainter(t)
	update(t, p, m.List("R"), 400, 300, 1)
	f := paint(t, p, 400, 300, 1, nil)
	f.want(t, "dimmed output without a hole", 200, 150, plateColor, dimAlpha)
}

func TestPaintOffscreenGeometryIsNotClamped(t *testing.T) {
	outs := []desktop.Output{
		{Name: "L", Logical: desktop.Rect{X: -400, Y: 0, W: 400, H: 300}, Scale: 1},
		{Name: "R", Logical: desktop.Rect{X: 0, Y: 0, W: 400, H: 300}, Scale: 1.5},
	}
	m := sceneList(t, outs, core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: -60, Y: 100, W: 120, H: 100}})
	col := roleColor(scene.ColorAccent)

	p := newPainter(t)
	update(t, p, m.List("R"), 400, 300, 1.5)
	f := paint(t, p, 400, 300, 1.5, nil)
	f.want(t, "right edge on R", 60, 150, col, 1)
	f.wantClear(t, "seam on R (no clamped edge)", 0, 150)
	f.want(t, "top edge reaches the seam on R", 0.5, 100, col, 1)

	q := newPainter(t)
	update(t, q, m.List("L"), 400, 300, 1)
	g := paint(t, q, 400, 300, 1, nil)
	g.want(t, "left edge on L", 340, 150, col, 1)
	g.wantClear(t, "seam on L (no clamped edge)", 399, 150)
}

func TestPaintScaleSnapsLayer(t *testing.T) {
	list := &scene.DrawList{Items: []scene.Item{{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 100, W: 200, H: 100}}}}
	for _, tc := range []struct {
		scale          float64
		lx, ly, pw, ph int
	}{
		{1, 92, 92, 216, 116},
		{2, 184, 184, 432, 232},
		{1.5, 138, 138, 324, 174},
	} {
		p := newPainter(t)
		update(t, p, list, 400, 300, tc.scale)
		if p.lx != float64(tc.lx) || p.ly != float64(tc.ly) || p.layer.Width() != tc.pw || p.layer.Height() != tc.ph {
			t.Errorf("scale %v: layer at (%v, %v) %d×%d, want (%d, %d) %d×%d", tc.scale,
				p.lx, p.ly, p.layer.Width(), p.layer.Height(), tc.lx, tc.ly, tc.pw, tc.ph)
		}
	}
	// Shapes past the output edge only grow the layer up to the output.
	edge := &scene.DrawList{Items: []scene.Item{{Kind: core.AnnRect, Rect: desktop.Rect{X: -50, Y: -50, W: 500, H: 400}}}}
	p := newPainter(t)
	update(t, p, edge, 400, 300, 2)
	if p.lx != 0 || p.ly != 0 || p.layer.Width() != 800 || p.layer.Height() != 600 {
		t.Errorf("edge layer at (%v, %v) %d×%d, want the whole 800×600 output", p.lx, p.ly, p.layer.Width(), p.layer.Height())
	}
}

func TestUpdateReusesLayerUntilInputsChange(t *testing.T) {
	m := sceneList(t, oneOutput, core.Annotation{Kind: core.AnnCircle, Rect: desktop.Rect{X: 10, Y: 10, W: 50, H: 50}})
	list := m.List("A")
	p := newPainter(t)
	update(t, p, list, 400, 300, 1)
	first := p.layer
	if first == nil || !p.Static() {
		t.Fatal("no layer for a circle")
	}
	update(t, p, list, 400, 300, 1)
	if p.layer != first {
		t.Error("an unchanged update rebuilt the layer")
	}
	paint(t, p, 400, 300, 1, nil)
	paint(t, p, 400, 300, 1, []scene.Ring{{X: 5, Y: 5, Radius: 3, Alpha: 1}})
	if p.layer != first {
		t.Error("painting replaced the layer")
	}

	steps := []struct {
		name        string
		list        *scene.DrawList
		w, h, scale float64
		wantStatic  bool
	}{
		{"same content, new list", &scene.DrawList{Output: "A", Scale: 1, Items: list.Items}, 400, 300, 1, true},
		{"scale", list, 400, 300, 2, true},
		{"size", list, 300, 300, 2, true},
		{"nil list", nil, 300, 300, 2, false},
		{"empty list", &scene.DrawList{}, 300, 300, 2, false},
		{"back", list, 400, 300, 1, true},
	}
	prev := p.layer
	for _, s := range steps {
		update(t, p, s.list, s.w, s.h, s.scale)
		if p.Static() != s.wantStatic {
			t.Errorf("%s: Static %v, want %v", s.name, p.Static(), s.wantStatic)
		}
		if s.wantStatic && p.layer == prev {
			t.Errorf("%s: layer not rebuilt", s.name)
		}
		prev = p.layer
	}
}

func TestUpdateRejectsBadGeometry(t *testing.T) {
	list := &scene.DrawList{Dim: true}
	nan, inf := math.NaN(), math.Inf(1)
	for _, tc := range []struct {
		w, h, scale float64
		want        error
	}{
		{0, 300, 1, ErrGeometry},
		{-1, 300, 1, ErrGeometry},
		{nan, 300, 1, ErrGeometry},
		{inf, 300, 1, ErrGeometry},
		{400, 0, 1, ErrGeometry},
		{400, nan, 1, ErrGeometry},
		{400, 300, 0, ErrGeometry},
		{400, 300, -2, ErrGeometry},
		{400, 300, nan, ErrGeometry},
		{400, 300, inf, ErrGeometry},
		{40000, 300, 1, ErrLayerSize},
		{20000, 300, 2, ErrLayerSize},
		{20000, 20000, 1, ErrLayerSize}, // within Cairo's side limit, over the pixel cap
	} {
		p := newPainter(t)
		update(t, p, list, 400, 300, 1)
		err := p.Update(list, tc.w, tc.h, tc.scale)
		if !errors.Is(err, tc.want) {
			t.Errorf("Update(%v, %v, %v) = %v, want %v", tc.w, tc.h, tc.scale, err, tc.want)
		}
		if p.Static() || p.layer != nil {
			t.Errorf("Update(%v, %v, %v) failed but kept a static layer", tc.w, tc.h, tc.scale)
		}
		if !paint(t, p, 40, 30, 1, nil).transparent() {
			t.Errorf("Update(%v, %v, %v) failed but Paint still draws", tc.w, tc.h, tc.scale)
		}
		// The same good inputs as before the failure rebuild rather than being skipped.
		update(t, p, list, 400, 300, 1)
		if !p.Static() {
			t.Errorf("Update after a failure did not rebuild")
		}
	}
}

func TestUpdateBoundsLogicalSizeAndInverse(t *testing.T) {
	m := sceneList(t, oneOutput, core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 20, Y: 20}, Text: "Save"})
	list := m.List("A")
	for _, tc := range []struct {
		w, h, scale float64
		want        error
	}{
		// Small scaled sizes whose logical size would overflow Pango units.
		{40000, 300, 0.5, ErrLayerSize},
		{300, 1e9, 1e-6, ErrLayerSize},
		// Positive scales with no finite inverse.
		{400, 300, 1e-320, ErrGeometry},
		{400, 300, math.SmallestNonzeroFloat64, ErrGeometry},
	} {
		p := newPainter(t)
		if err := p.Update(list, tc.w, tc.h, tc.scale); !errors.Is(err, tc.want) {
			t.Errorf("Update(%v, %v, %v) = %v, want %v", tc.w, tc.h, tc.scale, err, tc.want)
		}
		if p.Static() {
			t.Errorf("Update(%v, %v, %v) kept a static layer", tc.w, tc.h, tc.scale)
		}
	}
	// A subnormal scale with a finite reciprocal gets past the checks; Cairo then refuses its
	// underflowing matrix, and that is reported rather than leaving a broken layer.
	p := newPainter(t)
	if err := p.Update(list, 400, 300, 1e-308); err == nil || p.Static() {
		t.Errorf("Update at scale 1e-308 = %v, static %v; want a Cairo error and no layer", err, p.Static())
	}
	if u := pangoUnits(maxLayerSide); u > math.MaxInt32 {
		t.Errorf("the widest accepted label is %d Pango units, past a C int", u)
	}
}

// Every coloured core is a component against the halo it touches: 3:1 over any desktop.
func TestStrokeCoreContrastsWithItsHalo(t *testing.T) {
	backdrops := []struct {
		name string
		c    rgb
	}{{"white", rgb{1, 1, 1}}, {"dark panel", unitRGB(style.Dark.Panel)}, {"black", rgb{}}}
	for _, role := range []string{"accent", "warn", "ok"} {
		m := sceneList(t, oneOutput,
			core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 100, W: 200, H: 100}, Color: role},
			core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 40, Y: 40}, Text: "x", Color: role},
		)
		p := newPainter(t)
		update(t, p, m.List("A"), 400, 300, 1)
		rings := []scene.Ring{{X: 300, Y: 250, Radius: 20, Alpha: 1}}
		for _, bd := range backdrops {
			f := paintOn(t, p, 400, 300, 1, rings, &bd.c)
			for _, s := range []struct {
				what           string
				cx, cy, hx, hy float64
			}{
				{"rect edge", 100, 150, 102.2, 150},
				{"label anchor dot", 40, 40, 44, 40},
				{"pulse ring", 320, 250, 322.2, 250},
			} {
				cs, hs := f.at(t, s.cx, s.cy), f.at(t, s.hx, s.hy)
				if cs.A != 255 || hs.A != 255 {
					t.Fatalf("%s %s over %s: samples not opaque: core %+v halo %+v", role, s.what, bd.name, cs, hs)
				}
				if r := uitest.ContrastRatio(cs, hs); r < uitest.MinComponentContrast {
					t.Errorf("%s %s over %s: core %+v vs halo %+v is %.2f:1, want ≥ %.0f:1",
						role, s.what, bd.name, cs, hs, r, uitest.MinComponentContrast)
				}
			}
		}
	}
}

func TestPaintRings(t *testing.T) {
	p := newPainter(t)
	update(t, p, nil, 400, 300, 1)
	if f := paint(t, p, 400, 300, 1, nil); !f.transparent() {
		t.Fatal("an empty painter drew something")
	}

	var frames [][]byte
	for _, k := range []core.PulseKind{core.PulseClick, core.PulseDouble, core.PulseRight, core.PulseDrag, core.PulseScroll, core.PulseType} {
		f := paint(t, p, 400, 300, 1, []scene.Ring{{Kind: k, X: 100, Y: 100, Radius: 20, Alpha: 1}})
		f.want(t, "ring core", 120, 100, ringColor, 1)
		f.want(t, "ring halo", 122.2, 100, plateColor, haloAlpha)
		f.wantClear(t, "ring centre", 100, 100)
		frames = append(frames, append([]byte(nil), f.surf.Data()...))
	}
	for i := 1; i < len(frames); i++ {
		if string(frames[i]) != string(frames[0]) {
			t.Errorf("pulse kind %d draws differently from click; every kind is one ring", i)
		}
	}

	c, a := over(ringColor, 0.5, plateColor, haloAlpha*0.5)
	paint(t, p, 400, 300, 1, []scene.Ring{{X: 100, Y: 100, Radius: 20, Alpha: 0.5}}).want(t, "half-faded ring", 120, 100, c, a)
	for _, r := range []scene.Ring{{X: 100, Y: 100, Radius: 0, Alpha: 1}, {X: 100, Y: 100, Radius: 20, Alpha: 0}} {
		if f := paint(t, p, 400, 300, 1, []scene.Ring{r}); !f.transparent() {
			t.Errorf("ring %+v drew something", r)
		}
	}
	// A ring centred off the output is drawn where it is: its arc reaches in.
	f := paint(t, p, 400, 300, 2, []scene.Ring{{X: -10, Y: 100, Radius: 20, Alpha: 1}})
	f.want(t, "arc of an offscreen ring", 10, 100, ringColor, 1)
}

func TestPaintRingsFromScene(t *testing.T) {
	m := sceneList(t, oneOutput)
	if !m.Pulse(desktop.Point{X: 200, Y: 150}, core.PulseClick, t0) {
		t.Fatal("pulse rejected")
	}
	rings := m.Rings("A", t0.Add(scene.PulseDuration/2), make([]scene.Ring, 0, m.RingCap()))
	if len(rings) != 1 {
		t.Fatalf("%d rings, want 1", len(rings))
	}
	p := newPainter(t)
	update(t, p, m.List("A"), 400, 300, 1)
	f := paint(t, p, 400, 300, 1, rings)
	r := rings[0]
	c, a := over(ringColor, r.Alpha, plateColor, haloAlpha*r.Alpha)
	f.want(t, "sampled ring core over its halo", r.X+r.Radius, r.Y, c, a)
}

// over composites colour s at alpha sa over d at alpha da and returns the unpremultiplied result.
func over(s rgb, sa float64, d rgb, da float64) (rgb, float64) {
	a := sa + da*(1-sa)
	mix := func(sc, dc float64) float64 { return (sc*sa + dc*da*(1-sa)) / a }
	return rgb{mix(s.r, d.r), mix(s.g, d.g), mix(s.b, d.b)}, a
}

func TestPaintDoesNotAllocate(t *testing.T) {
	m := sceneList(t, oneOutput,
		core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 10, Y: 10, W: 50, H: 50}},
		core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 50, Y: 250}, To: desktop.Point{X: 350, Y: 250}},
		core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 20, Y: 120}, Text: "Save"},
	)
	p := newPainter(t)
	update(t, p, m.List("A"), 400, 300, 2)
	surf := cairo.CreateImageSurface(cairo.FormatARGB32, 800, 600)
	defer surf.Close()
	cr := cairo.Create(surf)
	defer cr.Close()
	cr.Scale(2, 2)
	rings := []scene.Ring{{X: 10, Y: 10, Radius: 5, Alpha: 1}, {X: 300, Y: 200, Radius: 28, Alpha: 0.2}}
	if n := testing.AllocsPerRun(20, func() { p.Paint(cr, rings) }); n != 0 {
		t.Errorf("Paint allocates %v times a frame", n)
	}
}

func TestPainterClose(t *testing.T) {
	m := sceneList(t, oneOutput, core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 10, Y: 10, W: 50, H: 50}})
	p := NewPainter()
	update(t, p, m.List("A"), 400, 300, 1)
	p.Close()
	p.Close()
	if p.layer != nil || p.seed != nil || p.Static() {
		t.Error("Close kept surfaces")
	}
	if err := p.Update(m.List("A"), 400, 300, 1); !errors.Is(err, ErrClosed) {
		t.Errorf("Update after Close = %v, want ErrClosed", err)
	}
	f := paint(t, p, 400, 300, 1, []scene.Ring{{X: 100, Y: 100, Radius: 20, Alpha: 1}})
	f.want(t, "ring after Close", 120, 100, ringColor, 1)
	f.wantClear(t, "static content after Close", 10, 30)
}

// The excluded area is left untouched by the dim, by shapes and by rings, inside it only.
func TestPaintExcludeClearsDimShapesAndRings(t *testing.T) {
	m := sceneList(t, oneOutput,
		core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 300, Y: 200, W: 50, H: 50}},
		core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 20, W: 200, H: 60}},
	)
	col := roleColor(scene.ColorAccent)
	cut := desktop.Rect{X: 120, Y: 0, W: 160, H: 60}
	ring := []scene.Ring{{X: 200, Y: 40, Radius: 20, Alpha: 1}}
	for _, scale := range []float64{1, 1.5, 2} {
		p := newPainter(t)
		update(t, p, m.List("A"), 400, 300, scale)
		if !p.SetExclude(cut) {
			t.Fatal("a new exclusion reported no change")
		}
		f := paint(t, p, 400, 300, scale, ring)
		f.wantClear(t, "dim inside the cut", 200, 10)
		f.wantClear(t, "shape edge inside the cut", 200, 20)
		f.wantClear(t, "ring inside the cut", 220, 40)
		f.want(t, "dim just below the cut", 140, 61, plateColor, dimAlpha)
		f.want(t, "dim left of the cut", 110, 10, plateColor, dimAlpha)
		f.want(t, "shape edge outside the cut", 100, 70, col, 1)
		f.want(t, "dim far from the cut", 20, 290, plateColor, dimAlpha)
		f.wantClear(t, "highlight hole", 320, 220)
	}
}

// Outputs other than the HUD's keep their dim at the same local coordinates: the exclusion is
// per painter, and clearing it brings the dim back.
func TestPaintExcludeIsPerPainterAndClears(t *testing.T) {
	list := &scene.DrawList{Dim: true}
	hud, other := newPainter(t), newPainter(t)
	update(t, hud, list, 400, 300, 1)
	update(t, other, list, 400, 300, 1)
	cut := desktop.Rect{X: 100, Y: 0, W: 200, H: 60}
	hud.SetExclude(cut)
	paint(t, hud, 400, 300, 1, nil).wantClear(t, "HUD output", 200, 30)
	paint(t, other, 400, 300, 1, nil).want(t, "other output", 200, 30, plateColor, dimAlpha)

	if hud.SetExclude(cut) {
		t.Error("the same exclusion reported a change")
	}
	if !hud.SetExclude(desktop.Rect{}) {
		t.Error("clearing the exclusion reported no change")
	}
	paint(t, hud, 400, 300, 1, nil).want(t, "cleared exclusion", 200, 30, plateColor, dimAlpha)
	for _, empty := range []desktop.Rect{{X: 10, Y: 10}, {X: 10, Y: 10, W: -5, H: 20}, {W: math.NaN(), H: 10}} {
		if hud.SetExclude(empty) {
			t.Errorf("empty exclusion %+v reported a change", empty)
		}
	}
	paint(t, hud, 400, 300, 1, nil).want(t, "after empty exclusions", 200, 30, plateColor, dimAlpha)
}

// The even-odd clip is the output minus the cut, intersected first: a cut reaching past the
// output never paints outside it or flips the area beyond it to drawn, and a cut wholly off
// the output clips nothing.
func TestPaintExcludeIsIntersectedWithTheOutput(t *testing.T) {
	list := &scene.DrawList{Dim: true}
	p := newPainter(t)
	update(t, p, list, 400, 300, 1)

	p.SetExclude(desktop.Rect{X: -50, Y: 250, W: 200, H: 100}) // over the bottom-left corner
	f := paint(t, p, 400, 300, 1, nil)
	f.wantClear(t, "corner inside the cut", 0, 299)
	f.wantClear(t, "cut inside the output", 149, 251)
	f.want(t, "right of the cut", 151, 299, plateColor, dimAlpha)
	f.want(t, "above the cut", 0, 249, plateColor, dimAlpha)

	// Painted on a bigger target, nothing lands past the output: the canvas is the output.
	surf := cairo.CreateImageSurface(cairo.FormatARGB32, 500, 400)
	defer surf.Close()
	cr := cairo.Create(surf)
	p.Paint(cr, []scene.Ring{{X: 420, Y: 320, Radius: 20, Alpha: 1}})
	cr.Close()
	surf.Flush()
	big := frame{surf: surf, scale: 1}
	big.wantClear(t, "past the right edge, below the cut", 450, 50)
	big.wantClear(t, "past the bottom edge", 50, 350)
	big.wantClear(t, "ring past the corner", 420, 300)

	if !p.SetExclude(desktop.Rect{X: 500, Y: 0, W: 100, H: 100}) {
		t.Fatal("moving the cut off the output reported no change")
	}
	if p.clipping {
		t.Error("a cut wholly off the output still clips")
	}
	paint(t, p, 400, 300, 1, nil).want(t, "cut off the output", 399, 50, plateColor, dimAlpha)
}

// A resize re-intersects the cut with the new output without rebuilding anything at paint.
func TestPaintExcludeFollowsResize(t *testing.T) {
	list := &scene.DrawList{Dim: true}
	p := newPainter(t)
	update(t, p, list, 400, 300, 1)
	p.SetExclude(desktop.Rect{X: 350, Y: 0, W: 100, H: 50})
	if p.clip != (rect{x: 350, y: 0, w: 50, h: 50}) {
		t.Fatalf("clip = %+v", p.clip)
	}
	update(t, p, list, 800, 300, 1)
	if p.clip != (rect{x: 350, y: 0, w: 100, h: 50}) {
		t.Fatalf("clip after growing = %+v", p.clip)
	}
	f := paint(t, p, 800, 300, 1, nil)
	f.wantClear(t, "cut past the old edge", 420, 20)
	f.want(t, "dim right of the cut", 460, 20, plateColor, dimAlpha)
}

// Moving the cut, as a morphing HUD does every frame, never rebuilds the static layer, and
// overlapping highlight holes stay one union under it.
func TestPaintExcludeKeepsTheLayer(t *testing.T) {
	list := &scene.DrawList{Output: "A", Scale: 1, Dim: true, Holes: []desktop.Rect{
		{X: 100, Y: 100, W: 100, H: 100},
		{X: 150, Y: 150, W: 100, H: 100},
	}}
	p := newPainter(t)
	update(t, p, list, 400, 300, 1)
	layer := p.layer
	for i := range 20 {
		p.SetExclude(desktop.Rect{X: float64(160 + i), Y: 0, W: float64(80 + 2*i), H: float64(40 + i)})
		update(t, p, list, 400, 300, 1)
		paint(t, p, 400, 300, 1, nil)
	}
	if p.layer != layer {
		t.Fatal("moving the exclusion rebuilt the static layer")
	}
	p.SetExclude(desktop.Rect{X: 140, Y: 0, W: 40, H: 160})
	f := paint(t, p, 400, 300, 1, nil)
	f.wantClear(t, "overlap of both holes", 175, 175)
	f.wantClear(t, "overlap of the holes and the cut", 160, 140)
	f.wantClear(t, "cut alone", 160, 50)
	f.want(t, "in neither hole between them", 240, 110, plateColor, dimAlpha)
}

func TestPaintWithExcludeDoesNotAllocate(t *testing.T) {
	m := sceneList(t, oneOutput,
		core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 10, Y: 10, W: 50, H: 50}},
		core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 20, Y: 120}, Text: "Save"},
	)
	p := newPainter(t)
	update(t, p, m.List("A"), 400, 300, 2)
	p.SetExclude(desktop.Rect{X: 100, Y: 0, W: 200, H: 60})
	surf := cairo.CreateImageSurface(cairo.FormatARGB32, 800, 600)
	defer surf.Close()
	cr := cairo.Create(surf)
	defer cr.Close()
	cr.Scale(2, 2)
	rings := []scene.Ring{{X: 10, Y: 10, Radius: 5, Alpha: 1}, {X: 200, Y: 30, Radius: 28, Alpha: 0.2}}
	if n := testing.AllocsPerRun(20, func() { p.Paint(cr, rings) }); n != 0 {
		t.Errorf("Paint with an exclusion allocates %v times a frame", n)
	}
}
