package winhud

import (
	"errors"
	"fmt"
	"math"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// fontCount is the number of Font roles; the role constants are 0..fontCount-1.
const fontCount = int(FontMono) + 1

// macText is one display scale's fonts, drawn with Core Text. A logical pixel is a point, so the
// fonts are made at their logical size and drawn enlarged: widths are the same on every display
// and the system font keeps the spacing it has at that size. Core Text substitutes fonts for
// scripts and emoji the system font lacks, in measuring and in drawing; emoji come out as gray
// pictures.
type macText struct {
	sc    scale
	fonts [fontCount]*cocoa.Font
	err   error
}

var errTextClosed = errors.New("winhud: text renderer is closed")

// newText makes the role fonts for a display scale, with the function that frees them.
func newText(sc scale) (textRaster, func() error, error) {
	t, err := newMacText(sc)
	if err != nil {
		return nil, nil, err
	}
	return t, func() error { t.close(); return nil }, nil
}

func newMacText(sc scale) (*macText, error) {
	if sc.dpi == 0 {
		return nil, errors.New("winhud: text at no scale")
	}
	t := &macText{sc: sc}
	for f := range Font(fontCount) {
		spec := f.Spec()
		font, err := cocoa.NewFont(cocoa.FontSpec{
			Size: float64(spec.Size), Weight: spec.Weight, Mono: f.Monospace(), Italic: f.Italic(),
			// These roles hold the counts that change in place.
			Digits: f == FontLabel || f == FontMeta,
		})
		if err != nil {
			t.close()
			return nil, fmt.Errorf("winhud: font role %d: %w", f, err)
		}
		t.fonts[f] = font
	}
	return t, nil
}

func (t *macText) scale() scale { return t.sc }

func (t *macText) takeErr() error {
	err := t.err
	t.err = nil
	return err
}

// Advance is s's width at f in logical pixels, rounded up so a line that measures as fitting
// does. A failure measures as 0 and is kept for takeErr.
func (t *macText) Advance(s string, f Font) int {
	if s == "" {
		return 0
	}
	w, err := 0.0, errTextClosed
	if font := t.fonts[f]; font != nil {
		w, err = font.Width(s)
	}
	if err != nil {
		if t.err == nil {
			t.err = err
		}
		return 0
	}
	return int(math.Ceil(w))
}

func (t *macText) draw(m mask, s string, f Font) error {
	font := t.fonts[f]
	if font == nil {
		return errTextClosed
	}
	return font.Draw(m.cov, m.w, m.h, float64(t.sc.dpi)/baseDPI, s)
}

// close frees the fonts; the renderer fails every later call.
func (t *macText) close() {
	for i, f := range t.fonts {
		if f != nil {
			f.Close()
			t.fonts[i] = nil
		}
	}
}
