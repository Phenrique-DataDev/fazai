package winhud

import "math"

// canvas is a premultiplied BGRA pixel buffer, the layout UpdateLayeredWindow takes.
type canvas struct {
	pix  []byte
	w, h int
}

func newCanvas(w, h int) *canvas { return &canvas{pix: make([]byte, w*h*4), w: w, h: h} }

func (c *canvas) clear() { clear(c.pix) }

// blend puts color col at coverage a (0..1) over pixel (x, y).
func (c *canvas) blend(x, y int, col rgb, a float64) {
	if a <= 0 || x < 0 || y < 0 || x >= c.w || y >= c.h {
		return
	}
	a = min(a, 1)
	i := (y*c.w + x) * 4
	inv := 1 - a
	c.pix[i] = uint8(float64(col.B)*a + float64(c.pix[i])*inv + 0.5)
	c.pix[i+1] = uint8(float64(col.G)*a + float64(c.pix[i+1])*inv + 0.5)
	c.pix[i+2] = uint8(float64(col.R)*a + float64(c.pix[i+2])*inv + 0.5)
	c.pix[i+3] = uint8(255*a + float64(c.pix[i+3])*inv + 0.5)
}

// roundRectCoverage is how much of pixel (px, py) lies inside a rounded rectangle, from the signed
// distance to its edge: a one-pixel antialiased edge.
func roundRectDist(px, py, x, y, w, h, r float64) float64 {
	cx, cy := x+w/2, y+h/2
	qx := math.Abs(px-cx) - (w/2 - r)
	qy := math.Abs(py-cy) - (h/2 - r)
	out := math.Hypot(max(qx, 0), max(qy, 0))
	in := min(max(qx, qy), 0)
	return out + in - r
}

// fillRoundRect fills a rounded rectangle with col at opacity alpha.
func (c *canvas) fillRoundRect(x, y, w, h, r float64, col rgb, alpha float64) {
	r = min(r, w/2, h/2)
	for py := max(0, int(y)); py < min(c.h, int(math.Ceil(y+h))); py++ {
		for px := max(0, int(x)); px < min(c.w, int(math.Ceil(x+w))); px++ {
			d := roundRectDist(float64(px)+0.5, float64(py)+0.5, x, y, w, h, r)
			c.blend(px, py, col, alpha*clamp01(0.5-d))
		}
	}
}

// strokeRoundRect draws a rounded rectangle's outline of width lw centered on its edge.
func (c *canvas) strokeRoundRect(x, y, w, h, r, lw float64, col rgb, alpha float64) {
	r = min(r, w/2, h/2)
	for py := max(0, int(y-lw)); py < min(c.h, int(math.Ceil(y+h+lw))); py++ {
		for px := max(0, int(x-lw)); px < min(c.w, int(math.Ceil(x+w+lw))); px++ {
			d := math.Abs(roundRectDist(float64(px)+0.5, float64(py)+0.5, x, y, w, h, r))
			c.blend(px, py, col, alpha*clamp01(lw/2+0.5-d))
		}
	}
}

// fillEllipse fills the ellipse inscribed in a rectangle.
func (c *canvas) fillEllipse(x, y, w, h float64, col rgb, alpha float64) {
	c.ellipse(x, y, w, h, -1, col, alpha)
}

// strokeEllipse draws the outline (width lw) of the ellipse inscribed in a rectangle.
func (c *canvas) strokeEllipse(x, y, w, h, lw float64, col rgb, alpha float64) {
	c.ellipse(x, y, w, h, lw, col, alpha)
}

func (c *canvas) ellipse(x, y, w, h, lw float64, col rgb, alpha float64) {
	if w <= 0 || h <= 0 {
		return
	}
	cx, cy, rx, ry := x+w/2, y+h/2, w/2, h/2
	m := max(lw, 1)
	for py := max(0, int(y-m)); py < min(c.h, int(math.Ceil(y+h+m))); py++ {
		for px := max(0, int(x-m)); px < min(c.w, int(math.Ceil(x+w+m))); px++ {
			dx, dy := (float64(px)+0.5-cx)/rx, (float64(py)+0.5-cy)/ry
			k := math.Hypot(dx, dy)
			// Distance to the edge in pixels, approximated by the radial gradient's scale.
			d := (k - 1) * min(rx, ry)
			if lw < 0 {
				c.blend(px, py, col, alpha*clamp01(0.5-d))
			} else {
				c.blend(px, py, col, alpha*clamp01(lw/2+0.5-math.Abs(d)))
			}
		}
	}
}

// line draws a segment of width lw with round caps.
func (c *canvas) line(x0, y0, x1, y1, lw float64, col rgb, alpha float64) {
	minX, maxX := min(x0, x1)-lw, max(x0, x1)+lw
	minY, maxY := min(y0, y1)-lw, max(y0, y1)+lw
	dx, dy := x1-x0, y1-y0
	l2 := dx*dx + dy*dy
	for py := max(0, int(minY)); py < min(c.h, int(math.Ceil(maxY))); py++ {
		for px := max(0, int(minX)); px < min(c.w, int(math.Ceil(maxX))); px++ {
			fx, fy := float64(px)+0.5, float64(py)+0.5
			t := 0.0
			if l2 > 0 {
				t = clamp01(((fx-x0)*dx + (fy-y0)*dy) / l2)
			}
			d := math.Hypot(fx-(x0+t*dx), fy-(y0+t*dy))
			c.blend(px, py, col, alpha*clamp01(lw/2+0.5-d))
		}
	}
}

// mask composites col through a coverage mask (one byte per pixel, the text layer) at (ox, oy).
func (c *canvas) mask(cov []byte, mw, mh, ox, oy int, col rgb) {
	for y := 0; y < mh; y++ {
		for x := 0; x < mw; x++ {
			if a := cov[y*mw+x]; a != 0 {
				c.blend(ox+x, oy+y, col, float64(a)/255)
			}
		}
	}
}

// dimExcept darkens the whole canvas except the rectangle (x, y, w, h): the highlight annotation.
func (c *canvas) dimExcept(x, y, w, h int, alpha float64) {
	for py := 0; py < c.h; py++ {
		for px := 0; px < c.w; px++ {
			if px >= x && py >= y && px < x+w && py < y+h {
				continue
			}
			c.blend(px, py, rgb{}, alpha)
		}
	}
}

func clamp01(v float64) float64 { return min(max(v, 0), 1) }
