//go:build !windows

package canvas

import (
	"fmt"
	"math"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/pangocairo"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// build rasterises list for a width × height output at scale into a new layer covering only
// what is drawn, clipped to the output and snapped to device pixels. Geometry is drawn where
// the scene put it, offscreen parts included: the layer's extent is the only clip. It returns
// a nil layer when nothing static is drawn.
func (p *Painter) build(list *scene.DrawList, width, height, scale float64) (*cairo.Surface, float64, float64, error) {
	if list == nil || (!list.Dim && len(list.Items) == 0) {
		return nil, 0, 0, nil
	}
	labels := make([]label, 0, countLabels(list))
	var b bounds
	if list.Dim {
		b.add(rect{w: width, h: height})
	}
	for _, it := range list.Items {
		switch it.Kind {
		case core.AnnCircle, core.AnnRect:
			b.add(pad(rect{x: it.Rect.X, y: it.Rect.Y, w: it.Rect.W, h: it.Rect.H}, scene.StrokePad))
		case core.AnnArrow:
			b.add(pad(span(it.From, it.To, it.HeadL, it.HeadR), scene.StrokePad))
		case core.AnnLabel:
			l := p.layoutLabel(it, width, height)
			labels = append(labels, l)
			b.add(l.plate)
			b.add(pad(span(it.From), dotRadius+dotHalo))
		}
	}
	// Device pixel extent of what is drawn, inside the output. The output itself is at most
	// maxLayerSide px a side, so these are exact small integers.
	x0 := math.Floor(math.Max(b.x0, 0) * scale)
	y0 := math.Floor(math.Max(b.y0, 0) * scale)
	x1 := math.Ceil(math.Min(b.x1, width) * scale)
	y1 := math.Ceil(math.Min(b.y1, height) * scale)
	if !b.set || x1 <= x0 || y1 <= y0 {
		return nil, 0, 0, nil
	}
	pw, ph := x1-x0, y1-y0
	if pw > maxLayerSide || ph > maxLayerSide || pw*ph > maxLayerPixels {
		return nil, 0, 0, ErrLayerSize
	}
	layer := p.seed.CreateSimilar(cairo.ContentColorAlpha, int(pw), int(ph))
	if err := layer.Status().ToError(); err != nil {
		layer.Close()
		return nil, 0, 0, fmt.Errorf("canvas: create static layer %v×%v: %w", pw, ph, err)
	}
	cr := cairo.Create(layer)
	cr.Translate(-x0, -y0)
	cr.Scale(scale, scale)
	drawStatic(cr, list, labels, width, height)
	err := cr.Status().ToError()
	cr.Close()
	if err == nil {
		layer.Flush()
		err = layer.Status().ToError()
	}
	if err != nil {
		layer.Close()
		return nil, 0, 0, fmt.Errorf("canvas: draw static layer: %w", err)
	}
	return layer, x0, y0, nil
}

// drawStatic draws the dim backdrop with its cut-outs, then every item in scene order.
func drawStatic(cr *cairo.Context, list *scene.DrawList, labels []label, width, height float64) {
	cr.SetLineCap(cairo.LineCapRound)
	cr.SetLineJoin(cairo.LineJoinRound)
	if list.Dim {
		cr.SetSourceRGBA(plateColor.r, plateColor.g, plateColor.b, dimAlpha)
		cr.Rectangle(0, 0, width, height)
		cr.Fill()
		// Clearing every hole in one winding fill unions overlapping cut-outs: a pixel
		// inside two holes stays clear rather than flipping back to dim.
		cr.SetOperator(cairo.OperatorClear)
		cr.SetFillRule(cairo.FillRuleWinding)
		for _, h := range list.Holes {
			cr.Rectangle(h.X, h.Y, h.W, h.H)
		}
		cr.Fill()
		cr.SetOperator(cairo.OperatorOver)
	}
	next := 0
	for _, it := range list.Items {
		switch it.Kind {
		case core.AnnCircle:
			ellipsePath(cr, it.Rect)
			doubleStroke(cr, roleColor(it.Color))
		case core.AnnRect:
			roundedPath(cr, rect{x: it.Rect.X, y: it.Rect.Y, w: it.Rect.W, h: it.Rect.H}, rectRadius)
			doubleStroke(cr, roleColor(it.Color))
		case core.AnnArrow:
			cr.NewPath()
			cr.MoveTo(it.From.X, it.From.Y)
			cr.LineTo(it.To.X, it.To.Y)
			cr.MoveTo(it.HeadL.X, it.HeadL.Y)
			cr.LineTo(it.To.X, it.To.Y)
			cr.LineTo(it.HeadR.X, it.HeadR.Y)
			doubleStroke(cr, roleColor(it.Color))
		case core.AnnLabel:
			if next < len(labels) {
				drawLabel(cr, labels[next])
				next++
			}
		}
	}
}

// doubleStroke strokes the current path as a dark halo under a coloured core and clears it.
func doubleStroke(cr *cairo.Context, c rgb) {
	cr.SetLineWidth(haloWidth)
	cr.SetSourceRGBA(plateColor.r, plateColor.g, plateColor.b, haloAlpha)
	cr.StrokePreserve()
	cr.SetLineWidth(coreWidth)
	cr.SetSourceRGB(c.r, c.g, c.b)
	cr.Stroke()
}

// drawLabel paints the backing plate, the text in the HUD label colour and the role-coloured
// anchor dot.
func drawLabel(cr *cairo.Context, l label) {
	roundedPath(cr, l.plate, labelRadius)
	cr.SetSourceRGBA(plateColor.r, plateColor.g, plateColor.b, plateAlpha)
	cr.Fill()
	cr.SetSourceRGB(labelColor.r, labelColor.g, labelColor.b)
	cr.MoveTo(l.plate.x+labelPadX, l.plate.y+labelPadY)
	pangocairo.ShowLayout(cr, l.layout)
	cr.NewPath()
	cr.Arc(l.anchor.X, l.anchor.Y, dotRadius, 0, 2*math.Pi)
	cr.SetLineWidth(2 * dotHalo)
	cr.SetSourceRGBA(plateColor.r, plateColor.g, plateColor.b, haloAlpha)
	cr.StrokePreserve()
	cr.SetSourceRGB(l.color.r, l.color.g, l.color.b)
	cr.Fill()
}

// ellipsePath adds the ellipse inscribed in r as the current path. The scale is undone before
// stroking so the stroke width stays uniform.
func ellipsePath(cr *cairo.Context, r desktop.Rect) {
	cr.NewPath()
	cr.Save()
	cr.Translate(r.X+r.W/2, r.Y+r.H/2)
	cr.Scale(r.W/2, r.H/2)
	cr.Arc(0, 0, 1, 0, 2*math.Pi)
	cr.Restore()
}

// roundedPath adds r with corners of radius rad (at most half its shorter side) as the current
// path.
func roundedPath(cr *cairo.Context, r rect, rad float64) {
	rad = math.Min(rad, math.Min(r.w, r.h)/2)
	cr.NewPath()
	cr.Arc(r.x+r.w-rad, r.y+rad, rad, -math.Pi/2, 0)
	cr.Arc(r.x+r.w-rad, r.y+r.h-rad, rad, 0, math.Pi/2)
	cr.Arc(r.x+rad, r.y+r.h-rad, rad, math.Pi/2, math.Pi)
	cr.Arc(r.x+rad, r.y+rad, rad, math.Pi, 3*math.Pi/2)
	cr.ClosePath()
}

// bounds accumulates the union of rectangles.
type bounds struct {
	x0, y0, x1, y1 float64
	set            bool
}

func (b *bounds) add(r rect) {
	if !b.set {
		b.x0, b.y0, b.x1, b.y1, b.set = r.x, r.y, r.x+r.w, r.y+r.h, true
		return
	}
	b.x0, b.y0 = math.Min(b.x0, r.x), math.Min(b.y0, r.y)
	b.x1, b.y1 = math.Max(b.x1, r.x+r.w), math.Max(b.y1, r.y+r.h)
}

// span is the bounding box of pts.
func span(pts ...desktop.Point) rect {
	x0, y0, x1, y1 := pts[0].X, pts[0].Y, pts[0].X, pts[0].Y
	for _, q := range pts[1:] {
		x0, y0 = math.Min(x0, q.X), math.Min(y0, q.Y)
		x1, y1 = math.Max(x1, q.X), math.Max(y1, q.Y)
	}
	return rect{x: x0, y: y0, w: x1 - x0, h: y1 - y0}
}

func pad(r rect, d float64) rect {
	return rect{x: r.x - d, y: r.y - d, w: r.w + 2*d, h: r.h + 2*d}
}

func countLabels(list *scene.DrawList) int {
	n := 0
	for _, it := range list.Items {
		if it.Kind == core.AnnLabel {
			n++
		}
	}
	return n
}
