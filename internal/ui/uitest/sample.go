//go:build !windows

package uitest

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
)

// Sampler reads pixels from one full-size capture. Coordinates are device
// pixels: on a scale-2 output a logical point (x, y) is pixel (2x, 2y).
type Sampler struct {
	name string
	img  *image.RGBA
}

// LoadPNG decodes a PNG capture (grim output). It fails when the file is
// absent or not a decodable PNG.
func LoadPNG(path string) (*Sampler, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("load capture: %w", err)
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("load capture %s: %w", path, err)
	}
	b := src.Bounds()
	img := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(img, img.Bounds(), src, b.Min, draw.Src)
	// A translucent pixel would have been composited over black and report a
	// bogus contrast, so captures must be fully opaque (grim's are).
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0xff {
			return nil, fmt.Errorf("load capture %s: non-opaque pixel data", path)
		}
	}
	return &Sampler{name: path, img: img}, nil
}

// Size returns the capture's pixel dimensions.
func (s *Sampler) Size() image.Point { return s.img.Bounds().Size() }

// At returns the color of one pixel. Out-of-bounds points are an error so a
// mistyped location can never pass as data.
func (s *Sampler) At(p image.Point) (color.NRGBA, error) {
	if !p.In(s.img.Bounds()) {
		return color.NRGBA{}, fmt.Errorf("%s: point %v outside %v", s.name, p, s.img.Bounds())
	}
	c := s.img.RGBAAt(p.X, p.Y)
	return color.NRGBA{R: c.R, G: c.G, B: c.B, A: c.A}, nil
}

// Average returns the mean color over r, for sampling a fill across an
// anti-aliased or shadowed patch. The rectangle must be nonempty and inside
// the capture.
func (s *Sampler) Average(r image.Rectangle) (color.NRGBA, error) {
	if r.Empty() || !r.In(s.img.Bounds()) {
		return color.NRGBA{}, fmt.Errorf("%s: rectangle %v not inside %v", s.name, r, s.img.Bounds())
	}
	var rr, gg, bb uint64
	n := uint64(r.Dx() * r.Dy())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := s.img.RGBAAt(x, y)
			rr += uint64(c.R)
			gg += uint64(c.G)
			bb += uint64(c.B)
		}
	}
	return color.NRGBA{R: uint8(rr / n), G: uint8(gg / n), B: uint8(bb / n), A: 0xff}, nil
}

// Contrast returns the WCAG contrast ratio between the pixels at a and b.
func (s *Sampler) Contrast(a, b image.Point) (float64, error) {
	ca, err := s.At(a)
	if err != nil {
		return 0, err
	}
	cb, err := s.At(b)
	if err != nil {
		return 0, err
	}
	return ContrastRatio(ca, cb), nil
}

// RequireContrast fails when the two pixels contrast less than min.
func (s *Sampler) RequireContrast(what string, fg, bg image.Point, min float64) error {
	r, err := s.Contrast(fg, bg)
	if err != nil {
		return err
	}
	if r < min {
		return fmt.Errorf("%s: contrast %.2f:1 below %.1f:1 in %s (%v vs %v)", what, r, min, s.name, fg, bg)
	}
	return nil
}

// ContrastRatio is the WCAG contrast ratio (1–21) between two opaque colors.
func ContrastRatio(a, b color.NRGBA) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// luminance is the WCAG relative luminance of an sRGB channel triplet.
func luminance(c color.NRGBA) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}
