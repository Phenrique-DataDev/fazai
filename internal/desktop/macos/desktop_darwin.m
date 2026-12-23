//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#import <ColorSync/ColorSync.h>
#include <libproc.h>
#include <pthread.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>
#include "desktop_darwin.h"

static char *copy_string(id v) {
	if (![v isKindOfClass:NSString.class]) return NULL;
	NSString *s = v;
	if (s.length > 1024) {
		NSUInteger n = 1024;
		if (CFStringIsSurrogateHighCharacter([s characterAtIndex:n - 1])) n--;
		s = [s substringToIndex:n];
	}
	// A lone surrogate becomes "?" instead of losing the whole text.
	CFRange all = CFRangeMake(0, (CFIndex)s.length);
	CFIndex need = 0;
	CFStringGetBytes((__bridge CFStringRef)s, all, kCFStringEncodingUTF8, '?', false, NULL, 0, &need);
	char *out = malloc((size_t)need + 1);
	if (!out) return NULL;
	CFIndex got = 0;
	CFStringGetBytes((__bridge CFStringRef)s, all, kCFStringEncodingUTF8, '?', false, (UInt8 *)out, need, &got);
	for (CFIndex i = 0; i < got; i++)
		if (!out[i]) out[i] = ' ';
	out[got] = 0;
	return out;
}

static bool is_true(id v) { return [v isKindOfClass:NSNumber.class] && [v boolValue]; }

fz_desktop_session fz_desktop_read_session(void) {
	fz_desktop_session s = {false, true}; // what stays if anything below fails
	@autoreleasepool {
		@try {
			// NULL outside a GUI session.
			NSDictionary *d = CFBridgingRelease(CGSessionCopyCurrentDictionary());
			if (!d) return (fz_desktop_session){false, false};
			// Not in the headers: present and true while the lock screen is up, absent otherwise.
			// Anything but a plain "false" counts as locked.
			id lock = d[@"CGSSessionScreenIsLocked"];
			s.locked = lock && !([lock isKindOfClass:NSNumber.class] && ![lock boolValue]);
			s.on_console = is_true(d[(__bridge NSString *)kCGSessionOnConsoleKey]) &&
				is_true(d[(__bridge NSString *)kCGSessionLoginDoneKey]);
		} @catch (id e) {
			return (fz_desktop_session){false, true};
		}
	}
	return s;
}

bool fz_desktop_screen_allowed(void) { return CGPreflightScreenCaptureAccess(); }
bool fz_desktop_ax_allowed(void) { return AXIsProcessTrusted(); }
bool fz_desktop_listen_allowed(void) { return CGPreflightListenEventAccess(); }

void fz_desktop_request_screen(void) { (void)CGRequestScreenCaptureAccess(); }
void fz_desktop_request_listen(void) { (void)CGRequestListenEventAccess(); }
void fz_desktop_request_ax(void) {
	@autoreleasepool {
		@try {
			(void)AXIsProcessTrustedWithOptions((__bridge CFDictionaryRef)@{(__bridge NSString *)kAXTrustedCheckOptionPrompt : @YES});
		} @catch (id e) {
		}
	}
}

int fz_desktop_displays(fz_desktop_display *out, int max) {
	CGDirectDisplayID ids[FZ_DESKTOP_MAX_DISPLAYS];
	uint32_t n = 0;
	if (max > FZ_DESKTOP_MAX_DISPLAYS) max = FZ_DESKTOP_MAX_DISPLAYS;
	if (CGGetActiveDisplayList((uint32_t)max, ids, &n) != kCGErrorSuccess) return -1;
	@autoreleasepool {
		@try {
			for (uint32_t i = 0; i < n; i++) {
				CGRect r = CGDisplayBounds(ids[i]);
				fz_desktop_display d = {
					.id = ids[i], .mirrors = CGDisplayMirrorsDisplay(ids[i]), .main = CGDisplayIsMain(ids[i]),
					.x = r.origin.x, .y = r.origin.y, .w = r.size.width, .h = r.size.height,
				};
				CGDisplayModeRef mode = CGDisplayCopyDisplayMode(ids[i]);
				if (mode) {
					d.mode_w = (double)CGDisplayModeGetWidth(mode);
					d.pixel_w = (double)CGDisplayModeGetPixelWidth(mode);
					CGDisplayModeRelease(mode);
				}
				CFUUIDRef uuid = CGDisplayCreateUUIDFromDisplayID(ids[i]);
				if (uuid) {
					d.uuid = copy_string(CFBridgingRelease(CFUUIDCreateString(NULL, uuid)));
					CFRelease(uuid);
				}
				out[i] = d;
			}
		} @catch (id e) {
			return -1;
		}
	}
	return (int)n;
}

// Set while a request to the main thread waits longer than its caller did: nobody runs the main
// loop, or it is stuck, and waiting again would only cost time.
static atomic_bool main_stalled;

// on_main runs fn on the main thread and reports whether it ran in time. A late fn still runs, so
// it may only touch what it holds.
static bool on_main(double wait, dispatch_block_t fn) {
	if (pthread_main_np()) {
		fn();
		return true;
	}
	if (atomic_load(&main_stalled)) return false;
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	dispatch_async(dispatch_get_main_queue(), ^{
		fn();
		dispatch_semaphore_signal(done);
		atomic_store(&main_stalled, false); // last, so it undoes a mark set at any time before
	});
	if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(wait * NSEC_PER_SEC))) == 0) return true;
	atomic_store(&main_stalled, true);
	// It may have ended just before the mark was set, and then nothing else would clear it.
	if (dispatch_semaphore_wait(done, DISPATCH_TIME_NOW) == 0) {
		atomic_store(&main_stalled, false);
		return true;
	}
	return false;
}

void fz_desktop_main_facts(double wait, fz_desktop_main *out) {
	memset(out, 0, sizeof *out);
	@autoreleasepool {
		@try {
			NSMutableDictionary *names = [NSMutableDictionary new];
			NSMutableArray *front = [NSMutableArray new];
			bool ran = on_main(wait, ^{
				@autoreleasepool {
					@try {
						for (NSScreen *s in NSScreen.screens) {
							id num = s.deviceDescription[@"NSScreenNumber"];
							if ([num isKindOfClass:NSNumber.class] && s.localizedName) names[num] = s.localizedName;
						}
						NSRunningApplication *app = NSWorkspace.sharedWorkspace.frontmostApplication;
						[front addObject:@(app ? app.processIdentifier : 0)];
					} @catch (id e) {
					}
				}
			});
			if (!ran || !front.count) return;
			out->known = true;
			out->front = [front[0] intValue];
			for (NSNumber *num in names) {
				if (out->n == FZ_DESKTOP_MAX_DISPLAYS) break;
				out->ids[out->n] = num.unsignedIntValue;
				out->names[out->n++] = copy_string(names[num]);
			}
		} @catch (id e) {
		}
	}
}

// NSRunningApplication is used off the main thread: its header documents it as thread safe.
fz_desktop_app fz_desktop_app_info(int pid) {
	fz_desktop_app a = {NULL, NULL, -1};
	if (pid <= 0) return a;
	char path[PROC_PIDPATHINFO_MAXSIZE];
	if (proc_pidpath(pid, path, sizeof path) > 0) a.path = strdup(path);
	@autoreleasepool {
		@try {
			NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
			if (app) {
				a.bundle = copy_string(app.bundleIdentifier);
				a.policy = (int)app.activationPolicy;
			}
		} @catch (id e) {
		}
	}
	return a;
}

static double number(NSDictionary *d, CFStringRef key, double missing) {
	id v = d[(__bridge NSString *)key];
	return [v isKindOfClass:NSNumber.class] ? [v doubleValue] : missing;
}

int fz_desktop_windows(bool on_screen, int max, fz_desktop_window **out) {
	*out = NULL;
	@autoreleasepool {
		@try {
			CGWindowListOption opt = kCGWindowListExcludeDesktopElements |
				(on_screen ? kCGWindowListOptionOnScreenOnly : kCGWindowListOptionAll);
			NSArray *list = CFBridgingRelease(CGWindowListCopyWindowInfo(opt, kCGNullWindowID));
			if (!list) return -1;
			if (list.count > (NSUInteger)max) return -2;
			fz_desktop_window *ws = calloc(list.count + 1, sizeof *ws);
			if (!ws) return -1;
			int n = 0;
			for (NSDictionary *d in list) {
				if (![d isKindOfClass:NSDictionary.class]) continue;
				CGRect r = CGRectNull;
				NSDictionary *b = d[(__bridge NSString *)kCGWindowBounds];
				if (![b isKindOfClass:NSDictionary.class] ||
					!CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)b, &r) || CGRectIsNull(r))
					continue;
				ws[n++] = (fz_desktop_window){
					.id = (uint32_t)number(d, kCGWindowNumber, 0),
					.pid = (int)number(d, kCGWindowOwnerPID, 0),
					.layer = (int)number(d, kCGWindowLayer, -1),
					.alpha = number(d, kCGWindowAlpha, 1),
					.x = r.origin.x, .y = r.origin.y, .w = r.size.width, .h = r.size.height,
					.on_screen = is_true(d[(__bridge NSString *)kCGWindowIsOnscreen]),
					.title = copy_string(d[(__bridge NSString *)kCGWindowName]),
					.owner = copy_string(d[(__bridge NSString *)kCGWindowOwnerName]),
				};
			}
			*out = ws;
			return n;
		} @catch (id e) {
			return -1;
		}
	}
}
