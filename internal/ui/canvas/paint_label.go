//go:build !windows

package canvas

import (
	"math"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/pango"
	"github.com/diamondburned/gotk4/pkg/pangocairo"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Label metrics in logical px. The bubble sits labelGap below-right of its anchor dot, flips
// to the other side of the anchor when it would cross the output edge, and is then moved inside
// the output. Text wraps at the HUD panel width for a readable measure and is cut (ellipsized)
// only where it would run past the output's height; it is never shortened otherwise.
const (
	labelGap    = style.Space8
	labelMargin = style.Space8
	labelPadX   = style.Space8
	labelPadY   = style.Space4
	labelRadius = style.RadiusLG
	labelWrapW  = style.PanelMaxW
	labelFamily = "Inter,sans-serif"
)

var labelType = style.TypeStrong

// rect is a logical-px rectangle on one output.
type rect struct{ x, y, w, h float64 }

// label is one bubble, laid out and placed.
type label struct {
	layout *pango.Layout
	color  rgb
	anchor desktop.Point
	plate  rect
}

// fontContext returns the painter's Pango context and font, making them on first use. The
// context is made on the seed, the same kind of image surface as the layers, so layouts
// measured here render the same way into them. Making it this way also avoids gotk4 v0.4.1's
// checkptr failure on the default font map's dynamic cast.
func (p *Painter) fontContext() (*pango.Context, *pango.FontDescription) {
	if p.fonts == nil {
		cr := cairo.Create(p.seed)
		p.fonts = pangocairo.CreateContext(cr)
		cr.Close()
		fd := pango.NewFontDescription()
		fd.SetFamily(labelFamily)
		fd.SetWeight(pango.Weight(labelType.Weight))
		fd.SetAbsoluteSize(float64(labelType.Size * pango.SCALE))
		p.font = fd
	}
	return p.fonts, p.font
}

// layoutLabel lays out the item's text for an output of w × h logical px and places its plate.
func (p *Painter) layoutLabel(it scene.Item, w, h float64) label {
	ctx, fd := p.fontContext()
	m := labelInset(w, h)
	l := pango.NewLayout(ctx)
	l.SetFontDescription(fd)
	l.SetWrap(pango.WrapWordChar)
	l.SetEllipsize(pango.EllipsizeEnd)
	l.SetWidth(pangoUnits(math.Min(labelWrapW, w-2*m-2*labelPadX)))
	if th := h - 2*m - 2*labelPadY; th >= 1 {
		l.SetHeight(pangoUnits(th))
	} else {
		l.SetHeight(-1) // no room for more than a line: show one
	}
	l.SetText(it.Text) // literal text, never markup
	tw, th := l.PixelSize()
	pw, ph := float64(tw)+2*labelPadX, float64(th)+2*labelPadY
	return label{
		layout: l,
		color:  roleColor(it.Color),
		anchor: it.From,
		plate:  placePlate(it.From, pw, ph, w, h),
	}
}

// labelInset is the margin a plate keeps from the output edge, smaller on tiny outputs.
func labelInset(w, h float64) float64 {
	return math.Min(labelMargin, math.Min(w, h)/4)
}

// pangoUnits converts logical px to Pango units, at least one px. v is bounded by the output
// size, itself bounded by maxLayerSide, so the product fits an int.
func pangoUnits(v float64) int {
	return int(math.Floor(math.Max(v, 1) * pango.SCALE))
}

// placePlate puts a pw × ph plate next to anchor a on a w × h output: below-right by default,
// flipped left or up when that side would cross the edge, then kept inside the output.
func placePlate(a desktop.Point, pw, ph, w, h float64) rect {
	m := labelInset(w, h)
	x := a.X + labelGap
	if x+pw > w-m {
		x = a.X - labelGap - pw
	}
	y := a.Y + labelGap
	if y+ph > h-m {
		y = a.Y - labelGap - ph
	}
	return rect{x: fit(x, pw, m, w-m), y: fit(y, ph, m, h-m), w: pw, h: ph}
}

// fit moves a span [v, v+size) inside [lo, hi], pinning it to lo when it cannot fit.
func fit(v, size, lo, hi float64) float64 {
	if size >= hi-lo {
		return lo
	}
	return math.Min(math.Max(v, lo), hi-size)
}
