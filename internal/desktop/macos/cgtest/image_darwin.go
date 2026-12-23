//go:build darwin && cgo

// Package cgtest makes images in memory for the tests of the capture code. Test files can't use
// cgo themselves. It never touches the screen.
package cgtest

/*
#cgo CFLAGS: -mmacosx-version-min=14.0
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework CoreGraphics -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>

static uintptr_t image(const uint8_t *bgra, int w, int h, int stride) {
	CFDataRef data = CFDataCreate(NULL, bgra, (CFIndex)stride * h);
	CGDataProviderRef p = CGDataProviderCreateWithCFData(data);
	CGColorSpaceRef rgb = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
	CGImageRef img = CGImageCreate(w, h, 8, 32, stride, rgb,
		(CGBitmapInfo)kCGImageAlphaPremultipliedFirst | kCGBitmapByteOrder32Little, p, NULL, false, kCGRenderingIntentDefault);
	CGColorSpaceRelease(rgb);
	CGDataProviderRelease(p);
	CFRelease(data);
	return (uintptr_t)(void *)img;
}
*/
import "C"

// BGRA returns an owned CGImage in the format ScreenCaptureKit delivers: 32-bit BGRA rows of stride
// bytes, top first.
func BGRA(pix []byte, w, h, stride int) uintptr {
	if w <= 0 || h <= 0 || stride < 4*w || len(pix) < stride*h {
		panic("cgtest: bad image")
	}
	return uintptr(C.image((*C.uint8_t)(&pix[0]), C.int(w), C.int(h), C.int(stride)))
}
