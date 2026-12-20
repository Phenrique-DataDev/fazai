package tools

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/adler32"
	"hash/crc32"
	"image"
	"sync"
)

// encodePNG writes img as an 8-bit PNG (RGB when every pixel is opaque, else RGBA) with the same
// per-row adaptive filter and deflate level as image/png at BestSpeed, but filters and compresses
// bands of rows in parallel. Profiling showed the single-threaded stdlib encoder was about 80% of
// a screenshot's wall time once scaling went parallel.
//
// Each band is deflated on its own and ended with a sync flush (the last one with the final
// block), so the bands concatenate into one valid zlib stream; the Adler-32 checksums of the bands
// are combined. Row filters depend only on the raw previous row, which every band can read from
// img, so the filtered bytes are exactly the stdlib's; only deflate block boundaries differ. The
// decoded pixels are identical.
func encodePNG(img *image.RGBA) ([]byte, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	opaque := img.Opaque()
	bpp := 4
	if opaque {
		bpp = 3
	}
	rowLen := 1 + w*bpp

	// The band count does not depend on the CPU count, so the bytes are the same on every machine.
	bands := min(maxScaleWorkers, max(1, h/minPNGBandRows))
	type band struct {
		buf   bytes.Buffer
		adler uint32
		n     int64
		err   error
	}
	out := make([]band, bands)
	var wg sync.WaitGroup
	for i := range bands {
		y0, y1 := h*i/bands, h*(i+1)/bands
		wg.Go(func() {
			bd := &out[i]
			zw, err := flate.NewWriter(&bd.buf, flate.BestSpeed)
			if err != nil {
				bd.err = err
				return
			}
			var cr [nPNGFilter][]byte
			for f := range cr {
				cr[f] = make([]byte, rowLen)
				cr[f][0] = byte(f)
			}
			pr := make([]byte, rowLen)
			if y0 > 0 {
				rawRow(pr, img, y0-1, bpp)
			}
			sum := adler32.New()
			for y := y0; y < y1; y++ {
				rawRow(cr[0], img, y, bpp)
				f := pngFilter(&cr, pr, bpp)
				if _, err := zw.Write(cr[f]); err != nil {
					bd.err = err
					return
				}
				sum.Write(cr[f])
				pr, cr[0] = cr[0], pr
				cr[0][0] = 0
			}
			if i == bands-1 {
				bd.err = zw.Close()
			} else {
				bd.err = zw.Flush()
			}
			bd.adler, bd.n = sum.Sum32(), int64(y1-y0)*int64(rowLen)
		})
	}
	wg.Wait()

	var z bytes.Buffer
	z.Write([]byte{0x78, 0x01}) // zlib header: deflate, 32K window, fastest level
	var adler uint32 = 1
	for i := range out {
		if out[i].err != nil {
			return nil, out[i].err
		}
		z.Write(out[i].buf.Bytes())
		adler = adler32Combine(adler, out[i].adler, out[i].n)
	}
	z.Write(binary.BigEndian.AppendUint32(nil, adler))

	var png bytes.Buffer
	png.Grow(z.Len() + 64)
	png.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	if opaque {
		ihdr[9] = 2 // RGB
	}
	writeChunk(&png, "IHDR", ihdr)
	writeChunk(&png, "IDAT", z.Bytes())
	writeChunk(&png, "IEND", nil)
	return png.Bytes(), nil
}

// minPNGBandRows keeps bands large enough that deflate still finds matches across rows and the
// per-band flush overhead stays negligible.
const minPNGBandRows = 32

func writeChunk(buf *bytes.Buffer, typ string, data []byte) {
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(len(data)))
	copy(hdr[4:], typ)
	buf.Write(hdr[:])
	buf.Write(data)
	crc := crc32.NewIEEE()
	crc.Write(hdr[4:])
	crc.Write(data)
	buf.Write(binary.BigEndian.AppendUint32(nil, crc.Sum32()))
}

// rawRow writes row y of img into dst[1:] as RGB or RGBA bytes (dst[0] is the filter byte).
func rawRow(dst []byte, img *image.RGBA, y, bpp int) {
	b := img.Bounds()
	src := img.Pix[img.PixOffset(b.Min.X, b.Min.Y+y):][:b.Dx()*4]
	if bpp == 4 {
		copy(dst[1:], src)
		return
	}
	d := dst[1:]
	for i, j := 0, 0; i < len(src); i, j = i+4, j+3 {
		d[j], d[j+1], d[j+2] = src[i], src[i+1], src[i+2]
	}
}

// adler32Combine returns the Adler-32 of A||B from adler(A), adler(B) and len(B), as zlib's
// adler32_combine does.
func adler32Combine(a1, a2 uint32, len2 int64) uint32 {
	const base = 65521
	rem := uint32(len2 % base)
	sum1 := a1 & 0xffff
	sum2 := (rem * sum1) % base
	sum1 += (a2 & 0xffff) + base - 1
	sum2 += (a1 >> 16) + (a2 >> 16) + base - rem
	if sum1 >= base {
		sum1 -= base
	}
	if sum1 >= base {
		sum1 -= base
	}
	if sum2 >= base<<1 {
		sum2 -= base << 1
	}
	if sum2 >= base {
		sum2 -= base
	}
	return sum2<<16 | sum1
}

const (
	pngFtNone = iota
	pngFtSub
	pngFtUp
	pngFtAverage
	pngFtPaeth
	nPNGFilter
)

// pngFilter is image/png's row filter heuristic (BSD-licensed, Go Authors): try Up, Paeth, None,
// Sub and Average in that order and keep the one with the smallest sum of absolute differences,
// abandoning a candidate as soon as it cannot win. It must stay identical to the stdlib's so the
// filtered stream, and so the compressed size, match.
func pngFilter(cr *[nPNGFilter][]byte, pr []byte, bpp int) int {
	cdat0 := cr[0][1:]
	cdat1 := cr[1][1:]
	cdat2 := cr[2][1:]
	cdat3 := cr[3][1:]
	cdat4 := cr[4][1:]
	pdat := pr[1:]
	n := len(cdat0)

	sum := 0
	for i := 0; i < n; i++ {
		cdat2[i] = cdat0[i] - pdat[i]
		sum += abs8(cdat2[i])
	}
	best := sum
	filter := pngFtUp

	sum = 0
	for i := 0; i < bpp; i++ {
		cdat4[i] = cdat0[i] - pdat[i]
		sum += abs8(cdat4[i])
	}
	for i := bpp; i < n; i++ {
		cdat4[i] = cdat0[i] - paeth(cdat0[i-bpp], pdat[i], pdat[i-bpp])
		sum += abs8(cdat4[i])
		if sum >= best {
			break
		}
	}
	if sum < best {
		best = sum
		filter = pngFtPaeth
	}

	sum = 0
	for i := 0; i < n; i++ {
		sum += abs8(cdat0[i])
		if sum >= best {
			break
		}
	}
	if sum < best {
		best = sum
		filter = pngFtNone
	}

	sum = 0
	for i := 0; i < bpp; i++ {
		cdat1[i] = cdat0[i]
		sum += abs8(cdat1[i])
	}
	for i := bpp; i < n; i++ {
		cdat1[i] = cdat0[i] - cdat0[i-bpp]
		sum += abs8(cdat1[i])
		if sum >= best {
			break
		}
	}
	if sum < best {
		best = sum
		filter = pngFtSub
	}

	sum = 0
	for i := 0; i < bpp; i++ {
		cdat3[i] = cdat0[i] - pdat[i]/2
		sum += abs8(cdat3[i])
	}
	for i := bpp; i < n; i++ {
		cdat3[i] = cdat0[i] - uint8((int(cdat0[i-bpp])+int(pdat[i]))/2)
		sum += abs8(cdat3[i])
		if sum >= best {
			break
		}
	}
	if sum < best {
		filter = pngFtAverage
	}
	return filter
}

// abs8 is the absolute value of a filtered byte read as a signed delta.
func abs8(d uint8) int {
	if d < 128 {
		return int(d)
	}
	return 256 - int(d)
}

// paeth is the PNG Paeth predictor.
func paeth(a, b, c uint8) uint8 {
	pc := int(c)
	pa := int(b) - pc
	pb := int(a) - pc
	pc = abs(pa + pb)
	pa = abs(pa)
	pb = abs(pb)
	if pa <= pb && pa <= pc {
		return a
	} else if pb <= pc {
		return b
	}
	return c
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
