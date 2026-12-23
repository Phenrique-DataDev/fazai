//go:build darwin && cgo

#include "native.h"
#include "menu.h"
#include "text.h"

@interface FZUIMenu : NSMenu <NSMenuDelegate>
@property(nonatomic) uint64_t ident;
@end

@implementation FZUIMenu
- (void)menuNeedsUpdate:(NSMenu *)menu {
	[self removeAllItems];
	NSEvent *e = NSApp.currentEvent;
	fz_ui_go_menu_fill(self.ident, fz_ui_millis(e.timestamp), fz_ui_own_event(e.CGEvent));
}
- (void)menuWillOpen:(NSMenu *)menu {
	fz_ui_go_menu_up(self.ident, 1);
}
- (void)menuDidClose:(NSMenu *)menu {
	fz_ui_go_menu_up(self.ident, 0);
}
- (void)choose:(NSMenuItem *)item {
	NSEvent *e = NSApp.currentEvent;
	fz_ui_go_menu_choose(self.ident, (int)item.tag, fz_ui_own_event(e.CGEvent));
}
@end

char *fz_ui_menu_new(uint64_t id, void **menu) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIMenu *m = [[FZUIMenu alloc] initWithTitle:@"fazai"];
		m.ident = id;
		m.autoenablesItems = NO;
		m.delegate = m;
		*menu = (void *)CFBridgingRetain(m);
	FZ_UI_CATCH
}

char *fz_ui_menu_add(void *menu, int tag, const char *label, int enabled, int checked) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIMenu *m = (__bridge FZUIMenu *)menu;
		NSString *title = [NSString stringWithUTF8String:label];
		if (!title) return fz_ui_error(@"a menu label is not UTF-8");
		NSMenuItem *i = [[NSMenuItem alloc] initWithTitle:title action:@selector(choose:) keyEquivalent:@""];
		i.target = m;
		i.tag = tag;
		i.enabled = enabled != 0;
		i.state = checked ? NSControlStateValueOn : NSControlStateValueOff;
		[m addItem:i];
	FZ_UI_CATCH
}

void fz_ui_menu_cancel(void *menu) {
	@autoreleasepool { @try {
		[(__bridge FZUIMenu *)menu cancelTrackingWithoutAnimation];
	FZ_UI_QUIET
}

void fz_ui_menu_free(void *menu) {
	@autoreleasepool { @try {
		FZUIMenu *m = CFBridgingRelease(menu);
		m.delegate = nil;
		m.ident = 0;
		[m cancelTrackingWithoutAnimation];
		[m removeAllItems];
	FZ_UI_QUIET
}

int fz_ui_menu_filled(void *menu) {
	int n = 0;
	@autoreleasepool { @try {
		FZUIMenu *m = (__bridge FZUIMenu *)menu;
		[m menuNeedsUpdate:m];
		n = (int)m.numberOfItems;
	FZ_UI_QUIET
	return n;
}

void fz_ui_menu_choose(void *menu, int index) {
	@autoreleasepool { @try {
		FZUIMenu *m = (__bridge FZUIMenu *)menu;
		// Unlike performActionForItemAtIndex:, this flashes nothing in the menu bar.
		NSMenuItem *i = [m itemAtIndex:index];
		if (i.enabled) [m choose:i];
	FZ_UI_QUIET
}

char *fz_ui_status_new(void *menu, void **item) {
	FZ_UI_TRY
		FZ_UI_MAIN
		NSStatusItem *s = [NSStatusBar.systemStatusBar statusItemWithLength:NSSquareStatusItemLength];
		if (!s.button) return fz_ui_error(@"no room in the menu bar");
		s.menu = (__bridge FZUIMenu *)menu;
		*item = (void *)CFBridgingRetain(s);
	FZ_UI_CATCH
}

static char *fz_ui_add_image(NSImage *to, const uint8_t *bgra, size_t side, double points) {
	void *img = NULL;
	char *err = fz_ui_image_new(bgra, side, side, &img);
	if (err) return err;
	NSBitmapImageRep *rep = [[NSBitmapImageRep alloc] initWithCGImage:(CGImageRef)img];
	fz_ui_image_free(img);
	rep.size = NSMakeSize(points, points);
	[to addRepresentation:rep];
	return NULL;
}

char *fz_ui_status_icon(void *item, const uint8_t *small, size_t ns, const uint8_t *large, size_t nl, double points,
			const char *title) {
	FZ_UI_TRY
		FZ_UI_MAIN
		NSImage *image = [[NSImage alloc] initWithSize:NSMakeSize(points, points)];
		char *err = fz_ui_add_image(image, small, ns, points);
		if (!err) err = fz_ui_add_image(image, large, nl, points);
		if (err) return err;
		// The state is in the colours, so not a template the menu bar would repaint.
		image.template = NO;
		NSString *name = [NSString stringWithUTF8String:title] ?: @"fazai";
		image.accessibilityDescription = name;
		NSStatusBarButton *b = ((__bridge NSStatusItem *)item).button;
		b.image = image;
		b.imageScaling = NSImageScaleNone;
		b.accessibilityLabel = name;
	FZ_UI_CATCH
}

void fz_ui_status_free(void *item) {
	@autoreleasepool { @try {
		NSStatusItem *s = CFBridgingRelease(item);
		s.menu = nil;
		[NSStatusBar.systemStatusBar removeStatusItem:s];
	FZ_UI_QUIET
}
