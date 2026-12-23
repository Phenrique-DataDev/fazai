//go:build darwin && cgo

#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>
#include <errno.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>
#include "ax_darwin.h"

// How long one exchange with an application may take, in seconds. An action gets longer: the
// application may do its work before it answers.
static const float kReadTimeout = 1.0f;
static const float kActionTimeout = 2.0f;

// What is copied of any text, in UTF-16 units: more than fazai shows, so cleaning sees enough.
static const NSUInteger kTextUnits = 1024;

#define FZ_BEGIN @autoreleasepool { @try {
#define FZ_END(fallback) } @catch (id ex) { return (fallback); } }

static AXUIElementRef el(fz_ax_ref e) { return (AXUIElementRef)(void *)e; }

// The process-wide timeout covers every element that has none of its own.
static void init_timeout(void) {
	static dispatch_once_t once;
	dispatch_once(&once, ^{
		AXUIElementRef sys = AXUIElementCreateSystemWide();
		if (sys) {
			AXUIElementSetMessagingTimeout(sys, kReadTimeout);
			CFRelease(sys);
		}
	});
}

// An application that quit answers like one that is stuck. Tell them apart.
static int checked(AXUIElementRef e, AXError err) {
	if (err == kAXErrorCannotComplete) {
		pid_t pid = 0;
		if (AXUIElementGetPid(e, &pid) == kAXErrorSuccess && pid > 0 && kill(pid, 0) != 0 && errno == ESRCH)
			return kAXErrorInvalidUIElement;
	}
	return err;
}

static bool is_own(AXUIElementRef e) {
	pid_t pid = 0;
	return AXUIElementGetPid(e, &pid) != kAXErrorSuccess || pid <= 0 || pid == getpid();
}

static char *copy_text(id v) {
	if ([v isKindOfClass:NSAttributedString.class]) v = [v string];
	if ([v isKindOfClass:NSURL.class]) v = [v absoluteString];
	if (![v isKindOfClass:NSString.class]) return NULL;
	NSString *s = v;
	if (s.length > kTextUnits) {
		NSUInteger n = kTextUnits;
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

// In a batched read a value that could not be read is an AXValue holding its error.
static AXError slot_error(id v) {
	if (!v || v == NSNull.null) return kAXErrorNoValue;
	CFTypeRef ref = (__bridge CFTypeRef)v;
	if (CFGetTypeID(ref) == AXValueGetTypeID() && AXValueGetType(ref) == kAXValueTypeAXError) {
		AXError err = kAXErrorFailure;
		AXValueGetValue(ref, kAXValueTypeAXError, &err);
		return err;
	}
	return kAXErrorSuccess;
}

static int flag(id v) {
	if (slot_error(v) != kAXErrorSuccess || ![v isKindOfClass:NSNumber.class]) return FZ_AX_ABSENT;
	return [v boolValue] ? FZ_AX_YES : FZ_AX_NO;
}

static bool read_rect(id pos, id size, double *x, double *y, double *w, double *h) {
	CGPoint p;
	CGSize s;
	if (slot_error(pos) != kAXErrorSuccess || slot_error(size) != kAXErrorSuccess) return false;
	CFTypeRef pr = (__bridge CFTypeRef)pos, sr = (__bridge CFTypeRef)size;
	if (CFGetTypeID(pr) != AXValueGetTypeID() || CFGetTypeID(sr) != AXValueGetTypeID()) return false;
	if (!AXValueGetValue(pr, kAXValueTypeCGPoint, &p) || !AXValueGetValue(sr, kAXValueTypeCGSize, &s)) return false;
	if (!isfinite(p.x) || !isfinite(p.y) || !isfinite(s.width) || !isfinite(s.height) || s.width <= 0 || s.height <= 0)
		return false;
	*x = p.x, *y = p.y, *w = s.width, *h = s.height;
	return true;
}

// batch reads several attributes in one exchange.
static AXError batch(AXUIElementRef e, NSArray *names, NSArray **out) {
	init_timeout();
	CFArrayRef vals = NULL;
	AXError err = AXUIElementCopyMultipleAttributeValues(e, (__bridge CFArrayRef)names, 0, &vals);
	NSArray *a = CFBridgingRelease(vals);
	if (err != kAXErrorSuccess) return err;
	if (a.count != names.count) return kAXErrorFailure;
	*out = a;
	return kAXErrorSuccess;
}

// Whether the element said what it is: a subrole, or that it has none.
static bool subrole_known(id v) {
	AXError err = slot_error(v);
	return (err == kAXErrorSuccess && [v isKindOfClass:NSString.class]) ||
		err == kAXErrorAttributeUnsupported || err == kAXErrorNoValue;
}

static void decode_attrs(NSArray *v, fz_ax_attrs *out) {
	out->role = copy_text(v[0]);
	out->subrole = copy_text(v[1]);
	out->role_desc = copy_text(v[2]);
	out->title = copy_text(v[3]);
	out->desc = copy_text(v[4]);
	out->help = copy_text(v[5]);
	out->placeholder = copy_text(v[6]);
	out->secure_known = subrole_known(v[1]) && (out->subrole || ![v[1] isKindOfClass:NSString.class]);
	out->protected_content = flag(v[7]) == FZ_AX_YES;
	out->enabled = flag(v[8]);
	out->focused = flag(v[9]);
	out->selected = flag(v[10]);
	out->minimized = flag(v[11]);
	out->disclosing = flag(v[12]);
	out->expanded = flag(v[13]);
	read_rect(v[14], v[15], &out->x, &out->y, &out->w, &out->h);
}

bool fz_ax_trusted(void) { return AXIsProcessTrusted(); }

int fz_ax_read_attrs(fz_ax_ref e, fz_ax_attrs *out) {
	memset(out, 0, sizeof *out);
	FZ_BEGIN
		NSArray *v = nil;
		AXError err = batch(el(e), @[
			@"AXRole", @"AXSubrole", @"AXRoleDescription", @"AXTitle", @"AXDescription", @"AXHelp",
			@"AXPlaceholderValue", @"AXContainsProtectedContent", @"AXEnabled", @"AXFocused", @"AXSelected",
			@"AXMinimized", @"AXDisclosing", @"AXExpanded", @"AXPosition", @"AXSize",
		], &v);
		if (err != kAXErrorSuccess) return checked(el(e), err);
		// Some applications answer a dead element's batch with an error in every slot.
		AXError role = slot_error(v[0]);
		if (role == kAXErrorInvalidUIElement || role == kAXErrorCannotComplete) return checked(el(e), role);
		decode_attrs(v, out);
		return kAXErrorSuccess;
	FZ_END(FZ_AX_EXCEPTION)
}

void fz_ax_free_attrs(fz_ax_attrs *a) {
	free(a->role), free(a->subrole), free(a->role_desc);
	free(a->title), free(a->desc), free(a->help), free(a->placeholder);
	memset(a, 0, sizeof *a);
}

// copy_element reads an attribute that is an element, refusing fazai's own.
static AXError copy_element(AXUIElementRef e, NSString *attr, fz_ax_ref *out) {
	init_timeout();
	*out = 0;
	CFTypeRef v = NULL;
	AXError err = AXUIElementCopyAttributeValue(e, (__bridge CFStringRef)attr, &v);
	if (err != kAXErrorSuccess) return err;
	if (!v) return kAXErrorNoValue;
	if (CFGetTypeID(v) != AXUIElementGetTypeID() || is_own((AXUIElementRef)v)) {
		CFRelease(v);
		return kAXErrorNoValue;
	}
	*out = (fz_ax_ref)(void *)v;
	return kAXErrorSuccess;
}

int fz_ax_title_element(fz_ax_ref e, fz_ax_ref *out) {
	*out = 0;
	FZ_BEGIN
		return checked(el(e), copy_element(el(e), @"AXTitleUIElement", out));
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_actions(fz_ax_ref e, char **lines) {
	*lines = NULL;
	FZ_BEGIN
		init_timeout();
		CFArrayRef names = NULL;
		AXError err = AXUIElementCopyActionNames(el(e), &names);
		NSArray *a = CFBridgingRelease(names);
		if (err != kAXErrorSuccess) return checked(el(e), err);
		// An application's own actions have free text for a name, line breaks included. Only the
		// plain system names matter.
		NSMutableArray *plain = [NSMutableArray new];
		for (id n in a)
			if ([n isKindOfClass:NSString.class] && [n hasPrefix:@"AX"] && [n length] < 40 &&
				[n rangeOfCharacterFromSet:NSCharacterSet.alphanumericCharacterSet.invertedSet].location == NSNotFound)
				[plain addObject:n];
		*lines = copy_text([plain componentsJoinedByString:@"\n"]);
		return kAXErrorSuccess;
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_settable(fz_ax_ref e, const char *attr, bool *out) {
	*out = false;
	FZ_BEGIN
		init_timeout();
		Boolean b = false;
		AXError err = AXUIElementIsAttributeSettable(el(e), (__bridge CFStringRef)@(attr), &b);
		if (err == kAXErrorSuccess) *out = b;
		return checked(el(e), err);
	FZ_END(FZ_AX_EXCEPTION)
}

// protected_now asks the element again whether it holds protected text. An element that does not
// say counts as protected.
static AXError protected_now(AXUIElementRef e, bool *is_protected, bool *is_area) {
	*is_protected = true;
	NSArray *v = nil;
	AXError err = batch(e, @[ @"AXRole", @"AXSubrole", @"AXContainsProtectedContent" ], &v);
	if (err != kAXErrorSuccess) return err;
	if (is_area) *is_area = [v[0] isEqual:@"AXTextArea"];
	*is_protected = !subrole_known(v[1]) || [v[1] isEqual:@"AXSecureTextField"] ||
		[v[0] isEqual:@"AXSecureTextField"] || flag(v[2]) == FZ_AX_YES;
	return kAXErrorSuccess;
}

int fz_ax_value(fz_ax_ref e, char **text, double *number, bool *is_number, bool *is_protected) {
	*text = NULL, *number = 0, *is_number = false, *is_protected = true;
	FZ_BEGIN
		bool area = false;
		AXError err = protected_now(el(e), is_protected, &area);
		if (err != kAXErrorSuccess) return checked(el(e), err);
		if (*is_protected) return kAXErrorSuccess;

		CFTypeRef raw = NULL;
		CFIndex chars = 0;
		CFTypeRef count = NULL;
		// A text area can hold a whole document: ask only for its beginning.
		if (area && AXUIElementCopyAttributeValue(el(e), CFSTR("AXNumberOfCharacters"), &count) == kAXErrorSuccess && count) {
			if (CFGetTypeID(count) == CFNumberGetTypeID()) CFNumberGetValue(count, kCFNumberCFIndexType, &chars);
			CFRelease(count);
		}
		if (chars > (CFIndex)kTextUnits) {
			CFRange r = CFRangeMake(0, (CFIndex)kTextUnits);
			AXValueRef range = AXValueCreate(kAXValueTypeCFRange, &r);
			if (!range) return kAXErrorFailure;
			err = AXUIElementCopyParameterizedAttributeValue(el(e), CFSTR("AXStringForRange"), range, &raw);
			CFRelease(range);
		} else {
			err = AXUIElementCopyAttributeValue(el(e), CFSTR("AXValue"), &raw);
		}
		id v = CFBridgingRelease(raw);
		if (err != kAXErrorSuccess) return checked(el(e), err);

		// The field may have become a password field meanwhile.
		err = protected_now(el(e), is_protected, NULL);
		if (err != kAXErrorSuccess) return checked(el(e), err);
		if (*is_protected) return kAXErrorSuccess;
		if ([v isKindOfClass:NSNumber.class]) {
			*is_number = isfinite([v doubleValue]);
			*number = *is_number ? [v doubleValue] : 0;
		} else {
			*text = copy_text(v);
		}
		return kAXErrorSuccess;
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_children(fz_ax_ref e, const char *attr, int max, fz_ax_ref *out, int *n) {
	*n = 0;
	FZ_BEGIN
		init_timeout();
		CFArrayRef raw = NULL;
		AXError err = AXUIElementCopyAttributeValues(el(e), (__bridge CFStringRef)@(attr), 0, max, &raw);
		NSArray *a = CFBridgingRelease(raw);
		if (err == kAXErrorIllegalArgument) return kAXErrorSuccess; // an empty array has no index 0
		if (err != kAXErrorSuccess) return checked(el(e), err);
		for (id c in a) {
			if (*n >= max) break;
			CFTypeRef r = (__bridge CFTypeRef)c;
			if (CFGetTypeID(r) != AXUIElementGetTypeID() || is_own((AXUIElementRef)r)) continue;
			out[(*n)++] = (fz_ax_ref)(void *)CFRetain(r);
		}
		return kAXErrorSuccess;
	FZ_END(FZ_AX_EXCEPTION)
}

static void drop_windows(fz_ax_window *ws, int *n) {
	while (*n > 0) {
		fz_ax_window *w = &ws[--*n];
		free(w->title);
		CFRelease((CFTypeRef)(void *)w->ref);
	}
}

int fz_ax_windows(int pid, int max, fz_ax_window *out, int *n) {
	*n = 0;
	if (pid <= 0 || pid == getpid()) return kAXErrorIllegalArgument;
	FZ_BEGIN
		init_timeout();
		// Only plain references use it below, and ARC doesn't count those.
		NS_VALID_UNTIL_END_OF_SCOPE id app = CFBridgingRelease(AXUIElementCreateApplication(pid));
		if (!app) return kAXErrorFailure;
		AXUIElementRef a = (__bridge AXUIElementRef)app;
		CFArrayRef raw = NULL;
		AXError err = AXUIElementCopyAttributeValues(a, CFSTR("AXWindows"), 0, max, &raw);
		NSArray *list = CFBridgingRelease(raw);
		if (err == kAXErrorIllegalArgument || err == kAXErrorNoValue) list = @[];
		else if (err != kAXErrorSuccess) return checked(a, err);
		fz_ax_ref fr = 0, mr = 0;
		(void)copy_element(a, @"AXFocusedWindow", &fr);
		(void)copy_element(a, @"AXMainWindow", &mr);
		id focused = CFBridgingRelease((void *)fr), main = CFBridgingRelease((void *)mr);
		for (id w in list) {
			if (*n >= max) break;
			CFTypeRef r = (__bridge CFTypeRef)w;
			if (CFGetTypeID(r) != AXUIElementGetTypeID() || is_own((AXUIElementRef)r)) continue;
			NSArray *v = nil;
			err = checked((AXUIElementRef)r,
				batch((AXUIElementRef)r, @[ @"AXTitle", @"AXPosition", @"AXSize", @"AXMinimized" ], &v));
			if (err == kAXErrorCannotComplete) {
				// Leaving it out could make another window look like the only match, and a stuck
				// application would cost a timeout for each of its windows.
				drop_windows(out, n);
				return err;
			}
			if (err != kAXErrorSuccess) continue; // closed while listing
			fz_ax_window *o = &out[*n];
			memset(o, 0, sizeof *o);
			o->title = copy_text(v[0]);
			read_rect(v[1], v[2], &o->x, &o->y, &o->w, &o->h);
			o->minimized = flag(v[3]) == FZ_AX_YES;
			o->focused = focused && CFEqual(r, (__bridge CFTypeRef)focused);
			o->main = main && CFEqual(r, (__bridge CFTypeRef)main);
			o->ref = (fz_ax_ref)(void *)CFRetain(r);
			(*n)++;
		}
		return kAXErrorSuccess;
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_menu_bar(int pid, fz_ax_ref *out) {
	*out = 0;
	if (pid <= 0 || pid == getpid()) return kAXErrorIllegalArgument;
	FZ_BEGIN
		// Only plain references use it below, and ARC doesn't count those.
		NS_VALID_UNTIL_END_OF_SCOPE id app = CFBridgingRelease(AXUIElementCreateApplication(pid));
		if (!app) return kAXErrorFailure;
		return checked((__bridge AXUIElementRef)app, copy_element((__bridge AXUIElementRef)app, @"AXMenuBar", out));
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_app_flag(int pid, const char *attr, bool *out) {
	*out = false;
	if (pid <= 0 || pid == getpid()) return kAXErrorIllegalArgument;
	FZ_BEGIN
		init_timeout();
		// Only plain references use it below, and ARC doesn't count those.
		NS_VALID_UNTIL_END_OF_SCOPE id app = CFBridgingRelease(AXUIElementCreateApplication(pid));
		if (!app) return kAXErrorFailure;
		CFTypeRef raw = NULL;
		AXError err = AXUIElementCopyAttributeValue((__bridge AXUIElementRef)app, (__bridge CFStringRef)@(attr), &raw);
		id v = CFBridgingRelease(raw);
		if (err == kAXErrorSuccess) *out = flag(v) == FZ_AX_YES;
		return checked((__bridge AXUIElementRef)app, err);
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_frontmost(void) {
	FZ_BEGIN
		init_timeout();
		NS_VALID_UNTIL_END_OF_SCOPE id sys = CFBridgingRelease(AXUIElementCreateSystemWide());
		if (!sys) return 0;
		CFTypeRef raw = NULL;
		if (AXUIElementCopyAttributeValue((__bridge AXUIElementRef)sys, CFSTR("AXFocusedApplication"), &raw) != kAXErrorSuccess || !raw)
			return 0;
		NS_VALID_UNTIL_END_OF_SCOPE id app = CFBridgingRelease(raw);
		pid_t pid = 0;
		if (CFGetTypeID((__bridge CFTypeRef)app) != AXUIElementGetTypeID() ||
			AXUIElementGetPid((__bridge AXUIElementRef)app, &pid) != kAXErrorSuccess)
			return 0;
		return pid;
	FZ_END(0)
}

void fz_ax_release(fz_ax_ref e) {
	if (e) CFRelease((CFTypeRef)(void *)e);
}

// effect runs one call that changes something with the longer timeout. The timeout belongs to this
// element reference alone.
static int effect(AXUIElementRef e, AXError (^call)(void)) {
	init_timeout();
	if (is_own(e)) return kAXErrorIllegalArgument;
	AXUIElementSetMessagingTimeout(e, kActionTimeout);
	AXError err = call();
	AXUIElementSetMessagingTimeout(e, 0);
	return checked(e, err);
}

int fz_ax_perform(fz_ax_ref e, const char *action) {
	FZ_BEGIN
		NSString *name = @(action);
		return effect(el(e), ^{ return AXUIElementPerformAction(el(e), (__bridge CFStringRef)name); });
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_set_bool(fz_ax_ref e, const char *attr, bool v) {
	FZ_BEGIN
		NSString *name = @(attr);
		CFBooleanRef b = v ? kCFBooleanTrue : kCFBooleanFalse;
		return effect(el(e), ^{ return AXUIElementSetAttributeValue(el(e), (__bridge CFStringRef)name, b); });
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_set_text(fz_ax_ref e, const char *utf8, int len) {
	FZ_BEGIN
		NSString *s = [[NSString alloc] initWithBytes:utf8 length:(NSUInteger)len encoding:NSUTF8StringEncoding];
		if (!s) return kAXErrorIllegalArgument;
		return effect(el(e), ^{ return AXUIElementSetAttributeValue(el(e), CFSTR("AXValue"), (__bridge CFStringRef)s); });
	FZ_END(FZ_AX_EXCEPTION)
}

int fz_ax_set_app_flag(int pid, const char *attr, bool v) {
	if (pid <= 0 || pid == getpid()) return kAXErrorIllegalArgument;
	FZ_BEGIN
		// Only plain references use it below, and ARC doesn't count those.
		NS_VALID_UNTIL_END_OF_SCOPE id app = CFBridgingRelease(AXUIElementCreateApplication(pid));
		if (!app) return kAXErrorFailure;
		AXUIElementRef a = (__bridge AXUIElementRef)app;
		NSString *name = @(attr);
		CFBooleanRef b = v ? kCFBooleanTrue : kCFBooleanFalse;
		return effect(a, ^{ return AXUIElementSetAttributeValue(a, (__bridge CFStringRef)name, b); });
	FZ_END(FZ_AX_EXCEPTION)
}

// NSRunningApplication is the one AppKit class used here off the main thread: its header documents
// it as thread safe.
bool fz_ax_activate(int pid) {
	if (pid <= 0 || pid == getpid()) return false;
	FZ_BEGIN
		NSRunningApplication *app = [NSRunningApplication runningApplicationWithProcessIdentifier:pid];
		return [app activateWithOptions:0];
	FZ_END(false)
}
