//go:build fazbench

package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
)

// FazbenchPipeline is a deterministic workload for profiling the screenshot pipeline (scale to
// maxImageEdge, then PNG BestSpeed) on the capture sizes fazai sees: 1080p, 1440p and 4K. It
// prints one digest of every encoded image so a faster pipeline can be checked byte for byte.
// Build with -tags fazbench (go run -tags fazbench ./internal/tools/fazbench); it is not part of
// the normal build.
func FazbenchPipeline() (string, error) {
	h := sha256.New()
	for _, sz := range [][2]int{{1920, 1080}, {2560, 1440}, {3840, 2160}} {
		src := syntheticDesktop(sz[0], sz[1])
		for i := 0; i < 6; i++ {
			img, err := scaleDown(context.Background(), src, maxImageEdge)
			if err != nil {
				return "", err
			}
			var buf bytes.Buffer
			if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, img); err != nil {
				return "", err
			}
			h.Write(buf.Bytes())
		}
	}
	return fmt.Sprintf("pipeline %x", h.Sum(nil)), nil
}

// syntheticDesktop draws flat panels, text-like stripes and a gradient: the mix of large uniform
// areas and sharp detail a real desktop has, which is what PNG and the area filter react to.
func syntheticDesktop(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := img.PixOffset(x, y)
			r, g, b := uint8(30), uint8(32), uint8(36) // dark background
			switch {
			case y < 40: // top bar
				r, g, b = 50, 52, 58
			case x > w/8 && x < w/2 && y > h/6 && y < h*5/6: // a window with text rows
				r, g, b = 245, 245, 245
				if (y/9)%3 == 0 && (x*7+y*3)%11 < 6 {
					r, g, b = 20, 20, 20
				}
			case x >= w/2: // gradient wallpaper
				r, g, b = uint8(x*255/w), uint8(y*255/h), uint8((x+y)*127/(w+h))
			}
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, b, 255
		}
	}
	return img
}
