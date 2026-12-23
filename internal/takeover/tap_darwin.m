//go:build darwin && cgo

#import <ApplicationServices/ApplicationServices.h>
#import <Foundation/Foundation.h>
#include <pthread.h>
#include <stdlib.h>
#include <unistd.h>
#include "tap_darwin.h"
#include "_cgo_export.h"

// The subtype of a system-defined event. CGEventTypes.h doesn't name the field; NSEvent's subtype
// comes out of it.
#define FZ_TAKEOVER_SUBTYPE ((CGEventField)99)

typedef struct {
	uintptr_t h;
	uint64_t mask;
	double poll;
	CFMachPortRef port;
} fz_tap;

// Turns the tap back on and tells the watcher, which reports that input may have been missed.
static void revive(fz_tap *t) {
	bool back = false;
	if (CFMachPortIsValid(t->port)) {
		CGEventTapEnable(t->port, true);
		back = CGEventTapIsEnabled(t->port);
	}
	fzTakeoverDisabled(t->h, back);
}

// The thread's own pool is only drained when the watch ends, so each callback has one.
static CGEventRef on_event(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *info) {
	@autoreleasepool {
		fz_tap *t = info;
		if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
			revive(t);
			return event;
		}
		fz_takeover_event e = {
			.type = type,
			.pid = CGEventGetIntegerValueField(event, kCGEventSourceUnixProcessID),
			.tag = CGEventGetIntegerValueField(event, kCGEventSourceUserData),
			.flags = CGEventGetFlags(event),
		};
		if (type == kCGEventKeyDown || type == kCGEventFlagsChanged) {
			e.key = CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode);
			e.repeat = CGEventGetIntegerValueField(event, kCGKeyboardEventAutorepeat) != 0;
		} else if (type == 14 /* NX_SYSDEFINED */) {
			e.subtype = CGEventGetIntegerValueField(event, FZ_TAKEOVER_SUBTYPE);
		}
		fzTakeoverEvent(t->h, e);
		return event;
	}
}

static void on_turn(CFRunLoopTimerRef timer, void *info) {
	@autoreleasepool {
		fz_tap *t = info;
		if (!CFMachPortIsValid(t->port) || !CGEventTapIsEnabled(t->port)) revive(t);
		if (!fzTakeoverTurn(t->h)) CFRunLoopStop(CFRunLoopGetCurrent());
	}
}

// The events macOS really lets this process's tap see; 0 when the tap isn't listed.
static uint64_t granted_mask(void) {
	uint32_t n = 0;
	if (CGGetEventTapList(0, NULL, &n) != kCGErrorSuccess || n == 0) return 0;
	n += 8; // room for taps added in between
	CGEventTapInformation *taps = calloc(n, sizeof *taps);
	if (!taps) return 0;
	uint64_t mask = 0;
	uint32_t got = 0;
	if (CGGetEventTapList(n, taps, &got) == kCGErrorSuccess) {
		for (uint32_t i = 0; i < got && i < n; i++) {
			if (taps[i].tappingProcess == getpid() && taps[i].processBeingTapped == 0 &&
				taps[i].tapPoint == kCGSessionEventTap && taps[i].options == kCGEventTapOptionListenOnly &&
				taps[i].enabled) mask = taps[i].eventsOfInterest;
		}
	}
	free(taps);
	return mask;
}

static void watch(fz_tap *t) {
	// Listen-only: the user's input is never delayed or changed.
	t->port = CGEventTapCreate(kCGSessionEventTap, kCGHeadInsertEventTap, kCGEventTapOptionListenOnly,
		t->mask, on_event, t);
	if (!t->port) {
		fzTakeoverOpened(t->h, 0, "macOS refused the keyboard and mouse watch");
		return;
	}
	CFRunLoopSourceRef src = CFMachPortCreateRunLoopSource(NULL, t->port, 0);
	CFRunLoopTimerContext ctx = {.info = t};
	CFRunLoopTimerRef timer = CFRunLoopTimerCreate(NULL, CFAbsoluteTimeGetCurrent() + t->poll, t->poll, 0, 0, on_turn, &ctx);
	if (!src || !timer) {
		fzTakeoverOpened(t->h, 0, "couldn't create the keyboard and mouse watch");
	} else {
		CFRunLoopAddSource(CFRunLoopGetCurrent(), src, kCFRunLoopCommonModes);
		CFRunLoopAddTimer(CFRunLoopGetCurrent(), timer, kCFRunLoopCommonModes);
		CGEventTapEnable(t->port, true);
		if (fzTakeoverOpened(t->h, granted_mask(), NULL)) {
			// App Nap would slow this thread down until the watch reads as stalled.
			id<NSObject> awake = [NSProcessInfo.processInfo
				beginActivityWithOptions:NSActivityUserInitiatedAllowingIdleSystemSleep
				reason:@"Watching for the user's own input"];
			CFRunLoopRun();
			[NSProcessInfo.processInfo endActivity:awake];
		}
	}
	CGEventTapEnable(t->port, false);
	CFMachPortInvalidate(t->port);
	if (timer) { CFRunLoopTimerInvalidate(timer); CFRelease(timer); }
	if (src) CFRelease(src);
	CFRelease(t->port);
}

static void *tap_thread(void *arg) {
	fz_tap *t = arg;
	pthread_setname_np("fazai takeover");
	@autoreleasepool {
		@try {
			watch(t);
		} @catch (id e) {
			// Closed is still called below: a watch that is gone reads as one.
		}
	}
	fzTakeoverClosed(t->h);
	free(t);
	return NULL;
}

int fz_takeover_spawn(uintptr_t h, uint64_t mask, double poll) {
	fz_tap *t = calloc(1, sizeof *t);
	if (!t) return ENOMEM;
	*t = (fz_tap){.h = h, .mask = mask, .poll = poll};
	pthread_attr_t attr;
	pthread_attr_init(&attr);
	pthread_attr_setdetachstate(&attr, PTHREAD_CREATE_DETACHED);
	pthread_attr_set_qos_class_np(&attr, QOS_CLASS_USER_INTERACTIVE, 0);
	pthread_t thread;
	int err = pthread_create(&thread, &attr, tap_thread, t);
	pthread_attr_destroy(&attr);
	if (err) free(t);
	return err;
}

uint32_t fz_takeover_counter(uint32_t type) {
	return CGEventSourceCounterForEventType(kCGEventSourceStateHIDSystemState, type);
}
