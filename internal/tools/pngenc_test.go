package tools

import (
	"bytes"
	"hash/adler32"
	"image"
	"image/png"
	"math/rand/v2"
	"testing"
)

func TestAdler32Combine(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, n := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {5, 7}, {65521, 3}, {70000, 140000}} {
		a := make([]byte, n[0])
		b := make([]byte, n[1])
		for i := range a {
			a[i] = byte(rng.Uint32())
		}
		for i := range b {
			b[i] = 0xff // worst case for the sums
		}
		want := adler32.Checksum(append(append([]byte{}, a...), b...))
		if got := adler32Combine(adler32.Checksum(a), adler32.Checksum(b), int64(len(b))); got != want {
			t.Fatalf("combine %v: got %08x want %08x", n, got, want)
		}
	}
}

// pngCase builds an image with flat panels, noise and a gradient so every filter type wins
// somewhere; translucent pixels force the RGBA path.
func pngCase(w, h int, opaque bool, off image.Point) *image.RGBA {
	rng := rand.New(rand.NewPCG(uint64(w), uint64(h)))
	full := image.NewRGBA(image.Rect(0, 0, w+off.X, h+off.Y))
	for y := range h + off.Y {
		for x := range w + off.X {
			i := full.PixOffset(x, y)
			switch {
			case y%40 < 12:
				full.Pix[i], full.Pix[i+1], full.Pix[i+2] = 30, 30, 36
			case x%97 < 20:
				full.Pix[i], full.Pix[i+1], full.Pix[i+2] = byte(rng.Uint32()), byte(rng.Uint32()), byte(rng.Uint32())
			default:
				full.Pix[i], full.Pix[i+1], full.Pix[i+2] = byte(x), byte(y), byte(x+y)
			}
			full.Pix[i+3] = 255
			if !opaque && (x+y)%7 == 0 {
				full.Pix[i+3] = byte(rng.Uint32())
			}
		}
	}
	return full.SubImage(image.Rect(off.X, off.Y, off.X+w, off.Y+h)).(*image.RGBA)
}

func TestEncodePNGRoundTrip(t *testing.T) {
	cases := []struct {
		w, h   int
		opaque bool
		off    image.Point
	}{
		{1, 1, true, image.Point{}},
		{1, 1, false, image.Point{}},
		{7, 3, true, image.Point{}},
		{3, 300, false, image.Point{}},
		{1280, 720, true, image.Point{}},
		{1281, 719, false, image.Point{}},
		{333, 257, true, image.Point{X: 17, Y: 9}}, // a zoom crop: non-zero bounds origin
	}
	for _, c := range cases {
		src := pngCase(c.w, c.h, c.opaque, c.off)
		data, err := encodePNG(src)
		if err != nil {
			t.Fatal(err)
		}
		got, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%dx%d: decode: %v", c.w, c.h, err)
		}
		if got.Bounds().Dx() != c.w || got.Bounds().Dy() != c.h {
			t.Fatalf("%dx%d: decoded %v", c.w, c.h, got.Bounds())
		}
		sb := src.Bounds()
		for y := range c.h {
			for x := range c.w {
				r1, g1, b1, a1 := src.At(sb.Min.X+x, sb.Min.Y+y).RGBA()
				r2, g2, b2, a2 := got.At(x, y).RGBA()
				// The decoder returns NRGBA for color type 6: compare after its premultiply.
				if a1 == 0xffff && (r1 != r2 || g1 != g2 || b1 != b2 || a2 != 0xffff) {
					t.Fatalf("%dx%d: pixel (%d,%d) differs", c.w, c.h, x, y)
				}
				if a1 != a2 {
					t.Fatalf("%dx%d: alpha (%d,%d) differs", c.w, c.h, x, y)
				}
			}
		}
		// Same filters and level as the stdlib: the size may differ only by block boundaries.
		var std bytes.Buffer
		if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&std, src); err != nil {
			t.Fatal(err)
		}
		if c.w*c.h > 10000 && float64(len(data)) > float64(std.Len())*1.05+256 {
			t.Errorf("%dx%d: %d bytes vs stdlib %d", c.w, c.h, len(data), std.Len())
		}
	}
}

func BenchmarkEncodePNG(b *testing.B) {
	src := pngCase(1280, 720, true, image.Point{})
	b.Run("parallel", func(b *testing.B) {
		for b.Loop() {
			if _, err := encodePNG(src); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("stdlib", func(b *testing.B) {
		for b.Loop() {
			var buf bytes.Buffer
			if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, src); err != nil {
				b.Fatal(err)
			}
		}
	})
}
