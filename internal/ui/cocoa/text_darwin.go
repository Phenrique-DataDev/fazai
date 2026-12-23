//go:build darwin && cgo

package cocoa

/*
#cgo CFLAGS: -x objective-c -fobjc-arc -mmacosx-version-min=14.0 -Wall -Wextra -Wno-unused-parameter -Werror=unguarded-availability-new
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework AppKit -framework CoreText -framework CoreGraphics -framework QuartzCore -framework Carbon
#include <stdlib.h>
#include "text.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"unsafe"
)

// failure turns a native message into an error and frees it.
func failure(what string, msg *C.char) error {
	if msg == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(msg))
	return fmt.Errorf("cocoa: %s: %s", what, C.GoString(msg))
}

// text is s's bytes for the length of one call.
func text(s string) (*C.char, C.size_t) {
	return (*C.char)(unsafe.Pointer(unsafe.StringData(s))), C.size_t(len(s))
}

func flag(on bool) C.int {
	if on {
		return 1
	}
	return 0
}

// Font is one system font. It is safe from any goroutine until Close.
type Font struct {
	ref             unsafe.Pointer
	ascent, descent float64
}

var errFontClosed = errors.New("cocoa: font is closed")

// NewFont makes a font; Close frees it.
func NewFont(s FontSpec) (*Font, error) {
	if !(s.Size > 0) || math.IsInf(s.Size, 0) {
		return nil, fmt.Errorf("cocoa: font size %v", s.Size)
	}
	f := &Font{}
	var up, down C.double
	msg := C.fz_ui_text_font_new(C.double(s.Size), C.double(nativeWeight(s.Weight)), flag(s.Mono), flag(s.Italic), flag(s.Digits), &f.ref, &up, &down)
	if err := failure("make a font", msg); err != nil {
		return nil, err
	}
	f.ascent, f.descent = float64(up), float64(down)
	return f, nil
}

// Close frees the font. Later calls do nothing.
func (f *Font) Close() {
	if f.ref != nil {
		C.fz_ui_text_font_free(f.ref)
		f.ref = nil
	}
}

// Width is s's advance on one line, in points, trailing spaces included.
func (f *Font) Width(s string) (float64, error) {
	if f.ref == nil {
		return 0, errFontClosed
	}
	if s == "" {
		return 0, nil
	}
	p, n := text(s)
	var w C.double
	msg := C.fz_ui_text_width(f.ref, p, n, &w)
	runtime.KeepAlive(s)
	if err := failure("measure text", msg); err != nil {
		return 0, err
	}
	return float64(w), nil
}

// Draw renders s into gray, w×h bytes of coverage the caller cleared, at scale device pixels a
// point: left-aligned at x = 0, vertically centred and clipped.
func (f *Font) Draw(gray []byte, w, h int, scale float64, s string) error {
	if f.ref == nil {
		return errFontClosed
	}
	if w <= 0 || h <= 0 || h > len(gray)/w || !(scale > 0) || math.IsInf(scale, 0) {
		return fmt.Errorf("cocoa: %d bytes for %d×%d text at %v", len(gray), w, h, scale)
	}
	if s == "" {
		return nil
	}
	// Whole device pixels, so a line stays sharp wherever its box is.
	top := math.Round((float64(h) - (f.ascent+f.descent)*scale) / 2)
	baseline := float64(h) - top - math.Round(f.ascent*scale)
	p, n := text(s)
	msg := C.fz_ui_text_draw(f.ref, p, n, (*C.uint8_t)(unsafe.Pointer(&gray[0])), C.size_t(w), C.size_t(h), C.double(scale), C.double(baseline))
	runtime.KeepAlive(s)
	runtime.KeepAlive(gray)
	return failure("draw text", msg)
}

// Image is an immutable copy of premultiplied BGRA pixels, as a panel or the menu bar shows them.
type Image struct {
	ref  unsafe.Pointer
	w, h int
}

// NewImage copies w×h pixels, rows top down; Close frees them.
func NewImage(bgra []byte, w, h int) (*Image, error) {
	if w <= 0 || h <= 0 || h > len(bgra)/4/w {
		return nil, fmt.Errorf("cocoa: %d bytes for a %d×%d image", len(bgra), w, h)
	}
	img := &Image{w: w, h: h}
	msg := C.fz_ui_image_new((*C.uint8_t)(unsafe.Pointer(&bgra[0])), C.size_t(w), C.size_t(h), &img.ref)
	runtime.KeepAlive(bgra)
	if err := failure("make an image", msg); err != nil {
		return nil, err
	}
	return img, nil
}

// Close frees the image; whatever shows it keeps its own reference. Later calls do nothing.
func (i *Image) Close() {
	if i.ref != nil {
		C.fz_ui_image_free(i.ref)
		i.ref = nil
	}
}

// Pixels draws the image into memory and returns its premultiplied BGRA rows.
func (i *Image) Pixels() ([]byte, error) {
	if i.ref == nil {
		return nil, errors.New("cocoa: image is closed")
	}
	out := make([]byte, i.w*i.h*4)
	msg := C.fz_ui_image_read(i.ref, (*C.uint8_t)(unsafe.Pointer(&out[0])), C.size_t(i.w), C.size_t(i.h))
	runtime.KeepAlive(out)
	if err := failure("read an image", msg); err != nil {
		return nil, err
	}
	return out, nil
}
