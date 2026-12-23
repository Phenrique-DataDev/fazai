//go:build darwin && cgo

#import <QuartzCore/QuartzCore.h>
#include "native.h"
#include "panel.h"
#include "text.h"

enum { fz_ui_move, fz_ui_down, fz_ui_up, fz_ui_leave, fz_ui_wheel };

@interface FZUIPanel : NSPanel
@end

@implementation FZUIPanel
- (BOOL)canBecomeKeyWindow {
	return NO;
}
- (BOOL)canBecomeMainWindow {
	return NO;
}
// fazai places its panels itself, whatever the menu bar or the camera housing.
- (NSRect)constrainFrameRect:(NSRect)r toScreen:(NSScreen *)s {
	return r;
}
@end

@interface FZUIPanelView : NSView
@property(nonatomic) uint64_t panel; // 0 for a passive one
@end

@implementation FZUIPanelView
- (BOOL)isFlipped {
	return YES;
}
- (BOOL)acceptsFirstMouse:(NSEvent *)e {
	return YES;
}
- (BOOL)mouseDownCanMoveWindow {
	return NO;
}
- (void)updateTrackingAreas {
	[super updateTrackingAreas];
	for (NSTrackingArea *a in self.trackingAreas) [self removeTrackingArea:a];
	if (!self.panel) return;
	NSTrackingAreaOptions o = NSTrackingMouseEnteredAndExited | NSTrackingMouseMoved | NSTrackingActiveAlways |
				  NSTrackingInVisibleRect | NSTrackingEnabledDuringMouseDrag;
	[self addTrackingArea:[[NSTrackingArea alloc] initWithRect:NSZeroRect options:o owner:self userInfo:nil]];
}
- (void)tell:(int)kind event:(NSEvent *)e wheel:(double)wheel {
	if (!self.panel) return;
	NSPoint p = [self convertPoint:e.locationInWindow fromView:nil];
	fz_ui_go_pointer(self.panel, kind, p.x, p.y, wheel, fz_ui_millis(e.timestamp), fz_ui_own_event(e.CGEvent));
}
- (void)mouseEntered:(NSEvent *)e {
	[self tell:fz_ui_move event:e wheel:0];
}
- (void)mouseMoved:(NSEvent *)e {
	[self tell:fz_ui_move event:e wheel:0];
}
- (void)mouseDragged:(NSEvent *)e {
	[self tell:fz_ui_move event:e wheel:0];
}
- (void)mouseExited:(NSEvent *)e {
	[self tell:fz_ui_leave event:e wheel:0];
}
- (void)mouseDown:(NSEvent *)e {
	[self tell:fz_ui_down event:e wheel:0];
}
- (void)mouseUp:(NSEvent *)e {
	[self tell:fz_ui_up event:e wheel:0];
}
- (void)scrollWheel:(NSEvent *)e {
	// A flick keeps sending after the fingers left. Those turn nothing: the user stopped.
	if (e.momentumPhase != NSEventPhaseNone) return;
	// A notched wheel counts lines; a trackpad counts points, a few dozen for the same gesture.
	[self tell:fz_ui_wheel event:e wheel:e.scrollingDeltaY / (e.hasPreciseScrollingDeltas ? 40 : 1)];
}
@end

char *fz_ui_panel_new(int interactive, uint64_t id, void **panel) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPanel *p = [[FZUIPanel alloc]
			initWithContentRect:NSMakeRect(0, 0, 1, 1)
				  styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
				    backing:NSBackingStoreBuffered
				      defer:YES];
		if (!p) return fz_ui_error(@"no panel");
		p.releasedWhenClosed = NO;
		p.opaque = NO;
		p.backgroundColor = NSColor.clearColor;
		p.hasShadow = NO;
		p.hidesOnDeactivate = NO;
		p.canHide = NO; // "Hide Others" in another app must not take a question or the Yolo marker away
		p.animationBehavior = NSWindowAnimationBehaviorNone;
		p.title = @"fazai";
		p.excludedFromWindowsMenu = YES;
		p.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary |
				       NSWindowCollectionBehaviorStationary | NSWindowCollectionBehaviorIgnoresCycle;
		// Above the menu bar's own items, which use the status level: the presenter tells fazai's
		// icon there from its surfaces by level.
		p.level = NSStatusWindowLevel + (interactive ? 2 : 1);
		// Set either way: left alone, AppKit lets clicks through transparent pixels only.
		p.ignoresMouseEvents = !interactive;
		FZUIPanelView *v = [[FZUIPanelView alloc] initWithFrame:NSMakeRect(0, 0, 1, 1)];
		v.panel = interactive ? id : 0;
		// The layer is fazai's to fill: no drawing, no backing store of AppKit's.
		CALayer *l = [CALayer layer];
		l.contentsGravity = kCAGravityResize;
		l.magnificationFilter = kCAFilterNearest;
		v.layer = l;
		v.wantsLayer = YES;
		v.accessibilityElement = NO;
		p.contentView = v;
		*panel = (void *)CFBridgingRetain(p);
	FZ_UI_CATCH
}

char *fz_ui_panel_present(void *panel, const uint8_t *bgra, size_t w, size_t h, double x, double y, double pw, double ph) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPanel *p = (__bridge FZUIPanel *)panel;
		void *img = NULL;
		char *err = fz_ui_image_new(bgra, w, h, &img);
		if (err) return err;
		NSRect r = fz_ui_flip(x, y, pw, ph);
		// Pixels and place change in one frame, without Core Animation's fade.
		[CATransaction begin];
		CATransaction.disableActions = YES;
		if (!NSEqualRects(p.frame, r)) [p setFrame:r display:NO];
		CALayer *l = p.contentView.layer;
		l.contentsScale = pw > 0 ? (CGFloat)w / pw : 1;
		l.contents = (__bridge id)(CGImageRef)img;
		[CATransaction commit];
		fz_ui_image_free(img);
	FZ_UI_CATCH
}

char *fz_ui_panel_show(void *panel, int on, int *visible, int *number) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPanel *p = (__bridge FZUIPanel *)panel;
		if (on)
			[p orderFrontRegardless];
		else
			[p orderOut:nil];
		// Sent now, not when the run loop next idles: a guard waits for it.
		[CATransaction flush];
		*visible = p.visible;
		*number = (int)p.windowNumber;
	FZ_UI_CATCH
}

char *fz_ui_panel_ignore(void *panel, int on, int *ignores) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPanel *p = (__bridge FZUIPanel *)panel;
		p.ignoresMouseEvents = on != 0;
		[CATransaction flush];
		*ignores = p.ignoresMouseEvents;
	FZ_UI_CATCH
}

char *fz_ui_panel_hit(void *panel, int *hit) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPanel *p = (__bridge FZUIPanel *)panel;
		*hit = p.visible && [NSWindow windowNumberAtPoint:NSMakePoint(NSMidX(p.frame), NSMidY(p.frame))
				      belowWindowWithWindowNumber:0] == p.windowNumber;
	FZ_UI_CATCH
}

void fz_ui_panel_free(void *panel) {
	@autoreleasepool { @try {
		FZUIPanel *p = CFBridgingRelease(panel);
		((FZUIPanelView *)p.contentView).panel = 0;
		[p orderOut:nil];
		[p close];
	FZ_UI_QUIET
}

void fz_ui_panel_read(void *panel, fz_ui_panel_state *out) {
	@autoreleasepool { @try {
		FZUIPanel *p = (__bridge FZUIPanel *)panel;
		NSWindowCollectionBehavior b = p.collectionBehavior;
		*out = (fz_ui_panel_state){
			.visible = p.visible,
			.key = p.canBecomeKeyWindow,
			.main = p.canBecomeMainWindow,
			.ignores = p.ignoresMouseEvents,
			.everywhere = (b & NSWindowCollectionBehaviorCanJoinAllSpaces) != 0,
			.fullscreen = (b & NSWindowCollectionBehaviorFullScreenAuxiliary) != 0,
			.opaque = p.opaque,
			.hides = p.canHide || p.hidesOnDeactivate,
			.level = p.level,
			.x = p.frame.origin.x, .y = p.frame.origin.y, .w = p.frame.size.width, .h = p.frame.size.height,
		};
	FZ_UI_QUIET
}
