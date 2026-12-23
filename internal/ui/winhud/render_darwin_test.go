//go:build cgo

package winhud

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// These tests draw with the real system fonts into memory only: no window, no input, no screen
// capture and nothing on disk. FAZAI_HUD_REVIEW=1 prints the synthetic frames to stdout.

// macScales are the backing scales macOS gives a display.
var macScales = []int{baseDPI, 2 * baseDPI}

func newTestMacText(t testing.TB, dpi int) *macText {
	t.Helper()
	tx, err := newMacText(mustScale(t, dpi))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tx.close)
	return tx
}

func newMacPainter(t testing.TB, tx *macText) *painter {
	t.Helper()
	p, err := newPainter(tx)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Advance is monotone, the same at every scale and handles every script the scene can hand it.
func TestMacAdvance(t *testing.T) {
	samples := []string{
		"abre o navegador e procura passagens para Florianópolis",
		"Rechnungsprüfungsausschussvorsitzende",
		"日本語のテキストと한국어",
		"emoji 👩‍💻 and ✓",
		"AVAVA To Ta fi ffl",
		"\ufffd replaced",
	}
	one, two := newTestMacText(t, macScales[0]), newTestMacText(t, macScales[1])
	for f := range Font(fontCount) {
		for _, s := range samples {
			rs := []rune(s)
			last := 0
			for k := 1; k <= len(rs); k++ {
				if !clusterCut(rs, k) {
					continue // lines are only ever cut between clusters
				}
				w := one.Advance(string(rs[:k]), f)
				if w < last {
					t.Errorf("font %d: %q measures %d, shorter than its prefix (%d)", f, string(rs[:k]), w, last)
				}
				last = w
			}
			if last <= 0 {
				t.Errorf("font %d: %q measures %d", f, s, last)
			}
			if w := two.Advance(s, f); w != last {
				t.Errorf("font %d: %q is %d logical pixels at 2x, %d at 1x", f, s, w, last)
			}
		}
	}
	if err := one.takeErr(); err != nil {
		t.Error(err)
	}
	if one.Advance("", FontBody) != 0 {
		t.Error("an empty string has width")
	}
	if one.Advance("a  ", FontBody) <= one.Advance("a", FontBody) {
		t.Error("trailing spaces have no width")
	}
}

func TestMacFontRolesDiffer(t *testing.T) {
	tx := newTestMacText(t, baseDPI)
	if a, b := tx.Advance("iiii", FontMono), tx.Advance("WWWW", FontMono); a != b {
		t.Errorf("the fixed-pitch role measures i as %d and W as %d", a, b)
	}
	for _, f := range []Font{FontLabel, FontMeta} {
		if a, b := tx.Advance("1111", f), tx.Advance("0000", f); a != b {
			t.Errorf("font %d: 1111 is %d wide and 0000 is %d: counts would shift", f, a, b)
		}
	}
	draw := func(f Font) string {
		m := mask{cov: make([]byte, 60*20), w: 60, h: 20}
		if err := tx.draw(m, "status", f); err != nil {
			t.Fatal(err)
		}
		return string(m.cov)
	}
	if draw(FontLabel) == draw(FontTentative) {
		t.Error("unsettled words look like settled ones")
	}
}

func TestMacTextAfterClose(t *testing.T) {
	tx := newTestMacText(t, baseDPI)
	tx.close()
	tx.close()
	if w := tx.Advance("text", FontLabel); w != 0 {
		t.Errorf("closed Advance = %d", w)
	}
	if tx.takeErr() == nil {
		t.Error("closed Advance recorded no error")
	}
	if tx.takeErr() != nil {
		t.Error("takeErr did not forget the error")
	}
	if err := tx.draw(mask{cov: make([]byte, 100), w: 10, h: 10}, "text", FontLabel); err == nil {
		t.Error("closed draw succeeded")
	}
}

func TestMacDrawStaysInTheMask(t *testing.T) {
	tx := newTestMacText(t, 2*baseDPI)
	// A guard band after the mask's bytes catches any write past it.
	buf := make([]byte, 30*12+64)
	m := mask{cov: buf[:30*12], w: 30, h: 12}
	if err := tx.draw(m, strings.Repeat("W", 40), FontBody); err != nil {
		t.Fatal(err)
	}
	ink := 0
	for _, c := range m.cov {
		if c > 0 {
			ink++
		}
	}
	if ink == 0 {
		t.Error("nothing drawn")
	}
	for i, c := range buf[30*12:] {
		if c != 0 {
			t.Fatalf("draw wrote past the mask at %d", i)
		}
	}
	if err := tx.draw(mask{cov: make([]byte, 4), w: 10, h: 10}, "x", FontBody); err == nil {
		t.Error("a mask shorter than w*h accepted")
	}
}

// The visual gate: every state and fixture painted with real fonts at 1x and 2x, with every named
// element's contrast measured on the rendered pixels.
func TestMacRenderStates(t *testing.T) {
	seen := map[string]bool{}
	for _, dpi := range macScales {
		tx := newTestMacText(t, dpi)
		for wname, work := range testWorkAreas {
			for name, v := range testViews() {
				p := newMacPainter(t, tx)
				prepareOK(t, p, v, p.sc.boundsIn(work))
				f := p.current()
				if f.Empty() {
					t.Fatalf("%s: visible view composed no capsule", name)
				}
				id := fmt.Sprintf("%s@%s dpi %d", name, wname, dpi)
				paint := paintFor(t, p)
				rest := paint(Target{})
				checkPainted(t, id, f, p.sc, rest)
				if v.Yolo && !hasText(*f, yoloLabel) {
					t.Errorf("%s: Yolo marker missing", id)
				}
				checkContrast(t, id, f, measureFrame(f, p.sc, paint), seen)
				emitReview(t, name+"-"+wname, dpi, rest)
			}
		}
	}
}

// Long decisions page through with real fonts: every page is drawn whole and Allow comes only at
// the end.
func TestMacLongDecisionPages(t *testing.T) {
	seen := map[string]bool{}
	for _, dpi := range macScales {
		tx := newTestMacText(t, dpi)
		for name, v := range longDecisionViews() {
			p := newMacPainter(t, tx)
			id := fmt.Sprintf("%s dpi %d", name, dpi)
			checkPages(t, id, p, v, p.sc.boundsIn(testWorkAreas["1080p"]), seen, func(page string, c *canvas) {
				emitReview(t, name+"-"+page, dpi, c)
			})
		}
	}
}

// The capsule survives the trip into the image a panel shows: same pixels, same order, corners
// still transparent.
func TestMacCapsuleImage(t *testing.T) {
	p := newMacPainter(t, newTestMacText(t, 2*baseDPI))
	prepareOK(t, p, localizedViews()["pt-BR-approval"], Bounds{W: 1440, H: 800})
	c := paintFor(t, p)(Target{})
	img, err := cocoa.NewImage(c.pix, c.w, c.h)
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	got, err := img.Pixels()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(c.pix) {
		t.Fatal("the image changed the capsule's pixels")
	}
	if got[3] != 0 {
		t.Error("the capsule's corner is not transparent")
	}
}

// Annotations on a 2x display: laid out in points, drawn at the display's density with real fonts.
func TestMacMarksRender(t *testing.T) {
	m := scene.New()
	m.SetOutputs([]desktop.Output{{Name: "a", Logical: desktop.Rect{W: 480, H: 300}, Scale: 2}})
	for i, a := range []core.Annotation{
		{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 40, Y: 40, W: 180, H: 90}},
		{Kind: core.AnnCircle, Rect: desktop.Rect{X: 60, Y: 60, W: 100, H: 50}, Color: "warn"},
		{Kind: core.AnnArrow, From: desktop.Point{X: 400, Y: 60}, To: desktop.Point{X: 240, Y: 90}},
		{Kind: core.AnnLabel, From: desktop.Point{X: 260, Y: 180}, Text: "Clique aqui para enviar a declaração 👍"},
	} {
		if !m.Add(fmt.Sprint(i), a, time.Now()) {
			t.Fatalf("annotation %d refused", i)
		}
	}
	d := display{Per: 2, Sc: mustScale(t, 2*baseDPI)}
	list := d.inPixels(m.List("a"))
	box, labels, err := layoutMarks(list, 960, 600, d.Sc, newTestMacText(t, 2*baseDPI))
	if err != nil {
		t.Fatal(err)
	}
	if box != (pxRect{0, 0, 960, 600}) {
		t.Fatalf("a highlight dims %v of the display", box)
	}
	var c canvas
	if err := c.resize(box.w(), box.h()); err != nil {
		t.Fatal(err)
	}
	clear(c.pix)
	paintMarks(&c, 0, 0, list, labels, d.Sc)
	if p := pixelAt(&c, 300, 100); p[3] != 0 {
		t.Errorf("the highlighted area is dimmed: %v", p)
	}
	if p := pixelAt(&c, 900, 550); p[3] == 0 {
		t.Error("the rest is not dimmed")
	}
	emitReview(t, "marks", 2*baseDPI, &c)
}
