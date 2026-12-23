//go:build darwin && cgo

#import <CoreGraphics/CoreGraphics.h>
#import <CoreVideo/CoreVideo.h>
#import <Foundation/Foundation.h>
#import <ScreenCaptureKit/ScreenCaptureKit.h>
#include <math.h>
#include <string.h>
#include <unistd.h>
#include "desktop_darwin.h"
#include "_cgo_export.h"

static void fail(uint64_t token, int kind, NSString *why) {
	fzDesktopCaptured(token, 0, kind, (char *)(why.UTF8String ?: "unknown error"));
}

static void fail_with(uint64_t token, NSError *e) {
	bool denied = [e.domain isEqualToString:SCStreamErrorDomain] && e.code == SCStreamErrorUserDeclined;
	fail(token, denied ? FZ_CAPTURE_DENIED : FZ_CAPTURE_FAILED,
		[NSString stringWithFormat:@"%@ (%@ %ld)", e.localizedDescription, e.domain, (long)e.code]);
}

static bool same_place(CGRect a, CGRect b) {
	return fabs(a.origin.x - b.origin.x) <= 1 && fabs(a.origin.y - b.origin.y) <= 1 &&
		fabs(a.size.width - b.size.width) <= 1 && fabs(a.size.height - b.size.height) <= 1;
}

void fz_desktop_capture(uint64_t token, uint32_t display, double x, double y, double w, double h,
	int pixel_w, int pixel_h) {
	CGRect place = CGRectMake(x, y, w, h);
	pid_t self = getpid();
	@autoreleasepool {
		@try {
			[SCShareableContent getShareableContentExcludingDesktopWindows:NO onScreenWindowsOnly:YES
				completionHandler:^(SCShareableContent *content, NSError *error) {
				@autoreleasepool {
					@try {
						if (!content) return fail_with(token, error);
						// The place has to agree as well: a display that moved would be reported with
						// the wrong coordinates. In a mirror set another member may stand for this one.
						SCDisplay *found = nil;
						for (SCDisplay *d in content.displays)
							if (same_place(d.frame, place) && (!found || d.displayID == display)) found = d;
						if (!found) return fail(token, FZ_CAPTURE_NO_DISPLAY, @"no display there");
						NSMutableArray *own = [NSMutableArray new];
						for (SCRunningApplication *a in content.applications)
							if (a.processID == self) [own addObject:a];
						SCContentFilter *filter = [[SCContentFilter alloc] initWithDisplay:found
							excludingApplications:own exceptingWindows:@[]];
						SCStreamConfiguration *cfg = [SCStreamConfiguration new];
						cfg.width = (size_t)pixel_w;
						cfg.height = (size_t)pixel_h;
						cfg.scalesToFit = YES;
						cfg.preservesAspectRatio = NO; // never a border, which would shift every click
						cfg.captureResolution = SCCaptureResolutionBest;
						cfg.showsCursor = NO;
						cfg.pixelFormat = kCVPixelFormatType_32BGRA;
						cfg.colorSpaceName = kCGColorSpaceSRGB;
						[SCScreenshotManager captureImageWithFilter:filter configuration:cfg
							completionHandler:^(CGImageRef image, NSError *err) {
							if (!image) {
								@autoreleasepool { fail_with(token, err); }
								return;
							}
							fzDesktopCaptured(token, (uintptr_t)(void *)CGImageRetain(image), 0, NULL);
						}];
					} @catch (NSException *e) {
						fail(token, FZ_CAPTURE_FAILED, [e description]);
					}
				}
			}];
		} @catch (NSException *e) {
			fail(token, FZ_CAPTURE_FAILED, [e description]);
		}
	}
}

int fz_desktop_image_draw(uintptr_t image, uint8_t *pix, int w, int h, int stride) {
	CGImageRef img = (CGImageRef)(void *)image;
	if (!img || w <= 0 || h <= 0 || CGImageGetWidth(img) != (size_t)w || CGImageGetHeight(img) != (size_t)h) return 1;
	CGColorSpaceRef rgb = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
	CGContextRef ctx = rgb ? CGBitmapContextCreate(pix, (size_t)w, (size_t)h, 8, (size_t)stride, rgb,
		(CGBitmapInfo)kCGImageAlphaPremultipliedLast | kCGBitmapByteOrder32Big) : NULL;
	CGColorSpaceRelease(rgb);
	if (!ctx) return 2;
	CGContextSetBlendMode(ctx, kCGBlendModeCopy);
	CGContextSetInterpolationQuality(ctx, kCGInterpolationNone);
	CGContextDrawImage(ctx, CGRectMake(0, 0, w, h), img);
	CGContextRelease(ctx);
	for (int y = 0; y < h; y++) {
		uint8_t *row = pix + (size_t)y * (size_t)stride;
		for (int x = 0; x < w; x++) row[4 * x + 3] = 0xff;
	}
	return 0;
}

void fz_desktop_image_release(uintptr_t image) { CGImageRelease((CGImageRef)(void *)image); }
