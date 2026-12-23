//go:build linux

package hud

import (
	"fmt"
	"image"
	"image/color"
	"math"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// The review's pixel checks. Text is looked for where Pango says its glyphs are, in the
// colour GTK says it is drawn in: a pixel is ink when it lies on the line from the surface
// it sits on to that colour, at least half way along (more than half covered by a glyph)
// and within a quarter of the contrast off the line. Ink counts once it is at least one
// logical pixel thick both ways. The capsule's gradient, border and padding are neither on
// that line nor inside the glyph extents.

// toPixels maps a rectangle in capsule coordinates (logical px) into the capture, through
// the capsule's pixel origin, clipped to the capsule.
func (s reviewShot) toPixels(x, y, w, h float64) image.Rectangle {
	if s.drawn.Empty() || w <= 0 || h <= 0 {
		return image.Rectangle{}
	}
	sc := float64(s.scale)
	o := s.drawn.Min
	return image.Rect(o.X+int(math.Floor(x*sc)), o.Y+int(math.Floor(y*sc)),
		o.X+int(math.Ceil((x+w)*sc)), o.Y+int(math.Ceil((y+h)*sc))).Intersect(s.drawn)
}

// region is w's bounds in the capture.
func (s reviewShot) region(l *liveHUD, w gtk.Widgetter) image.Rectangle {
	b, ok := gtk.BaseWidget(w).ComputeBounds(l.h.w.capsule)
	if !ok {
		return image.Rectangle{}
	}
	return s.toPixels(float64(b.X()), float64(b.Y()), float64(b.Width()), float64(b.Height()))
}

// glyphs is the ink extent of w's laid-out text in the capture: empty for no text.
func (s reviewShot) glyphs(l *liveHUD, w *gtk.Label) image.Rectangle {
	b, ok := w.ComputeBounds(l.h.w.capsule)
	if !ok {
		return image.Rectangle{}
	}
	ink, _ := w.Layout().PixelExtents()
	if ink == nil {
		return image.Rectangle{}
	}
	ox, oy := w.LayoutOffsets()
	return s.toPixels(float64(b.X())+float64(ox+ink.X()), float64(b.Y())+float64(oy+ink.Y()),
		float64(ink.Width()), float64(ink.Height()))
}

// fill is r's most common pixel: the surface the content in r sits on.
func (s reviewShot) fill(r image.Rectangle) [3]uint8 {
	n := map[[3]uint8]int{}
	var best [3]uint8
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := s.at(x, y)
			if n[c]++; n[c] > n[best] {
				best = c
			}
		}
	}
	return best
}

// foreground is the colour GTK draws w's text in, over fill.
func foreground(w gtk.Widgetter, fill [3]uint8) [3]uint8 {
	c := gtk.BaseWidget(w).Color()
	rgb := [3]float32{c.Red(), c.Green(), c.Blue()}
	var fg [3]uint8
	for i := range fg {
		v := float64(fill[i]) + float64(c.Alpha())*(float64(rgb[i])*255-float64(fill[i]))
		fg[i] = uint8(math.Round(min(255, max(0, v))))
	}
	return fg
}

// inkStats describes the ink found in a region, for the check and for the report on a miss.
type inkStats struct {
	r          image.Rectangle
	fill, fg   [3]uint8
	count      int
	rows, cols int
	bottom     int // one past the lowest ink row; r.Min.Y without ink
	peak       int // strongest channel difference off the fill among ink pixels
}

func (k inkStats) String() string {
	return fmt.Sprintf("region %v fill %v fg %v: %d ink px over %d rows × %d columns, peak %d",
		k.r, k.fill, k.fg, k.count, k.rows, k.cols, k.peak)
}

// thick reports ink at least one logical pixel thick both ways.
func (k inkStats) thick(scale int) bool {
	return k.count >= scale*scale && k.rows >= scale && k.cols >= scale
}

// inkIn finds the pixels of r drawn in w's colour. The fill is sampled around r, grown by a
// logical pixel each way, where most pixels are the surface.
func (s reviewShot) inkIn(r image.Rectangle, w gtk.Widgetter) inkStats {
	k := inkStats{r: r, bottom: r.Min.Y}
	if r.Empty() {
		return k
	}
	k.fill = s.fill(r.Inset(-s.scale).Intersect(s.drawn))
	k.fg = foreground(w, k.fill)
	var v [3]float64
	n2 := 0.0
	for i := range v {
		v[i] = float64(k.fg[i]) - float64(k.fill[i])
		n2 += v[i] * v[i]
	}
	if n2 < 1 {
		return k
	}
	rows, cols := map[int]bool{}, map[int]bool{}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := s.at(x, y)
			var d [3]float64
			a := 0.0
			for i := range d {
				d[i] = float64(c[i]) - float64(k.fill[i])
				a += d[i] * v[i]
			}
			a /= n2
			res := 0.0
			for i := range d {
				e := d[i] - a*v[i]
				res += e * e
			}
			if a < 0.5 || a > 1.25 || res > n2/16 {
				continue
			}
			k.count++
			rows[y], cols[x] = true, true
			k.bottom = max(k.bottom, y+1)
			k.peak = max(k.peak, chroma(c, k.fill))
		}
	}
	k.rows, k.cols = len(rows), len(cols)
	return k
}

// brightRows counts the field's dot rows lit near full strength, sampling each dot's centre
// pixel: rows whose brightest centre is at least ¾ of the field's brightest, which must be
// lit (brighter than an unlit dot, the label colour at 7% in draw). A flat line, resting or
// working, lights one such row: its neighbours take at most about half its light
// (dots.light: 0.4·e^(-1/0.8) of the beam a pitch away). A braid following the voice lights
// its two traces apart.
func (s reviewShot) brightRows(l *liveHUD) int {
	b, ok := l.h.w.field.ComputeBounds(l.h.w.capsule)
	if !ok || s.drawn.Empty() {
		return 0
	}
	f := s.fill(s.region(l, l.h.w.field))
	var unlit [3]uint8
	label := [3]uint8{style.HUDLabel.R, style.HUDLabel.G, style.HUDLabel.B}
	for i := range f {
		unlit[i] = uint8(math.Round(float64(f[i]) + 0.07*(float64(label[i])-float64(f[i]))))
	}
	sc := float64(s.scale)
	ox := float64(b.X()) + (float64(b.Width())-dots.Width)/2
	oy := float64(b.Y()) + (float64(b.Height())-dots.Height)/2
	var peak [dots.Rows]int
	brightest := 0
	for row := range dots.Rows {
		for col := range dots.Columns {
			cx, cy := dots.Center(col, row)
			pt := image.Pt(s.drawn.Min.X+int((ox+cx)*sc), s.drawn.Min.Y+int((oy+cy)*sc))
			if !pt.In(s.drawn) {
				return 0 // the field is not inside the capsule's pixels
			}
			peak[row] = max(peak[row], chroma(s.at(pt.X, pt.Y), f))
		}
		brightest = max(brightest, peak[row])
	}
	if brightest <= chroma(unlit, f)+2 {
		return 0
	}
	rows := 0
	for _, p := range peak {
		if 4*p >= 3*brightest {
			rows++
		}
	}
	return rows
}

// problems collects what a scene check found wrong.
type problems []string

func (p *problems) addf(format string, a ...any) { *p = append(*p, fmt.Sprintf(format, a...)) }

// text checks a label: shown, with want as its text, and that text drawn in the capture.
func (p *problems) text(l *liveHUD, s reviewShot, name string, w *gtk.Label, want string) inkStats {
	if !w.Visible() {
		p.addf("%s is hidden", name)
	}
	if got := w.Text(); got != want {
		p.addf("%s shows %q, want %q", name, got, want)
	}
	k := s.inkIn(s.glyphs(l, w), w)
	if !k.thick(s.scale) {
		p.addf("%s has no ink in the capture (%v)", name, k)
	}
	return k
}

func inkNRGBA(c [3]uint8) color.NRGBA {
	return color.NRGBA{R: c[0], G: c[1], B: c[2], A: 0xff}
}

// yoloMarker checks the marker is visible and drawn as normal text against the capsule
// fill at no less than the 4.5:1 minimum.
func (p *problems) yoloMarker(l *liveHUD, s reviewShot) {
	k := p.text(l, s, "yolo marker", l.h.w.yolo, copybook.Text(copybook.HUDYolo))
	if k.count == 0 {
		return
	}
	if r := uitest.ContrastRatio(inkNRGBA(k.fg), inkNRGBA(k.fill)); r < uitest.MinTextContrast {
		p.addf("yolo marker normal-text contrast %.2f:1, want >= %.1f:1 (%v)", r, uitest.MinTextContrast, k)
	}
}

// inked checks a control: shown, and drawn inside its bounds less a logical pixel of edge.
func (p *problems) inked(l *liveHUD, s reviewShot, name string, w gtk.Widgetter) {
	if !gtk.BaseWidget(w).Visible() {
		p.addf("%s is hidden", name)
	}
	if k := s.inkIn(s.region(l, w).Inset(s.scale), w); !k.thick(s.scale) {
		p.addf("%s has no ink in the capture (%v)", name, k)
	}
}

func (p *problems) fixed(s reviewShot, shape layout.Shape) {
	want := layout.Height(shape, 0, 0) * s.scale
	if got := s.drawn.Dy(); got < want-1 || got > want+1 {
		p.addf("capsule is %d px high, want the fixed %d", got, want)
	}
}

// words checks live words in the header: the stable words, then the dimmer tentative tail.
func (p *problems) words(l *liveHUD, s reviewShot, v hudmodel.View) {
	w := l.h.w
	if w.label.Visible() {
		p.addf("the status label shows beside the words")
	}
	stable := p.text(l, s, "stable words", w.stable, v.Stable)
	tentative := p.text(l, s, "tentative words", w.tentative, v.Tentative)
	if tentative.thick(s.scale) && tentative.peak >= stable.peak {
		p.addf("the tentative words are not dimmer: stable %v, tentative %v", stable, tentative)
	}
	p.fixed(s, layout.Banner)
}

func checkWords(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	p.words(l, s, v)
	return p
}

func checkListening(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	p.words(l, s, v)
	if m := l.h.field.Mode(); m != dots.Voice {
		p.addf("the field is in mode %d, want the voice (%d)", m, dots.Voice)
	}
	// The voice opens the braid off the flat line, across dot rows.
	if n := s.brightRows(l); n < 2 {
		p.addf("the field lights %d dot rows near full strength: it is not following the voice", n)
	}
	return p
}

func checkIsland(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	p.text(l, s, "status label", l.h.w.label, copybook.Text(copybook.HUDThinking))
	p.fixed(s, layout.Island)
	return p
}

func checkYoloIdle(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	w := l.h.w
	if w.label.Visible() {
		p.addf("compact idle shows the status label")
	}
	if w.words.Visible() {
		p.addf("compact idle shows live words")
	}
	if w.count.Visible() {
		p.addf("compact idle shows the counter")
	}
	if w.close.Visible() {
		p.addf("compact idle shows the close button")
	}
	p.yoloMarker(l, s)
	p.fixed(s, layout.Island)
	return p
}

func checkYoloBusy(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	p.text(l, s, "status label", l.h.w.label, copybook.Text(copybook.HUDThinking))
	p.yoloMarker(l, s)
	p.fixed(s, layout.Island)
	return p
}

func checkYoloApproval(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	w := l.h.w
	p.text(l, s, "status label", w.label, copybook.Text(copybook.HUDWaiting))
	p.yoloMarker(l, s)
	p.text(l, s, "approval title", w.approvalTitle, v.Approval.Title)
	if w.deny == nil || w.allow == nil {
		p.addf("approval buttons are not built")
		return p
	}
	p.inked(l, s, "deny button", w.deny)
	p.inked(l, s, "allow button", w.allow)
	return p
}

func checkStep(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	p.text(l, s, "step title", l.h.w.label, v.Step.Title)
	p.text(l, s, "step count", l.h.w.count, copybook.StepN(v.StepCount))
	p.fixed(s, layout.Banner)
	return p
}

func checkPaused(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	w := l.h.w
	p.text(l, s, "status label", w.label, copybook.Text(copybook.HUDPaused))
	if !w.paused.Visible() {
		p.addf("the paused row is hidden")
	}
	p.text(l, s, "pause reason", w.reason, v.Reason)
	p.inked(l, s, "stop button", w.stop)
	p.inked(l, s, "resume button", w.resume)
	return p
}

// checkStream checks a reply still streaming, expanded: the card opens past the collapsed
// cap, up to the open cap, and the text in the capture runs past the collapsed cap too. As
// in opened, a panel the output caps first has less room: the capsule stops at the output's
// cap, the card takes what is left past the collapsed cap, and the reply scrolls inside the
// card, not the panel.
func checkStream(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	w := l.h.w
	p.text(l, s, "status label", w.label, copybook.Text(copybook.HUDThinking))
	if w.close.Visible() {
		p.addf("a streaming reply shows the close button")
	}
	if got := w.reply.Text(); got != v.AssistantMessage {
		p.addf("the reply shows %d bytes, want the %d streamed", len(got), len(v.AssistantMessage))
	}
	p.inked(l, s, "expand button", w.expand)
	c := l.replyCard()
	want := min(c.text, replyOpen)
	outCap := layout.Height(layout.Panel, math.MaxInt32/2, l.outputH())
	if got := l.height(); got < outCap {
		if c.height != want {
			p.addf("reply card is %d high in a %d capsule, want the expanded height %d (open cap %d, text %d, %d lines)",
				c.height, got, want, replyOpen, c.text, c.lines)
		}
	} else {
		if got > outCap {
			p.addf("capsule is %d high, past the output cap %d", got, outCap)
		}
		if c.height <= replyClosed || c.height > want {
			p.addf("reply card is %d high in the output-capped capsule, want the expanded height: past the collapsed %d and at most %d",
				c.height, replyClosed, want)
		}
		if clip := w.clip.VAdjustment(); clip.Upper() > clip.PageSize()+0.5 {
			p.addf("the panel scrolls (content %.0f, page %.0f) instead of the reply card", clip.Upper(), clip.PageSize())
		}
	}
	if adj := w.replyScroll.VAdjustment(); c.text > c.height && adj.Upper() <= adj.PageSize() {
		p.addf("the reply card does not scroll: content %.0f fits the page %.0f, text %d in a %d card",
			adj.Upper(), adj.PageSize(), c.text, c.height)
	}
	// The text's left half, down to the expand button: the card's scrollbar and the button
	// are not text.
	card := s.region(l, w.replyScroll).Intersect(s.glyphs(l, w.reply))
	card.Max.X = card.Min.X + card.Dx()/2
	if e := s.region(l, w.expand); !e.Empty() {
		card.Max.Y = min(card.Max.Y, e.Min.Y)
	}
	k := s.inkIn(card, w.reply)
	top := s.region(l, w.replyScroll).Min.Y
	if !k.thick(s.scale) || k.bottom-top <= replyClosed*s.scale {
		p.addf("the reply's ink ends %d px below the card's top, within the collapsed cap %d px (%v)",
			k.bottom-top, replyClosed*s.scale, k)
	}
	return p
}

func checkError(l *liveHUD, s reviewShot, v hudmodel.View) []string {
	var p problems
	w := l.h.w
	p.text(l, s, "status label", w.label, copybook.Text(copybook.HUDError))
	p.text(l, s, "error text", w.errText, v.Error)
	p.inked(l, s, "close button", w.close)
	return p
}
