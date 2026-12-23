//go:build linux

package setup

import (
	"math"

	"github.com/diamondburned/gotk4/pkg/cairo"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// markStroke is the line width of every mark in logical px: at 2x each stroke has solid
// device pixels at the full foreground color, which keeps the mark at component contrast.
const markStroke = 2

// mark is a check row's status mark: a check, a circled cross or a dash, drawn in the
// widget's CSS foreground color. Working and the optional check's failure are muted; a
// required failure takes the full text color. The draw function only reads kind and the
// style color: it changes nothing and builds no layouts.
type mark struct {
	area *gtk.DrawingArea
	kind markKind
}

func newMark() *mark {
	m := &mark{area: gtk.NewDrawingArea()}
	m.area.SetContentWidth(style.IconSize)
	m.area.SetContentHeight(style.IconSize)
	m.area.AddCSSClass(style.ClassMuted)
	m.area.SetDrawFunc(m.draw)
	return m
}

// set changes the shape and accessible name from the row the page showed before. Muted
// follows whether the mark is a required failure, so only that transition changes the
// class; optional marks stay muted across their states.
func (m *mark) set(oldKind markKind, oldName string, k markKind, name string) {
	if oldName != name {
		m.area.UpdateProperty([]gtk.AccessibleProperty{gtk.AccessiblePropertyLabel},
			[]coreglib.Value{*coreglib.NewValue(name)})
	}
	if (oldKind == markFailed) != (k == markFailed) {
		if k == markFailed {
			m.area.RemoveCSSClass(style.ClassMuted)
		} else {
			m.area.AddCSSClass(style.ClassMuted)
		}
	}
	if k != m.kind {
		m.kind = k
		m.area.QueueDraw()
	}
}

func (m *mark) draw(area *gtk.DrawingArea, cr *cairo.Context, width, height int) {
	c := area.Color()
	cr.SetSourceRGBA(float64(c.Red()), float64(c.Green()), float64(c.Blue()), float64(c.Alpha()))
	cr.SetLineWidth(markStroke)
	cr.SetLineCap(cairo.LineCapRound)
	cr.SetLineJoin(cairo.LineJoinRound)
	x := float64(width-style.IconSize) / 2
	y := float64(height-style.IconSize) / 2
	switch m.kind {
	case markOK:
		cr.MoveTo(x+3.5, y+8.5)
		cr.LineTo(x+6.5, y+11.5)
		cr.LineTo(x+12.5, y+4.5)
	case markFailed:
		cr.Arc(x+8, y+8, 7, 0, 2*math.Pi)
		cr.Stroke()
		cr.MoveTo(x+5.5, y+5.5)
		cr.LineTo(x+10.5, y+10.5)
		cr.MoveTo(x+10.5, y+5.5)
		cr.LineTo(x+5.5, y+10.5)
	case markOptional:
		cr.MoveTo(x+4, y+8)
		cr.LineTo(x+12, y+8)
	case markUnchecked:
		// A small ring, clearly inside the failed mark's full-size circle.
		cr.Arc(x+8, y+8, 4, 0, 2*math.Pi)
	}
	cr.Stroke()
}
