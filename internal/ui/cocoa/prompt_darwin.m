//go:build darwin && cgo

#import <QuartzCore/QuartzCore.h>
#include "native.h"
#include "prompt.h"

@interface FZUIPrompt : NSPanel <NSTextFieldDelegate, NSWindowDelegate>
@property(nonatomic) uint64_t ident;
@property(nonatomic, strong) NSTextField *field;
@property(nonatomic) double inset;
@end

@implementation FZUIPrompt
- (BOOL)canBecomeKeyWindow {
	return YES;
}
- (BOOL)canBecomeMainWindow {
	return NO;
}
- (NSRect)constrainFrameRect:(NSRect)r toScreen:(NSScreen *)s {
	return r;
}
- (void)sendEvent:(NSEvent *)e {
	if (!fz_ui_drops(self.ident, e)) [super sendEvent:e];
}
- (BOOL)performKeyEquivalent:(NSEvent *)e {
	return fz_ui_drops(self.ident, e) || fz_ui_edits(self, e) || [super performKeyEquivalent:e];
}
- (void)performClose:(id)sender {
	fz_ui_go_prompt(self.ident, NULL);
}
- (void)windowDidResignKey:(NSNotification *)n {
	fz_ui_go_prompt(self.ident, NULL);
}
// Return and Esc, once an input method composing text had its turn with them.
- (BOOL)control:(NSControl *)c textView:(NSTextView *)v doCommandBySelector:(SEL)s {
	if (s == @selector(insertNewline:)) {
		fz_ui_go_prompt(self.ident, (char *)v.string.UTF8String);
		return YES;
	}
	if (s == @selector(cancelOperation:)) {
		fz_ui_go_prompt(self.ident, NULL);
		return YES;
	}
	return NO;
}
- (void)place:(NSSize)size {
	NSSize f = self.field.fittingSize;
	self.contentView.frame = NSMakeRect(0, 0, size.width, size.height);
	self.field.frame = NSMakeRect(self.inset, round((size.height - f.height) / 2), size.width - 2 * self.inset, f.height);
}
@end

static NSColor *fz_ui_color(uint32_t rgb) {
	return [NSColor colorWithSRGBRed:((rgb >> 16) & 0xff) / 255.0
				   green:((rgb >> 8) & 0xff) / 255.0
				    blue:(rgb & 0xff) / 255.0
				   alpha:1];
}

char *fz_ui_prompt_new(uint64_t id, const char *placeholder, const char *name, fz_ui_prompt_look look, void **prompt) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPrompt *p = [[FZUIPrompt alloc]
			initWithContentRect:NSMakeRect(0, 0, 100, 40)
				  styleMask:NSWindowStyleMaskBorderless | NSWindowStyleMaskNonactivatingPanel
				    backing:NSBackingStoreBuffered
				      defer:YES];
		if (!p) return fz_ui_error(@"no panel");
		p.ident = id;
		p.inset = look.inset;
		p.releasedWhenClosed = NO;
		p.opaque = NO;
		p.backgroundColor = NSColor.clearColor;
		p.hasShadow = YES;
		p.hidesOnDeactivate = NO;
		p.becomesKeyOnlyIfNeeded = NO;
		p.animationBehavior = NSWindowAnimationBehaviorNone;
		p.title = [NSString stringWithUTF8String:name] ?: @"fazai";
		p.appearance = [NSAppearance appearanceNamed:NSAppearanceNameDarkAqua];
		p.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorFullScreenAuxiliary |
				       NSWindowCollectionBehaviorStationary | NSWindowCollectionBehaviorIgnoresCycle;
		p.level = NSStatusWindowLevel + 2;
		p.delegate = p;

		NSView *plate = [NSView new];
		plate.wantsLayer = YES;
		plate.layer.backgroundColor = fz_ui_color(look.plate).CGColor;
		plate.layer.borderColor = fz_ui_color(look.border).CGColor;
		plate.layer.borderWidth = 1;
		plate.layer.cornerRadius = look.radius;
		p.contentView = plate;

		NSTextField *f = [NSTextField textFieldWithString:@""];
		f.font = [NSFont systemFontOfSize:look.size];
		f.textColor = fz_ui_color(look.text);
		f.drawsBackground = NO;
		f.bordered = NO;
		f.focusRingType = NSFocusRingTypeNone;
		f.usesSingleLineMode = YES;
		f.lineBreakMode = NSLineBreakByClipping;
		f.cell.scrollable = YES;
		f.automaticTextCompletionEnabled = NO;
		f.placeholderAttributedString = [[NSAttributedString alloc]
			initWithString:[NSString stringWithUTF8String:placeholder] ?: @""
			    attributes:@{NSForegroundColorAttributeName : fz_ui_color(look.muted), NSFontAttributeName : f.font}];
		f.accessibilityLabel = p.title;
		f.delegate = p;
		p.field = f;
		[plate addSubview:f];
		p.initialFirstResponder = f;
		*prompt = (void *)CFBridgingRetain(p);
	FZ_UI_CATCH
}

char *fz_ui_prompt_show(void *prompt, double x, double y, double w, double h, int key, int *visible, int *number) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPrompt *p = (__bridge FZUIPrompt *)prompt;
		[p setFrame:fz_ui_flip(x, y, w, h) display:NO];
		[p place:NSMakeSize(w, h)];
		if (key) [p makeKeyAndOrderFront:nil];
		[p orderFrontRegardless]; // fazai is not the active app
		if (key) [p makeFirstResponder:p.field];
		[CATransaction flush];
		*visible = p.visible;
		*number = (int)p.windowNumber;
	FZ_UI_CATCH
}

char *fz_ui_prompt_hide(void *prompt, int *visible, int *key) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPrompt *p = (__bridge FZUIPrompt *)prompt;
		// Losing the keyboard here is not the user leaving.
		p.delegate = nil;
		[p orderOut:nil];
		p.delegate = p;
		[CATransaction flush];
		*visible = p.visible;
		*key = p.keyWindow;
	FZ_UI_CATCH
}

int fz_ui_prompt_is_key(void *prompt) { return ((__bridge FZUIPrompt *)prompt).keyWindow; }

char *fz_ui_prompt_clear(void *prompt) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPrompt *p = (__bridge FZUIPrompt *)prompt;
		[p.field abortEditing];
		p.field.stringValue = @"";
	FZ_UI_CATCH
}

void fz_ui_prompt_free(void *prompt) {
	@autoreleasepool { @try {
		FZUIPrompt *p = CFBridgingRelease(prompt);
		p.delegate = nil;
		p.field.delegate = nil;
		[p orderOut:nil];
		[p close];
	FZ_UI_QUIET
}

void fz_ui_prompt_type(void *prompt, const char *text, int escape) {
	@autoreleasepool { @try {
		FZUIPrompt *p = (__bridge FZUIPrompt *)prompt;
		NSTextView *v = [NSTextView new];
		v.string = [NSString stringWithUTF8String:text] ?: @"";
		[p control:p.field textView:v doCommandBySelector:escape ? @selector(cancelOperation:) : @selector(insertNewline:)];
	FZ_UI_QUIET
}

char *fz_ui_view_draw(NSView *v, uint8_t *bgra, int w, int h) {
	CGColorSpaceRef space = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
	CGContextRef c = CGBitmapContextCreate(bgra, (size_t)w, (size_t)h, 8, (size_t)w * 4, space,
					       (CGBitmapInfo)kCGImageAlphaPremultipliedFirst | kCGBitmapByteOrder32Little);
	CGColorSpaceRelease(space);
	if (!c) return fz_ui_error(@"no bitmap to draw into");
	CGContextScaleCTM(c, w / v.bounds.size.width, h / v.bounds.size.height);
	NSBitmapImageRep *rep = [v bitmapImageRepForCachingDisplayInRect:v.bounds];
	[v cacheDisplayInRect:v.bounds toBitmapImageRep:rep];
	CGContextDrawImage(c, NSRectToCGRect(v.bounds), rep.CGImage);
	CGContextRelease(c);
	return NULL;
}

char *fz_ui_prompt_draw(void *prompt, double pw, double ph, uint8_t *bgra, int w, int h) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIPrompt *p = (__bridge FZUIPrompt *)prompt;
		[p place:NSMakeSize(pw, ph)];
		return fz_ui_view_draw(p.contentView, bgra, w, h);
	FZ_UI_CATCH
}
