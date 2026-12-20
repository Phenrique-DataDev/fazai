//go:build !windows

package uitest

import (
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func solid(w, h int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestContrastRatioKnown(t *testing.T) {
	cases := []struct {
		a, b color.NRGBA
		want float64
	}{
		{color.NRGBA{A: 0xff}, color.NRGBA{0xff, 0xff, 0xff, 0xff}, 21.0},
		{color.NRGBA{0x77, 0x77, 0x77, 0xff}, color.NRGBA{0xff, 0xff, 0xff, 0xff}, 4.48},
		{color.NRGBA{0xde, 0xad, 0xbe, 0xff}, color.NRGBA{0xde, 0xad, 0xbe, 0xff}, 1.0},
	}
	for _, c := range cases {
		if got := ContrastRatio(c.a, c.b); math.Abs(got-c.want) > 0.01 {
			t.Errorf("ContrastRatio(%v, %v) = %.3f, want %.3f", c.a, c.b, got, c.want)
		}
	}
}

func TestSamplerAt(t *testing.T) {
	img := solid(4, 2, color.NRGBA{0x10, 0x14, 0x18, 0xff})
	img.SetNRGBA(2, 1, color.NRGBA{0xf2, 0xf2, 0xf2, 0xff})
	s, err := LoadPNG(writeTempPNG(t, img))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Size(); got != (image.Point{4, 2}) {
		t.Fatalf("size %v", got)
	}
	c, err := s.At(image.Point{2, 1})
	if err != nil || c.R != 0xf2 {
		t.Fatalf("At: %v %v", c, err)
	}
	for _, p := range []image.Point{{-1, 0}, {0, -1}, {4, 0}, {0, 2}} {
		if _, err := s.At(p); err == nil {
			t.Errorf("At(%v) outside image should fail", p)
		}
	}
}

func TestSamplerAverage(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			if x < 2 {
				img.SetNRGBA(x, y, color.NRGBA{0x00, 0x00, 0x00, 0xff})
			} else {
				img.SetNRGBA(x, y, color.NRGBA{0xfe, 0xfe, 0xfe, 0xff})
			}
		}
	}
	s, err := LoadPNG(writeTempPNG(t, img))
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Average(image.Rect(0, 0, 4, 2))
	if err != nil {
		t.Fatal(err)
	}
	if c.R != 0x7f {
		t.Errorf("mean channel = %#x, want 0x7f", c.R)
	}
	for _, r := range []image.Rectangle{image.Rect(0, 0, 0, 0), image.Rect(3, 0, 5, 1), image.Rect(-1, 0, 1, 1)} {
		if _, err := s.Average(r); err == nil {
			t.Errorf("Average(%v) should fail", r)
		}
	}
}

// TestSamplerTwoScale samples device pixels on a HiDPI capture: a logical 4x2
// scene rendered at scale 2 is an 8x4 PNG and a logical (x, y) sits at (2x, 2y).
func TestSamplerTwoScale(t *testing.T) {
	img := solid(8, 4, color.NRGBA{0x10, 0x14, 0x18, 0xff})
	for y := 2; y < 4; y++ {
		for x := 4; x < 8; x++ {
			img.SetNRGBA(x, y, color.NRGBA{0xf2, 0xf2, 0xf2, 0xff})
		}
	}
	s, err := LoadPNG(writeTempPNG(t, img))
	if err != nil {
		t.Fatal(err)
	}
	logical := image.Point{3, 1}
	c, err := s.At(logical.Mul(2))
	if err != nil {
		t.Fatal(err)
	}
	if c.R != 0xf2 {
		t.Errorf("scaled point = %v, want near-white", c)
	}
}

func TestRequireContrast(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.png")
	img := image.NewNRGBA(image.Rect(0, 0, 3, 1))
	img.SetNRGBA(0, 0, color.NRGBA{0xf2, 0xf2, 0xf2, 0xff})
	img.SetNRGBA(1, 0, color.NRGBA{0x10, 0x14, 0x18, 0xff})
	img.SetNRGBA(2, 0, color.NRGBA{0x30, 0x30, 0x30, 0xff})
	writePNG(t, path, img)
	s, err := LoadPNG(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequireContrast("caption", image.Point{0, 0}, image.Point{1, 0}, MinTextContrast); err != nil {
		t.Errorf("light on dark should pass 4.5:1: %v", err)
	}
	err = s.RequireContrast("dim", image.Point{2, 0}, image.Point{1, 0}, MinTextContrast)
	if err == nil || !strings.Contains(err.Error(), "below 4.5:1") {
		t.Errorf("want a measured failure, got %v", err)
	}
}

// TestLoadPNGRejectsNonOpaque: a translucent pixel would silently composite
// over black and fake a contrast, so the capture is refused instead.
func TestLoadPNGRejectsNonOpaque(t *testing.T) {
	img := solid(2, 2, color.NRGBA{0xf2, 0xf2, 0xf2, 0xff})
	img.SetNRGBA(1, 1, color.NRGBA{0x80, 0x80, 0x80, 0x80})
	if _, err := LoadPNG(writeTempPNG(t, img)); err == nil {
		t.Error("non-opaque capture should fail")
	}
}

func TestLoadSceneMissingAndMalformed(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadScene(dir, "hud-idle", "HEADLESS-1"); err == nil {
		t.Error("missing output PNG should fail")
	} else if !strings.Contains(err.Error(), "HEADLESS-1") {
		t.Errorf("error should name the output: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hud-idle.HEADLESS-1.png"), []byte("not a png"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadScene(dir, "hud-idle", "HEADLESS-1"); err == nil {
		t.Error("malformed PNG should fail")
	}
}

func TestRequireFresh(t *testing.T) {
	dir := t.TempDir()
	writePNG(t, filepath.Join(dir, PNGName("a", "HEADLESS-1")), solid(2, 2, color.NRGBA{0x11, 0x11, 0x11, 0xff}))
	writePNG(t, filepath.Join(dir, PNGName("b", "HEADLESS-1")), solid(2, 2, color.NRGBA{0x22, 0x22, 0x22, 0xff}))
	// Same pixels re-encoded make identical bytes: that is what a stale frame is.
	writePNG(t, filepath.Join(dir, PNGName("b2", "HEADLESS-1")), solid(2, 2, color.NRGBA{0x22, 0x22, 0x22, 0xff}))
	a, err := LoadCapture(dir, "a", "HEADLESS-1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadCapture(dir, "b", "HEADLESS-1")
	if err != nil {
		t.Fatal(err)
	}
	b2, err := LoadCapture(dir, "b2", "HEADLESS-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := RequireFresh(a, b); err != nil {
		t.Errorf("different frames should be fresh: %v", err)
	}
	if err := RequireFresh(b, b2); err == nil {
		t.Error("identical frames should report stale")
	}
}

func writeTempPNG(t *testing.T, img image.Image) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "img.png")
	writePNG(t, path, img)
	return path
}
