//go:build darwin && cgo

#import <Carbon/Carbon.h>
#import <QuartzCore/QuartzCore.h>
#include <stdatomic.h>
#include <time.h>
#include <unistd.h>
#include "native.h"
#include "app.h"

char *fz_ui_error(NSString *what) {
	const char *s = what.UTF8String;
	return strdup(s ? s : "unknown failure");
}

char *fz_ui_exception(NSException *e) {
	return fz_ui_error([NSString stringWithFormat:@"%@: %@", e.name, e.reason]);
}

int fz_ui_on_main(void) { return NSThread.isMainThread; }

uint64_t fz_ui_uptime(void) { return clock_gettime_nsec_np(CLOCK_UPTIME_RAW) / NSEC_PER_MSEC; }

uint64_t fz_ui_millis(NSTimeInterval stamp) { return stamp > 0 ? (uint64_t)(stamp * 1000) : 0; }

int fz_ui_own_event(CGEventRef event) {
	return event && CGEventGetIntegerValueField(event, kCGEventSourceUnixProcessID) == getpid();
}

NSRect fz_ui_flip(double x, double y, double w, double h) {
	return NSMakeRect(x, CGDisplayBounds(CGMainDisplayID()).size.height - y - h, w, h);
}

// Quitting ends the run loop, so Go cleans up and main returns. AppKit's own way is exit(), which
// skips all of that.
@interface FZUIDelegate : NSObject <NSApplicationDelegate>
@end

@implementation FZUIDelegate
- (NSApplicationTerminateReply)applicationShouldTerminate:(NSApplication *)app {
	fz_ui_go_quit();
	// Refusing would cancel a logout or a shutdown, which end the whole session anyway.
	NSAppleEventDescriptor *event = NSAppleEventManager.sharedAppleEventManager.currentAppleEvent;
	NSAppleEventDescriptor *why = [event attributeDescriptorForKeyword:kAEQuitReason]
					      ?: [event paramDescriptorForKeyword:kAEQuitReason];
	switch (why.enumCodeValue ?: why.typeCodeValue) {
	case kAELogOut:
	case kAEReallyLogOut:
	case kAERestart:
	case kAEShutDown:
	case kAEShowRestartDialog:
	case kAEShowShutdownDialog:
		return NSTerminateNow;
	}
	return NSTerminateCancel;
}
- (BOOL)applicationShouldTerminateAfterLastWindowClosed:(NSApplication *)app {
	return NO;
}
- (void)screensChanged:(NSNotification *)n {
	fz_ui_go_screens();
}
@end

static FZUIDelegate *fz_ui_delegate;
static id<NSObject> fz_ui_activity;
static CFRunLoopTimerRef fz_ui_deadline;
static BOOL fz_ui_stopping;
// Kept for the life of the process, so a late signal never meets a freed source.
static _Atomic(CFRunLoopSourceRef) fz_ui_source;
static atomic_bool fz_ui_open;

static void fz_ui_perform(void *info) {
	@autoreleasepool { @try {
		if (atomic_load(&fz_ui_open)) fz_ui_go_wake();
	FZ_UI_QUIET
}

static void fz_ui_fire(CFRunLoopTimerRef t, void *info) {
	@autoreleasepool { @try {
		if (atomic_load(&fz_ui_open)) fz_ui_go_timer();
	FZ_UI_QUIET
}

static const double fz_ui_never = 1e10;

char *fz_ui_app_start(int faceless) {
	FZ_UI_TRY
		FZ_UI_MAIN
		if (atomic_load(&fz_ui_open)) return fz_ui_error(@"the application already runs");
		NSApplication *app = NSApplication.sharedApplication;
		NSApplicationActivationPolicy policy =
			faceless ? NSApplicationActivationPolicyProhibited : NSApplicationActivationPolicyAccessory;
		// Setting the policy it already has is reported as a failure.
		if (app.activationPolicy != policy && ![app setActivationPolicy:policy])
			return fz_ui_error(@"the window server refused the application");
		if (!fz_ui_delegate) fz_ui_delegate = [FZUIDelegate new];
		app.delegate = fz_ui_delegate;
		[NSNotificationCenter.defaultCenter addObserver:fz_ui_delegate
						       selector:@selector(screensChanged:)
							   name:NSApplicationDidChangeScreenParametersNotification
							 object:nil];
		// Without this the system slows a program with no window on screen, and fazai has to
		// notice the user taking over at once.
		fz_ui_activity = [NSProcessInfo.processInfo
			beginActivityWithOptions:NSActivityUserInitiatedAllowingIdleSystemSleep
					  reason:@"Following the user's requests"];
		CFRunLoopSourceRef source = atomic_load(&fz_ui_source);
		if (!source) {
			CFRunLoopSourceContext c = {.perform = fz_ui_perform};
			source = CFRunLoopSourceCreate(NULL, 0, &c);
			atomic_store(&fz_ui_source, source);
		}
		// The common modes cover menus, window drags and scrolling, so nothing the user holds
		// open keeps a guard waiting.
		CFRunLoopAddSource(CFRunLoopGetMain(), source, kCFRunLoopCommonModes);
		fz_ui_deadline = CFRunLoopTimerCreate(NULL, CFAbsoluteTimeGetCurrent() + fz_ui_never, fz_ui_never, 0, 0,
						      fz_ui_fire, NULL);
		CFRunLoopAddTimer(CFRunLoopGetMain(), fz_ui_deadline, kCFRunLoopCommonModes);
		fz_ui_stopping = NO;
		atomic_store(&fz_ui_open, true);
	FZ_UI_CATCH
}

char *fz_ui_app_run(void) {
	FZ_UI_TRY
		FZ_UI_MAIN
		if (!atomic_load(&fz_ui_open)) return fz_ui_error(@"the application is not started");
		if (!fz_ui_stopping) [NSApp run];
		if (!fz_ui_stopping) return fz_ui_error(@"the application stopped by itself");
	FZ_UI_CATCH
}

void fz_ui_app_stop(void) {
	@autoreleasepool { @try {
		if (!NSThread.isMainThread || !atomic_load(&fz_ui_open)) return;
		fz_ui_stopping = YES;
		[NSApp stop:nil];
		// The loop looks at the flag only after an event. This one goes to fazai's own queue.
		[NSApp postEvent:[NSEvent otherEventWithType:NSEventTypeApplicationDefined
						    location:NSZeroPoint
					       modifierFlags:0
						   timestamp:0
						windowNumber:0
						     context:nil
						     subtype:0
						       data1:0
						       data2:0]
			 atStart:YES];
	FZ_UI_QUIET
}

void fz_ui_app_finish(void) {
	@autoreleasepool { @try {
		if (!NSThread.isMainThread || !atomic_exchange(&fz_ui_open, false)) return;
		CFRunLoopRemoveSource(CFRunLoopGetMain(), atomic_load(&fz_ui_source), kCFRunLoopCommonModes);
		CFRunLoopTimerInvalidate(fz_ui_deadline);
		CFRelease(fz_ui_deadline);
		fz_ui_deadline = NULL;
		[NSNotificationCenter.defaultCenter removeObserver:fz_ui_delegate];
		if (fz_ui_activity) [NSProcessInfo.processInfo endActivity:fz_ui_activity];
		fz_ui_activity = nil;
	FZ_UI_QUIET
}

void fz_ui_signal(void) {
	CFRunLoopSourceRef source = atomic_load(&fz_ui_source);
	if (!source) return;
	CFRunLoopSourceSignal(source);
	CFRunLoopWakeUp(CFRunLoopGetMain());
}

char *fz_ui_timer(double seconds) {
	FZ_UI_TRY
		FZ_UI_MAIN
		if (!fz_ui_deadline) return fz_ui_error(@"the application is not started");
		CFRunLoopTimerSetNextFireDate(fz_ui_deadline,
					      CFAbsoluteTimeGetCurrent() + (seconds < 0 ? fz_ui_never : seconds));
	FZ_UI_CATCH
}

char *fz_ui_screens(fz_ui_screen *out, int max, int *count) {
	FZ_UI_TRY
		FZ_UI_MAIN
		*count = 0;
		for (NSScreen *s in NSScreen.screens) {
			if (*count == max) break;
			NSRect f = s.frame, v = s.visibleFrame;
			NSEdgeInsets e = s.safeAreaInsets;
			out[(*count)++] = (fz_ui_screen){
				.display = [s.deviceDescription[@"NSScreenNumber"] unsignedIntValue],
				.x = f.origin.x, .y = f.origin.y, .w = f.size.width, .h = f.size.height,
				.vx = v.origin.x, .vy = v.origin.y, .vw = v.size.width, .vh = v.size.height,
				.top = e.top, .left = e.left, .bottom = e.bottom, .right = e.right,
				.scale = s.backingScaleFactor,
				.fps = (int)s.maximumFramesPerSecond,
			};
		}
	FZ_UI_CATCH
}

char *fz_ui_windows(fz_ui_window *out, int max, int *count) {
	FZ_UI_TRY
		*count = 0;
		NSArray *all = CFBridgingRelease(CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly, kCGNullWindowID));
		// The window server always has windows of its own on screen: none at all is no answer.
		if (all.count == 0) return fz_ui_error(@"the window server listed no windows");
		int pid = getpid();
		for (NSDictionary *w in all) {
			if ([w[(id)kCGWindowOwnerPID] intValue] != pid) continue;
			if (*count < max)
				out[*count] = (fz_ui_window){[w[(id)kCGWindowNumber] intValue], [w[(id)kCGWindowLayer] intValue]};
			(*count)++;
		}
	FZ_UI_CATCH
}
