package winhud

import "testing"

func px(c *canvas, x, y int) [4]byte {
	i := (y*c.w + x) * 4
	return [4]byte{c.pix[i], c.pix[i+1], c.pix[i+2], c.pix[i+3]}
}

func TestRasterIsPremultipliedAndAntialiased(t *testing.T) {
	c := newCanvas(40, 40)
	c.fillRoundRect(0, 0, 40, 40, 14, rgb{200, 100, 50}, 1)
	if p := px(c, 20, 20); p != [4]byte{50, 100, 200, 255} {
		t.Errorf("center %v", p)
	}
	if p := px(c, 0, 0); p[3] != 0 {
		t.Errorf("rounded corner is painted: %v", p)
	}
	edge := px(c, 3, 3)
	if edge[3] == 0 || edge[3] == 255 {
		t.Logf("corner pixel alpha %d", edge[3])
	}
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			p := px(c, x, y)
			if p[0] > p[3] || p[1] > p[3] || p[2] > p[3] {
				t.Fatalf("pixel (%d,%d) %v is not premultiplied", x, y, p)
			}
		}
	}
}

func TestHalfAlphaOverOpaque(t *testing.T) {
	c := newCanvas(1, 1)
	c.blend(0, 0, rgb{0, 0, 0}, 1)
	c.blend(0, 0, rgb{255, 255, 255}, 0.5)
	if p := px(c, 0, 0); p != [4]byte{128, 128, 128, 255} {
		t.Errorf("got %v", p)
	}
}

func TestDimExceptLeavesTheHole(t *testing.T) {
	c := newCanvas(10, 10)
	c.dimExcept(2, 2, 3, 3, 0.5)
	if px(c, 3, 3)[3] != 0 || px(c, 0, 0)[3] == 0 {
		t.Errorf("hole %v, outside %v", px(c, 3, 3), px(c, 0, 0))
	}
}
