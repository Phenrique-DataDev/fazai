package winhud

// The settings window's layout, apart from Windows: a fixed header and feedback strips over a
// body that scrolls when the window is shorter than it. Lengths are logical pixels scaled to
// the window's DPI.

const (
	setMargin     = 16
	setGap        = 8
	setHintGap    = 2
	setSectionGap = 16
	setButtonH    = 28
	setButtonPad  = 24
	setButtonMinW = 80
	setEditH      = 24
	setRowH       = 22
	setMarkW      = 26 // a radio's or checkbox's box and its padding
	setListRows   = 6
	setStripRows  = 3 // a feedback strip's lines before it scrolls

	setWidth, setHeight       = 520, 720
	setMinWidth, setMinHeight = 380, 360
)

// textMeasure is the height text wraps to at a width, and its width on one line.
type textMeasure interface {
	height(id ctlID, width int) int
	width(id ctlID) int
}

type settingsLayout struct {
	rects map[ctlID]pxRect // header rects in window coordinates, body rects in body ones
	// top is where the body viewport starts; content is the body's full height.
	top, content int
}

// layoutSettings places every control that hidden does not report, in a client area w wide.
// line is the height of one line of text and item of one list row, both in device pixels.
func layoutSettings(w int, sc scale, line, item int, hidden func(ctlID) bool, m textMeasure) settingsLayout {
	return layoutForm(settingsControls(), w, sc, line, item, hidden, m)
}

// layoutForm is layoutSettings for any controls that have the settings' header.
func layoutForm(specs []ctlSpec, w int, sc scale, line, item int, hidden func(ctlID) bool, m textMeasure) settingsLayout {
	l := settingsLayout{rects: map[ctlID]pxRect{}}
	margin, gap := sc.dev(setMargin), sc.dev(setGap)
	inner := max(1, w-2*margin)
	put := func(id ctlID, x, y, cw, ch int) { l.rects[id] = pxRect{x, y, x + cw, y + ch} }
	button := func(id ctlID) int { return max(sc.dev(setButtonMinW), m.width(id)+sc.dev(setButtonPad)) }

	// Header: the title, then Applied, Discard and Save from the right.
	bh := max(sc.dev(setButtonH), line+sc.dev(setGap))
	y := margin
	x := w - margin - button(ctlSave)
	put(ctlSave, x, y, button(ctlSave), bh)
	x -= gap + button(ctlDiscard)
	put(ctlDiscard, x, y, button(ctlDiscard), bh)
	// Applied sits beside the buttons, or under them when there is no room.
	below := false
	if !hidden(ctlApplied) {
		aw := m.width(ctlApplied) + gap
		if left := x - gap - aw; left >= margin {
			x = left
			put(ctlApplied, x, y+(bh-line)/2, aw, line)
		} else {
			below = true
		}
	}
	put(ctlTitle, margin, y, max(1, x-gap-margin), bh)
	y += bh + gap
	if below {
		put(ctlApplied, margin, y, inner, line)
		y += line + gap
	}

	strip := func(id ctlID, sw int) int {
		return min(max(line, m.height(id, sw)), setStripRows*line)
	}
	if !hidden(ctlFailure) {
		h := strip(ctlFailure, inner)
		put(ctlFailure, margin, y, inner, h)
		y += h + gap
	}
	if !hidden(ctlNotice) {
		dw := button(ctlDismiss)
		nw := max(1, inner-gap-dw)
		h := strip(ctlNotice, nw)
		put(ctlNotice, margin, y, nw, h)
		put(ctlDismiss, margin+nw+gap, y, dw, bh)
		y += max(h, bh) + gap
	}
	l.top = y

	by := 0
	for i := 0; i < len(specs); i++ {
		s := specs[i]
		if s.id.header() || hidden(s.id) {
			continue
		}
		switch s.kind {
		case kindHeading:
			if by > 0 {
				by += sc.dev(setSectionGap)
			}
			h := m.height(s.id, inner)
			put(s.id, margin, by, inner, h)
			by += h + gap
		case kindText, kindMessage:
			h := m.height(s.id, inner)
			put(s.id, margin, by, inner, h)
			by += h + sc.dev(setHintGap)
		case kindEdit:
			h := max(sc.dev(setEditH), line+sc.dev(setGap))
			put(s.id, margin, by+sc.dev(setHintGap), inner, h)
			by += sc.dev(setHintGap) + h + gap
		case kindList:
			h := setListRows*item + sc.dev(4) // the border
			put(s.id, margin, by, inner, h)
			by += h + gap
		case kindButton:
			put(s.id, margin, by, button(s.id), bh)
			by += bh + gap
		case kindCheck:
			// A label too long for the line wraps inside its own box.
			cw := min(inner, m.width(s.id)+sc.dev(setMarkW))
			h := max(sc.dev(setRowH), m.height(s.id, max(1, cw-sc.dev(setMarkW))))
			put(s.id, margin, by, cw, h)
			by += h + sc.dev(setHintGap)
		case kindRadio:
			// Consecutive radios of one group flow across and wrap.
			x, h := margin, max(sc.dev(setRowH), line)
			for ; i < len(specs) && specs[i].kind == kindRadio; i++ {
				r := specs[i].id
				if hidden(r) {
					continue
				}
				rw := min(inner, m.width(r)+sc.dev(setMarkW))
				if x > margin && x+rw > margin+inner {
					x, by = margin, by+h
				}
				put(r, x, by, rw, h)
				x += rw + gap
			}
			i--
			by += h + gap
		}
	}
	l.content = by + margin - gap
	return l
}

// scrollTo is the body offset nearest pos that shows as much body as fits in view.
func scrollTo(pos, content, view int) int { return max(0, min(pos, content-view)) }

// reveal is the offset nearest pos that brings r wholly into a view tall viewport, or its top
// when it is taller.
func reveal(pos, view int, r pxRect) int {
	switch {
	case r.y0 < pos:
		return r.y0
	case r.y1 > pos+view:
		return min(r.y0, r.y1-view)
	}
	return pos
}
