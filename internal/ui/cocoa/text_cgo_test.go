//go:build darwin && cgo

package cocoa

import (
	"bytes"
	"math"
	"testing"
)

func testFont(t *testing.T, s FontSpec) *Font {
	t.Helper()
	f, err := NewFont(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Close)
	return f
}

func TestFontRefusesBadInput(t *testing.T) {
	for _, size := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, err := NewFont(FontSpec{Size: size, Weight: 400}); err == nil {
			t.Errorf("a font of size %v was made", size)
		}
	}
	f := testFont(t, FontSpec{Size: 13, Weight: 400})
	if _, err := f.Width("bad \xff"); err == nil {
		t.Error("text that is not UTF-8 was measured")
	}
	if err := f.Draw(make([]byte, 100), 10, 10, 1, "bad \xff"); err == nil {
		t.Error("text that is not UTF-8 was drawn")
	}
	for _, c := range []struct {
		n, w, h int
		scale   float64
	}{{99, 10, 10, 1}, {100, 0, 10, 1}, {100, 10, -1, 1}, {100, 10, 10, 0}, {100, 10, 10, math.NaN()}, {8, math.MaxInt, 2, 1}} {
		if err := f.Draw(make([]byte, c.n), c.w, c.h, c.scale, "x"); err == nil {
			t.Errorf("drew into %+v", c)
		}
	}
}

func TestDrawIsCentredCoverage(t *testing.T) {
	f := testFont(t, FontSpec{Size: 13, Weight: 500})
	const w, h, scale = 80, 60, 2
	gray := make([]byte, w*h)
	if err := f.Draw(gray, w, h, scale, "x"); err != nil {
		t.Fatal(err)
	}
	top, bottom, peak := h, 0, byte(0)
	for y := range h {
		for x := range w {
			if v := gray[y*w+x]; v > 0 {
				top, bottom, peak = min(top, y), max(bottom, y), max(peak, v)
			}
		}
	}
	if peak < 200 {
		t.Errorf("the darkest pixel is only %d", peak)
	}
	// An x stands on the baseline: a little below the middle of its line, not at its bottom.
	if top < h/4 || bottom < h/2 || bottom > h*3/4 {
		t.Errorf("an x covers rows %d to %d of %d", top, bottom, h)
	}
	wide, err := f.Width("x")
	if err != nil {
		t.Fatal(err)
	}
	for y := range h {
		for x := int(math.Ceil(wide*scale)) + 1; x < w; x++ {
			if gray[y*w+x] != 0 {
				t.Fatalf("ink at x %d, past the measured width %v", x, wide)
			}
		}
	}
}

func TestImageRoundTrip(t *testing.T) {
	// Two rows of premultiplied BGRA: opaque red, half blue, nothing; then green, white, black.
	pix := []byte{
		0, 0, 255, 255, 128, 0, 0, 128, 0, 0, 0, 0,
		0, 255, 0, 255, 255, 255, 255, 255, 0, 0, 0, 255,
	}
	img, err := NewImage(pix, 3, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(pix)
	clear(pix) // the image must not read the caller's buffer later
	got, err := img.Pixels()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("pixels\n%v, want\n%v", got, want)
	}
	img.Close()
	img.Close()
	if _, err := img.Pixels(); err == nil {
		t.Error("a closed image was read")
	}
	if _, err := NewImage(pix, 3, 3); err == nil {
		t.Error("an image larger than its pixels was made")
	}
}
