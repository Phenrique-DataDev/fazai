//go:build darwin && cgo

#import <ApplicationServices/ApplicationServices.h>
#import <Carbon/Carbon.h>
#import <Foundation/Foundation.h>
#include <pthread.h>
#include <unistd.h>
#include "input_darwin.h"

static int64_t event_tag;

void fz_input_set_tag(int64_t tag) { event_tag = tag; }

// One private source for the life of the process: the user's held modifiers don't leak into
// fazai's events, and fazai's don't mix with theirs. NULL if macOS won't make one.
static CGEventSourceRef event_source(void) {
	static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
	static CGEventSourceRef src;
	pthread_mutex_lock(&mu);
	if (!src && event_tag != 0) {
		src = CGEventSourceCreate(kCGEventSourceStatePrivate);
		if (src) {
			CGEventSourceSetUserData(src, event_tag);
			// macOS may drop the user's own events for a quarter of a second after a synthetic one.
			// Their hand must always win, and the takeover watcher must always see it.
			CGEventFilterMask all = kCGEventFilterMaskPermitLocalMouseEvents |
				kCGEventFilterMaskPermitLocalKeyboardEvents | kCGEventFilterMaskPermitSystemDefinedEvents;
			CGEventSourceSetLocalEventsFilterDuringSuppressionState(src, all, kCGEventSuppressionStateSuppressionInterval);
			CGEventSourceSetLocalEventsFilterDuringSuppressionState(src, all, kCGEventSuppressionStateRemoteMouseDrag);
			CGEventSourceSetLocalEventsSuppressionInterval(src, 0);
		}
	}
	CGEventSourceRef got = src;
	pthread_mutex_unlock(&mu);
	return got;
}

static CGEventRef build(CGEventSourceRef src, const fz_input_event *ev) {
	static const CGEventType buttons[3][2] = {
		{kCGEventLeftMouseUp, kCGEventLeftMouseDown},
		{kCGEventRightMouseUp, kCGEventRightMouseDown},
		{kCGEventOtherMouseUp, kCGEventOtherMouseDown},
	};
	CGEventRef e = NULL;
	CGPoint at = CGPointMake(ev->x, ev->y);
	switch (ev->kind) {
	case FZ_INPUT_MOVE:
		e = CGEventCreateMouseEvent(src, ev->down ? kCGEventLeftMouseDragged : kCGEventMouseMoved, at, kCGMouseButtonLeft);
		break;
	case FZ_INPUT_BUTTON:
		if (ev->button < 0 || ev->button > 2) return NULL;
		e = CGEventCreateMouseEvent(src, buttons[ev->button][ev->down], at, (CGMouseButton)ev->button);
		if (e) CGEventSetIntegerValueField(e, kCGMouseEventClickState, ev->clicks);
		break;
	case FZ_INPUT_WHEEL:
		e = CGEventCreateScrollWheelEvent2(src, kCGScrollEventUnitLine, 2, ev->dy, ev->dx, 0);
		if (e) CGEventSetLocation(e, at);
		break;
	case FZ_INPUT_KEY:
		e = CGEventCreateKeyboardEvent(src, ev->key, ev->down);
		break;
	case FZ_INPUT_TEXT:
		if (ev->text_len < 1 || ev->text_len > FZ_INPUT_TEXT_UNITS) return NULL;
		e = CGEventCreateKeyboardEvent(src, 0, ev->down);
		if (e) CGEventKeyboardSetUnicodeString(e, (UniCharCount)ev->text_len, ev->text);
		break;
	}
	if (!e) return NULL;
	// Exactly the modifiers asked for, with their left/right bits; what the key itself sets
	// (arrows and function keys count as Fn) stays.
	const CGEventFlags modifiers = kCGEventFlagMaskAlphaShift | kCGEventFlagMaskShift | kCGEventFlagMaskControl |
		kCGEventFlagMaskAlternate | kCGEventFlagMaskCommand | 0x207F;
	CGEventSetFlags(e, (CGEventGetFlags(e) & ~modifiers) | ev->flags);
	// An event the takeover watcher couldn't recognise must not go out.
	if (CGEventGetIntegerValueField(e, kCGEventSourceUserData) != event_tag ||
		CGEventGetIntegerValueField(e, kCGEventSourceUnixProcessID) != getpid()) {
		CFRelease(e);
		return NULL;
	}
	return e;
}

const char *fz_input_post(const fz_input_event *evs, int n, int *posted) {
	*posted = 0;
	@autoreleasepool {
		@try {
			CGEventSourceRef src = event_source();
			if (!src) return "macOS gave no event source";
			CFMutableArrayRef built = CFArrayCreateMutable(NULL, n, &kCFTypeArrayCallBacks);
			if (!built) return "out of memory";
			for (int i = 0; i < n; i++) {
				CGEventRef e = build(src, &evs[i]);
				if (!e) {
					CFRelease(built);
					return "macOS couldn't create an input event";
				}
				CFArrayAppendValue(built, e);
				CFRelease(e);
			}
			for (int i = 0; i < n; i++) {
				CGEventPost(kCGSessionEventTap, (CGEventRef)CFArrayGetValueAtIndex(built, i));
				(*posted)++;
			}
			CFRelease(built);
			return NULL;
		} @catch (id e) {
			return "macOS raised an exception while sending input";
		}
	}
}

const char *fz_input_build(const fz_input_event *ev, fz_input_built *out) {
	@autoreleasepool {
		@try {
			CGEventSourceRef src = event_source();
			CGEventRef e = src ? build(src, ev) : NULL;
			if (!e) return "macOS couldn't create an input event";
			CGPoint p = CGEventGetLocation(e);
			*out = (fz_input_built){
				.type = CGEventGetType(e),
				.pid = CGEventGetIntegerValueField(e, kCGEventSourceUnixProcessID),
				.tag = CGEventGetIntegerValueField(e, kCGEventSourceUserData),
				.x = p.x, .y = p.y,
				.button = CGEventGetIntegerValueField(e, kCGMouseEventButtonNumber),
				.clicks = CGEventGetIntegerValueField(e, kCGMouseEventClickState),
				.key = CGEventGetIntegerValueField(e, kCGKeyboardEventKeycode),
				.flags = CGEventGetFlags(e),
				.dy = CGEventGetIntegerValueField(e, kCGScrollWheelEventDeltaAxis1),
				.dx = CGEventGetIntegerValueField(e, kCGScrollWheelEventDeltaAxis2),
			};
			if (ev->kind == FZ_INPUT_TEXT) {
				UniCharCount len = 0;
				CGEventKeyboardGetUnicodeString(e, 64, &len, out->text);
				out->text_len = (int32_t)len;
			}
			CFRelease(e);
			return NULL;
		} @catch (id e) {
			return "macOS raised an exception while creating an event";
		}
	}
}

void fz_input_source(double *suppression, uint32_t *after_event, uint32_t *during_drag) {
	CGEventSourceRef src = event_source();
	*suppression = CGEventSourceGetLocalEventsSuppressionInterval(src);
	*after_event = CGEventSourceGetLocalEventsFilterDuringSuppressionState(src, kCGEventSuppressionStateSuppressionInterval);
	*during_drag = CGEventSourceGetLocalEventsFilterDuringSuppressionState(src, kCGEventSuppressionStateRemoteMouseDrag);
}

const char *fz_input_pointer(double *x, double *y) {
	@autoreleasepool {
		@try {
			CGEventRef e = CGEventCreate(NULL);
			if (!e) return "macOS didn't say where the pointer is";
			CGPoint p = CGEventGetLocation(e);
			CFRelease(e);
			*x = p.x;
			*y = p.y;
			return NULL;
		} @catch (id e) {
			return "macOS raised an exception while reading the pointer position";
		}
	}
}

const char *fz_input_displays(fz_input_rect *out, int *n) {
	@autoreleasepool {
		@try {
			CGDirectDisplayID ids[FZ_INPUT_MAX_DISPLAYS];
			uint32_t count = 0;
			*n = 0;
			if (CGGetActiveDisplayList(FZ_INPUT_MAX_DISPLAYS, ids, &count) != kCGErrorSuccess || count == 0) {
				return "macOS reports no active display";
			}
			for (uint32_t i = 0; i < count; i++) {
				CGRect r = CGDisplayBounds(ids[i]);
				out[i] = (fz_input_rect){r.origin.x, r.origin.y, r.size.width, r.size.height};
			}
			*n = (int)count;
			return NULL;
		} @catch (id e) {
			return "macOS raised an exception while listing the displays";
		}
	}
}

// The layout's 'uchr' data. Main thread only.
static NSData *layout_data(NSString *ident) {
	TISInputSourceRef src = NULL;
	if (!ident) {
		src = TISCopyCurrentKeyboardLayoutInputSource();
	} else {
		NSArray *found = CFBridgingRelease(TISCreateInputSourceList(
			(__bridge CFDictionaryRef)@{(__bridge NSString *)kTISPropertyInputSourceID: ident}, true));
		if (found.count > 0) src = (TISInputSourceRef)CFBridgingRetain(found[0]);
	}
	if (!src) return nil;
	CFDataRef d = TISGetInputSourceProperty(src, kTISPropertyUnicodeKeyLayoutData);
	NSData *data = d ? [NSData dataWithData:(__bridge NSData *)d] : nil;
	CFRelease(src);
	return data;
}

const char *fz_input_layout(const char *layout_id, uint16_t *out) {
	@autoreleasepool {
		@try {
			NSString *ident = layout_id ? @(layout_id) : nil;
			__block NSData *data = nil;
			if (NSThread.isMainThread) {
				data = layout_data(ident);
			} else {
				dispatch_semaphore_t done = dispatch_semaphore_create(0);
				dispatch_async(dispatch_get_main_queue(), ^{
					@try {
						data = layout_data(ident);
					} @catch (id e) {
					}
					dispatch_semaphore_signal(done);
				});
				if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC)) != 0) {
					return "couldn't read the keyboard layout: the main thread is busy";
				}
			}
			if (!data) return "couldn't read the keyboard layout";
			CGEventSourceRef src = event_source();
			if (!src) return "macOS gave no event source";
			const UCKeyboardLayout *layout = data.bytes;
			// The type the events will carry, so both agree on where a key is.
			UInt32 keyboard = CGEventSourceGetKeyboardType(src);
			const UInt32 layers[2] = {0, cmdKey >> 8};
			const UInt32 extras[4] = {0, shiftKey >> 8, optionKey >> 8, (shiftKey | optionKey) >> 8};
			for (int l = 0; l < 2; l++) {
				for (int x = 0; x < 4; x++) {
					for (int code = 0; code < FZ_INPUT_KEY_CODES; code++) {
						UInt32 dead = 0;
						UniCharCount len = 0;
						UniChar units[8];
						OSStatus st = UCKeyTranslate(layout, (UInt16)code, kUCKeyActionDown, layers[l] | extras[x],
							keyboard, 0, &dead, 8, &len, units);
						*out++ = st == noErr && len == 1 && dead == 0 ? units[0] : 0;
					}
				}
			}
			return NULL;
		} @catch (id e) {
			return "macOS raised an exception while reading the keyboard layout";
		}
	}
}
