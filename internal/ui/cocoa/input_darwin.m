//go:build darwin && cgo

#include "native.h"

// Whether Go refuses an event a fazai window is about to handle.
static BOOL fz_ui_asks(uint64_t window, NSEvent *e, BOOL secondary) {
	return !fz_ui_go_input(window, secondary, fz_ui_millis(e.timestamp), fz_ui_own_event(e.CGEvent));
}

BOOL fz_ui_drops(uint64_t window, NSEvent *e) {
	switch (e.type) {
	case NSEventTypeRightMouseDown:
	case NSEventTypeRightMouseUp:
	case NSEventTypeRightMouseDragged:
	case NSEventTypeOtherMouseDown:
	case NSEventTypeOtherMouseUp:
	case NSEventTypeOtherMouseDragged:
		return fz_ui_asks(window, e, YES);
	case NSEventTypeLeftMouseDown:
		// Control-click is the other secondary click.
		return fz_ui_asks(window, e, (e.modifierFlags & NSEventModifierFlagControl) != 0);
	case NSEventTypeLeftMouseUp:
	case NSEventTypeLeftMouseDragged:
	case NSEventTypeKeyDown:
	case NSEventTypeKeyUp:
	case NSEventTypeFlagsChanged:
	case NSEventTypeScrollWheel:
	case NSEventTypeGesture:
	case NSEventTypeMagnify:
	case NSEventTypeSwipe:
	case NSEventTypeRotate:
	case NSEventTypeSmartMagnify:
	case NSEventTypePressure:
	case NSEventTypeDirectTouch:
		return fz_ui_asks(window, e, NO);
	default:
		return NO;
	}
}

// fazai has no menu bar menus, where these would otherwise come from.
BOOL fz_ui_edits(NSWindow *w, NSEvent *e) {
	NSEventModifierFlags held = e.modifierFlags & (NSEventModifierFlagCommand | NSEventModifierFlagShift |
						       NSEventModifierFlagOption | NSEventModifierFlagControl);
	NSString *key = e.charactersIgnoringModifiers.lowercaseString;
	SEL action = NULL;
	if (held == NSEventModifierFlagCommand) {
		if ([key isEqualToString:@"x"]) action = @selector(cut:);
		if ([key isEqualToString:@"c"]) action = @selector(copy:);
		if ([key isEqualToString:@"v"]) action = @selector(paste:);
		if ([key isEqualToString:@"a"]) action = @selector(selectAll:);
		if ([key isEqualToString:@"z"]) action = @selector(undo:);
		if ([key isEqualToString:@"w"]) action = @selector(performClose:);
	} else if (held == (NSEventModifierFlagCommand | NSEventModifierFlagShift) && [key isEqualToString:@"z"]) {
		action = @selector(redo:);
	}
	return action && [NSApp sendAction:action to:nil from:w];
}
