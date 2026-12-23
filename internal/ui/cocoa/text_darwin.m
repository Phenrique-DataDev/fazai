//go:build darwin && cgo

#import <CoreText/CoreText.h>
#include "native.h"
#include "text.h"

char *fz_ui_text_font_new(double size, double weight, int mono, int italic, int digits, void **font, double *ascent,
		       double *descent) {
	FZ_UI_TRY
		NSFont *f = mono     ? [NSFont monospacedSystemFontOfSize:size weight:weight]
			    : digits ? [NSFont monospacedDigitSystemFontOfSize:size weight:weight]
				     : [NSFont systemFontOfSize:size weight:weight];
		if (f && italic) {
			NSFontDescriptor *d = f.fontDescriptor;
			d = [d fontDescriptorWithSymbolicTraits:d.symbolicTraits | NSFontDescriptorTraitItalic];
			// A face without italics stays upright: other text beats no text.
			f = [NSFont fontWithDescriptor:d size:size] ?: f;
		}
		if (!f) return fz_ui_error(@"no system font");
		CTFontRef ct = (__bridge CTFontRef)f;
		*ascent = CTFontGetAscent(ct);
		*descent = CTFontGetDescent(ct);
		*font = (void *)CFBridgingRetain(f);
	FZ_UI_CATCH
}

void fz_ui_text_font_free(void *font) {
	if (font) CFRelease(font);
}

// Returns a retained line, or NULL for text that is not UTF-8.
static CTLineRef fz_ui_line(void *font, const char *s, size_t n) {
	CFStringRef str = CFStringCreateWithBytes(NULL, (const UInt8 *)s, (CFIndex)n, kCFStringEncodingUTF8, false);
	if (!str) return NULL;
	const void *keys[] = {kCTFontAttributeName, kCTForegroundColorFromContextAttributeName};
	const void *values[] = {font, kCFBooleanTrue};
	CFDictionaryRef attrs = CFDictionaryCreate(NULL, keys, values, 2, &kCFTypeDictionaryKeyCallBacks,
						   &kCFTypeDictionaryValueCallBacks);
	CFAttributedStringRef as = CFAttributedStringCreate(NULL, str, attrs);
	CTLineRef line = CTLineCreateWithAttributedString(as);
	CFRelease(as);
	CFRelease(attrs);
	CFRelease(str);
	return line;
}

char *fz_ui_text_width(void *font, const char *s, size_t n, double *width) {
	FZ_UI_TRY
		CTLineRef line = fz_ui_line(font, s, n);
		if (!line) return fz_ui_error(@"text is not UTF-8");
		*width = CTLineGetTypographicBounds(line, NULL, NULL, NULL);
		CFRelease(line);
	FZ_UI_CATCH
}

char *fz_ui_text_draw(void *font, const char *s, size_t n, uint8_t *gray, size_t w, size_t h, double scale,
		   double baseline) {
	FZ_UI_TRY
		CTLineRef line = fz_ui_line(font, s, n);
		if (!line) return fz_ui_error(@"text is not UTF-8");
		CGColorSpaceRef space = CGColorSpaceCreateDeviceGray();
		CGContextRef c = CGBitmapContextCreate(gray, w, h, 8, w, space, (CGBitmapInfo)kCGImageAlphaNone);
		CGColorSpaceRelease(space);
		if (!c) {
			CFRelease(line);
			return fz_ui_error(@"no bitmap for text");
		}
		// White on black in one gray channel is the glyphs' coverage. Smoothing would thicken it
		// for a background it does not know.
		CGContextSetAllowsFontSmoothing(c, false);
		CGContextSetShouldSmoothFonts(c, false);
		CGContextSetShouldAntialias(c, true);
		CGContextSetAllowsFontSubpixelPositioning(c, true);
		CGContextSetShouldSubpixelPositionFonts(c, true);
		CGContextSetGrayFillColor(c, 1, 1);
		CGContextScaleCTM(c, scale, scale);
		CGContextSetTextMatrix(c, CGAffineTransformIdentity);
		CGContextSetTextPosition(c, 0, baseline / scale);
		CTLineDraw(line, c);
		CGContextFlush(c);
		CGContextRelease(c);
		CFRelease(line);
	FZ_UI_CATCH
}

static const CGBitmapInfo fz_ui_bgra = (CGBitmapInfo)kCGImageAlphaPremultipliedFirst | kCGBitmapByteOrder32Little;

char *fz_ui_image_new(const uint8_t *bgra, size_t w, size_t h, void **image) {
	FZ_UI_TRY
		CFDataRef data = CFDataCreate(NULL, bgra, (CFIndex)(w * h * 4));
		CGDataProviderRef from = data ? CGDataProviderCreateWithCFData(data) : NULL;
		CGColorSpaceRef space = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
		CGImageRef img = from ? CGImageCreate(w, h, 8, 32, w * 4, space, fz_ui_bgra, from, NULL, false,
						      kCGRenderingIntentDefault)
				      : NULL;
		CGColorSpaceRelease(space);
		if (from) CGDataProviderRelease(from);
		if (data) CFRelease(data);
		if (!img) return fz_ui_error(@"no image");
		*image = img;
	FZ_UI_CATCH
}

void fz_ui_image_free(void *image) {
	if (image) CGImageRelease((CGImageRef)image);
}

char *fz_ui_image_read(void *image, uint8_t *bgra, size_t w, size_t h) {
	FZ_UI_TRY
		CGColorSpaceRef space = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
		CGContextRef c = CGBitmapContextCreate(bgra, w, h, 8, w * 4, space, fz_ui_bgra);
		CGColorSpaceRelease(space);
		if (!c) return fz_ui_error(@"no bitmap to read an image into");
		CGContextSetBlendMode(c, kCGBlendModeCopy);
		CGContextDrawImage(c, CGRectMake(0, 0, (CGFloat)w, (CGFloat)h), (CGImageRef)image);
		CGContextFlush(c);
		CGContextRelease(c);
	FZ_UI_CATCH
}
