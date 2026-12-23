//go:build darwin && cgo

#import <QuartzCore/QuartzCore.h>
#include "native.h"
#include "form.h"

enum { fz_ui_form_resized, fz_ui_form_closed, fz_ui_form_keyed };

static const CGFloat fz_ui_form_row = 22;

@interface FZUIFlipped : NSView
@end
@implementation FZUIFlipped
- (BOOL)isFlipped {
	return YES;
}
@end

@interface FZUIForm : NSPanel <NSWindowDelegate, NSTextFieldDelegate, NSTableViewDataSource, NSTableViewDelegate>
@property(nonatomic) uint64_t ident;
@property(nonatomic, strong) NSView *page;
@property(nonatomic, strong) NSScrollView *scroll;
@property(nonatomic, strong) NSView *body;
@property(nonatomic) double top, content;
@property(nonatomic) int quiet; // changes made by Go, which it is not told about
@property(nonatomic, strong) NSMutableDictionary<NSNumber *, NSView *> *views;
@property(nonatomic, strong) NSMutableDictionary<NSNumber *, NSArray<NSString *> *> *rows;
@end

static NSFont *fz_ui_form_font(BOOL heading) {
	return heading ? [NSFont boldSystemFontOfSize:NSFont.systemFontSize + 1] : [NSFont systemFontOfSize:NSFont.systemFontSize];
}

static NSString *fz_ui_string(const char *s) { return (s ? [NSString stringWithUTF8String:s] : nil) ?: @""; }

// The view a control is changed through: the document of one that scrolls itself.
static NSView *fz_ui_inner(NSView *v) {
	return [v isKindOfClass:NSScrollView.class] ? ((NSScrollView *)v).documentView : v;
}

@implementation FZUIForm
- (BOOL)canBecomeKeyWindow {
	return YES;
}
- (BOOL)canBecomeMainWindow {
	return NO;
}
- (void)sendEvent:(NSEvent *)e {
	if (!fz_ui_drops(self.ident, e)) [super sendEvent:e];
}
- (BOOL)performKeyEquivalent:(NSEvent *)e {
	return fz_ui_drops(self.ident, e) || fz_ui_edits(self, e) || [super performKeyEquivalent:e];
}

// What input is behind an action. Tracking a click reads events without sendEvent:, and
// assistive technology acts without one, so Go decides on each action too.
- (fz_ui_cause)source {
	fz_ui_cause s = {0};
	NSEvent *e = NSApp.currentEvent;
	switch (e.type) {
	case NSEventTypeLeftMouseDown:
	case NSEventTypeLeftMouseUp:
	case NSEventTypeLeftMouseDragged:
	case NSEventTypeKeyDown:
	case NSEventTypeKeyUp:
		break;
	default:
		return s;
	}
	s.real = e.windowNumber == self.windowNumber && NSProcessInfo.processInfo.systemUptime - e.timestamp < 1;
	s.at = fz_ui_millis(e.timestamp);
	s.own = fz_ui_own_event(e.CGEvent);
	return s;
}

- (void)used:(NSButton *)b {
	if (!self.quiet) fz_ui_go_form_click(self.ident, (int)b.tag, b.state == NSControlStateValueOn, self.source);
}
// Buttons with one action and one superview are one radio group, so each group has its own.
- (void)pick0:(NSButton *)b { [self used:b]; }
- (void)pick1:(NSButton *)b { [self used:b]; }
- (void)pick2:(NSButton *)b { [self used:b]; }
- (void)pick3:(NSButton *)b { [self used:b]; }
- (void)pick4:(NSButton *)b { [self used:b]; }
- (void)pick5:(NSButton *)b { [self used:b]; }
- (void)pick6:(NSButton *)b { [self used:b]; }
- (void)pick7:(NSButton *)b { [self used:b]; }

- (void)controlTextDidChange:(NSNotification *)n {
	NSTextField *f = n.object;
	if (!self.quiet) fz_ui_go_form_edit(self.ident, (int)f.tag, (char *)f.stringValue.UTF8String, self.source);
}
- (BOOL)control:(NSControl *)c textView:(NSTextView *)v doCommandBySelector:(SEL)s {
	if (s != @selector(insertNewline:) && s != @selector(cancelOperation:)) return NO;
	fz_ui_go_form_key(self.ident, (int)c.tag, s == @selector(cancelOperation:), self.source);
	return YES;
}
- (void)cancelOperation:(id)sender {
	fz_ui_go_form_key(self.ident, 0, 1, self.source);
}

- (NSInteger)numberOfRowsInTableView:(NSTableView *)t {
	return (NSInteger)self.rows[@(t.tag)].count;
}
- (NSView *)tableView:(NSTableView *)t viewForTableColumn:(NSTableColumn *)c row:(NSInteger)row {
	NSTableCellView *cell = [t makeViewWithIdentifier:@"row" owner:self];
	if (!cell) {
		cell = [NSTableCellView new];
		cell.identifier = @"row";
		NSTextField *label = [NSTextField labelWithString:@""];
		label.lineBreakMode = NSLineBreakByTruncatingMiddle;
		label.translatesAutoresizingMaskIntoConstraints = NO;
		[cell addSubview:label];
		cell.textField = label;
		[NSLayoutConstraint activateConstraints:@[
			[label.leadingAnchor constraintEqualToAnchor:cell.leadingAnchor constant:2],
			[label.trailingAnchor constraintEqualToAnchor:cell.trailingAnchor constant:-2],
			[label.centerYAnchor constraintEqualToAnchor:cell.centerYAnchor],
		]];
	}
	NSArray<NSString *> *rows = self.rows[@(t.tag)];
	cell.textField.stringValue = row >= 0 && row < (NSInteger)rows.count ? rows[(NSUInteger)row] : @"";
	return cell;
}
- (void)tableViewSelectionDidChange:(NSNotification *)n {
	NSTableView *t = n.object;
	if (!self.quiet) fz_ui_go_form_pick(self.ident, (int)t.tag, (int)t.selectedRow, self.source);
}

- (BOOL)windowShouldClose:(NSWindow *)w {
	fz_ui_go_form_tell(self.ident, fz_ui_form_closed);
	return NO;
}
- (void)windowDidBecomeKey:(NSNotification *)n {
	fz_ui_go_form_tell(self.ident, fz_ui_form_keyed);
}
- (void)windowDidResize:(NSNotification *)n {
	[self fit];
	fz_ui_go_form_tell(self.ident, fz_ui_form_resized);
}
// Follows the keyboard into the scrolled body.
- (BOOL)makeFirstResponder:(NSResponder *)r {
	if (![super makeFirstResponder:r]) return NO;
	if ([r isKindOfClass:NSView.class] && r != self.body && [(NSView *)r isDescendantOf:self.body] &&
	    NSApp.currentEvent.type == NSEventTypeKeyDown)
		[(NSView *)r scrollRectToVisible:((NSView *)r).bounds];
	return YES;
}

- (void)fit {
	NSSize s = self.page.bounds.size;
	double view = MAX(0, s.height - self.top);
	self.scroll.frame = NSMakeRect(0, self.top, s.width, view);
	self.body.frame = NSMakeRect(0, 0, s.width, MAX(view, self.content));
}
@end

char *fz_ui_form_new(uint64_t id, const char *title, double w, double h, double minw, double minh, void **form) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = [[FZUIForm alloc]
			initWithContentRect:NSMakeRect(0, 0, w, h)
				  styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskResizable |
					    NSWindowStyleMaskNonactivatingPanel
				    backing:NSBackingStoreBuffered
				      defer:YES];
		if (!f) return fz_ui_error(@"no window");
		f.ident = id;
		f.title = fz_ui_string(title);
		f.releasedWhenClosed = NO;
		f.hidesOnDeactivate = NO;
		f.becomesKeyOnlyIfNeeded = NO;
		f.floatingPanel = NO;
		f.restorable = NO;
		f.animationBehavior = NSWindowAnimationBehaviorNone;
		f.collectionBehavior = NSWindowCollectionBehaviorMoveToActiveSpace | NSWindowCollectionBehaviorFullScreenNone;
		f.contentMinSize = NSMakeSize(minw, minh);
		[f standardWindowButton:NSWindowZoomButton].hidden = YES;
		[f standardWindowButton:NSWindowMiniaturizeButton].hidden = YES;
		f.views = [NSMutableDictionary new];
		f.rows = [NSMutableDictionary new];

		f.page = [[FZUIFlipped alloc] initWithFrame:NSMakeRect(0, 0, w, h)];
		f.scroll = [[NSScrollView alloc] initWithFrame:f.page.bounds];
		f.body = [[FZUIFlipped alloc] initWithFrame:f.page.bounds];
		f.scroll.hasVerticalScroller = YES;
		f.scroll.scrollerStyle = NSScrollerStyleOverlay; // takes no width from the layout
		f.scroll.autohidesScrollers = YES;
		f.scroll.drawsBackground = NO;
		f.scroll.documentView = f.body;
		[f.page addSubview:f.scroll];
		f.contentView = f.page;
		f.delegate = f;
		*form = (void *)CFBridgingRetain(f);
	FZ_UI_CATCH
}

static NSScrollView *fz_ui_scrolled(NSView *inside) {
	NSScrollView *s = [NSScrollView new];
	s.hasVerticalScroller = YES;
	s.scrollerStyle = NSScrollerStyleOverlay;
	s.autohidesScrollers = YES;
	s.documentView = inside;
	return s;
}

char *fz_ui_form_add(void *form, int ctl, int kind, int body, int muted, int group, const char *text, const char *name) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		const SEL picks[] = {@selector(pick0:), @selector(pick1:), @selector(pick2:), @selector(pick3:),
					    @selector(pick4:), @selector(pick5:), @selector(pick6:), @selector(pick7:)};
		NSString *title = fz_ui_string(text);
		NSView *v = nil;
		switch (kind) {
		case fz_ui_ctl_text:
		case fz_ui_ctl_heading: {
			NSTextField *l = [NSTextField wrappingLabelWithString:title];
			l.selectable = NO;
			l.font = fz_ui_form_font(kind == fz_ui_ctl_heading);
			if (muted) l.textColor = NSColor.secondaryLabelColor;
			v = l;
			break;
		}
		case fz_ui_ctl_button:
		case fz_ui_ctl_radio:
		case fz_ui_ctl_check: {
			NSButton *b;
			if (kind == fz_ui_ctl_button) {
				b = [NSButton buttonWithTitle:title target:f action:@selector(used:)];
			} else if (kind == fz_ui_ctl_check) {
				b = [NSButton checkboxWithTitle:title target:f action:@selector(used:)];
			} else {
				if (group < 0 || group > 7) return fz_ui_error(@"no such radio group");
				b = [NSButton radioButtonWithTitle:title target:f action:picks[group]];
			}
			b.font = fz_ui_form_font(NO);
			if (kind != fz_ui_ctl_button) {
				b.cell.wraps = YES;
				b.cell.lineBreakMode = NSLineBreakByWordWrapping;
			}
			b.tag = ctl;
			v = b;
			break;
		}
		case fz_ui_ctl_edit: {
			NSTextField *t = [NSTextField textFieldWithString:title];
			t.font = fz_ui_form_font(NO);
			t.automaticTextCompletionEnabled = NO;
			t.cell.scrollable = YES;
			t.usesSingleLineMode = YES;
			t.delegate = f;
			t.tag = ctl;
			v = t;
			break;
		}
		case fz_ui_ctl_list: {
			NSTableView *t = [NSTableView new];
			NSTableColumn *c = [[NSTableColumn alloc] initWithIdentifier:@"row"];
			c.resizingMask = NSTableColumnAutoresizingMask;
			[t addTableColumn:c];
			t.headerView = nil;
			t.style = NSTableViewStylePlain;
			t.rowHeight = fz_ui_form_row;
			t.intercellSpacing = NSZeroSize;
			t.allowsEmptySelection = YES;
			t.columnAutoresizingStyle = NSTableViewLastColumnOnlyAutoresizingStyle;
			t.tag = ctl;
			t.dataSource = f;
			t.delegate = f;
			NSScrollView *s = fz_ui_scrolled(t);
			s.borderType = NSBezelBorder;
			v = s;
			break;
		}
		case fz_ui_ctl_message: {
			NSTextView *t = [[NSTextView alloc] initWithFrame:NSMakeRect(0, 0, 100, 20)];
			t.editable = NO;
			t.selectable = YES;
			t.drawsBackground = NO;
			t.font = fz_ui_form_font(NO);
			t.textColor = NSColor.labelColor;
			t.textContainerInset = NSZeroSize;
			t.textContainer.lineFragmentPadding = 0;
			t.autoresizingMask = NSViewWidthSizable;
			t.string = title;
			NSScrollView *s = fz_ui_scrolled(t);
			s.drawsBackground = NO;
			v = s;
			break;
		}
		default:
			return fz_ui_error(@"no such control");
		}
		NSString *spoken = fz_ui_string(name);
		if (spoken.length) fz_ui_inner(v).accessibilityLabel = spoken;
		f.views[@(ctl)] = v;
		[body ? f.body : f.page addSubview:v];
	FZ_UI_CATCH
}

char *fz_ui_form_set(void *form, int ctl, const char *text, int hidden, int enabled, int on) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		NSView *v = f.views[@(ctl)], *in = fz_ui_inner(v);
		if (!v) return fz_ui_error(@"no such control");
		f.quiet++;
		@try {
			if (text) {
				NSString *s = fz_ui_string(text);
				if ([in isKindOfClass:NSTextView.class]) {
					if (![((NSTextView *)in).string isEqualToString:s]) ((NSTextView *)in).string = s;
				} else if ([in isKindOfClass:NSButton.class]) {
					((NSButton *)in).title = s;
				} else if ([in isKindOfClass:NSTextField.class]) {
					// Untouched when equal, which keeps the caret and text being composed.
					if (![((NSTextField *)in).stringValue isEqualToString:s]) ((NSTextField *)in).stringValue = s;
				}
			}
			if (v.hidden != (hidden != 0)) v.hidden = hidden != 0;
			if ([in isKindOfClass:NSControl.class] && ((NSControl *)in).enabled != (enabled != 0))
				((NSControl *)in).enabled = enabled != 0;
			if ([in isKindOfClass:NSButton.class])
				((NSButton *)in).state = on ? NSControlStateValueOn : NSControlStateValueOff;
		} @finally {
			f.quiet--;
		}
	FZ_UI_CATCH
}

char *fz_ui_form_rows(void *form, int ctl, const char *rows, int changed, int selected) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		NSTableView *t = (NSTableView *)fz_ui_inner(f.views[@(ctl)]);
		if (![t isKindOfClass:NSTableView.class]) return fz_ui_error(@"no such list");
		f.quiet++;
		@try {
			if (changed) {
				f.rows[@(ctl)] = [fz_ui_string(rows) componentsSeparatedByString:@"\n"];
				[t reloadData];
			}
			if (selected >= 0 && t.selectedRow != selected)
				[t selectRowIndexes:[NSIndexSet indexSetWithIndex:(NSUInteger)selected] byExtendingSelection:NO];
			else if (selected < 0 && t.selectedRow >= 0)
				[t deselectAll:nil];
		} @finally {
			f.quiet--;
		}
	FZ_UI_CATCH
}

char *fz_ui_form_place(void *form, int ctl, double x, double y, double w, double h) {
	FZ_UI_TRY
		FZ_UI_MAIN
		NSView *v = ((__bridge FZUIForm *)form).views[@(ctl)];
		if (!v) return fz_ui_error(@"no such control");
		v.frame = NSMakeRect(x, y, w, h);
		NSView *in = fz_ui_inner(v);
		if ([in isKindOfClass:NSTableView.class]) [(NSTableView *)in sizeLastColumnToFit];
	FZ_UI_CATCH
}

char *fz_ui_form_body(void *form, double top, double content) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		f.top = top;
		f.content = content;
		[f fit];
	FZ_UI_CATCH
}

void fz_ui_form_size(void *form, double *w, double *h) {
	NSSize s = ((__bridge FZUIForm *)form).page.bounds.size;
	*w = s.width;
	*h = s.height;
}

static NSString *fz_ui_text_of(NSView *in) {
	if ([in isKindOfClass:NSButton.class]) return ((NSButton *)in).title;
	if ([in isKindOfClass:NSTextView.class]) return ((NSTextView *)in).string;
	if ([in isKindOfClass:NSTextField.class]) return ((NSTextField *)in).stringValue;
	return @"";
}

static NSSize fz_ui_extent(NSView *in, double w) {
	NSFont *font = [in isKindOfClass:NSControl.class] ? ((NSControl *)in).font : nil;
	NSString *s = fz_ui_text_of(in);
	NSRect r = [s.length ? s : @" " boundingRectWithSize:NSMakeSize(w, CGFLOAT_MAX)
						    options:NSStringDrawingUsesLineFragmentOrigin
						 attributes:@{NSFontAttributeName : font ?: fz_ui_form_font(NO)}];
	return NSMakeSize(ceil(r.size.width), ceil(r.size.height));
}

double fz_ui_form_width(void *form, int ctl) {
	double w = 0;
	@autoreleasepool { @try {
		w = fz_ui_extent(fz_ui_inner(((__bridge FZUIForm *)form).views[@(ctl)]), CGFLOAT_MAX).width;
	FZ_UI_QUIET
	return w;
}

double fz_ui_form_height(void *form, int ctl, double w) {
	double h = 0;
	@autoreleasepool { @try {
		NSView *in = fz_ui_inner(((__bridge FZUIForm *)form).views[@(ctl)]);
		if ([in isKindOfClass:NSTextField.class])
			h = ceil([((NSTextField *)in).cell cellSizeForBounds:NSMakeRect(0, 0, w, CGFLOAT_MAX)].height);
		else
			h = fz_ui_extent(in, w).height;
	FZ_UI_QUIET
	return h;
}

void fz_ui_form_metrics(double *line, double *row) {
	@autoreleasepool { @try {
		NSFont *font = fz_ui_form_font(NO);
		*line = ceil(font.ascender - font.descender + font.leading);
		*row = fz_ui_form_row;
	FZ_UI_QUIET
}

void fz_ui_form_focus(void *form, int ctl) {
	@autoreleasepool { @try {
		FZUIForm *f = (__bridge FZUIForm *)form;
		[f makeFirstResponder:fz_ui_inner(f.views[@(ctl)])];
	FZ_UI_QUIET
}

char *fz_ui_form_show(void *form, int key, int center, int *visible, int *number) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		if (center) {
			NSRect work = (NSScreen.screens.firstObject ?: NSScreen.mainScreen).visibleFrame;
			NSRect r = f.frame;
			r.size.height = MIN(r.size.height, work.size.height);
			r.origin.x = round(NSMidX(work) - r.size.width / 2);
			r.origin.y = round(NSMidY(work) - r.size.height / 2);
			[f setFrame:r display:NO];
		}
		if (key) [f makeKeyAndOrderFront:nil];
		[f orderFrontRegardless]; // fazai is not the active app
		[CATransaction flush];
		*visible = f.visible;
		*number = (int)f.windowNumber;
	FZ_UI_CATCH
}

char *fz_ui_form_hide(void *form, int *visible, int *key) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		[f orderOut:nil];
		[CATransaction flush];
		*visible = f.visible;
		*key = f.keyWindow;
	FZ_UI_CATCH
}

int fz_ui_form_is_key(void *form) { return ((__bridge FZUIForm *)form).keyWindow; }

void fz_ui_form_free(void *form) {
	@autoreleasepool { @try {
		FZUIForm *f = CFBridgingRelease(form);
		f.quiet++;
		f.delegate = nil;
		[f orderOut:nil];
		for (NSView *v in f.views.allValues) {
			NSView *in = fz_ui_inner(v);
			if ([in isKindOfClass:NSTableView.class]) {
				((NSTableView *)in).delegate = nil;
				((NSTableView *)in).dataSource = nil;
			} else if ([in isKindOfClass:NSTextField.class]) {
				((NSTextField *)in).delegate = nil;
			} else if ([in isKindOfClass:NSButton.class]) {
				((NSButton *)in).target = nil;
			}
		}
		[f close];
	FZ_UI_QUIET
}

void fz_ui_form_act(void *form, int ctl, const char *text, int row) {
	@autoreleasepool { @try {
		FZUIForm *f = (__bridge FZUIForm *)form;
		NSView *in = fz_ui_inner(f.views[@(ctl)]);
		if ([in isKindOfClass:NSButton.class]) {
			// What performClick: does, without its flash.
			NSButton *b = (NSButton *)in;
			if (!b.enabled) return;
			[b.cell setNextState];
			[b sendAction:b.action to:b.target];
		} else if ([in isKindOfClass:NSTableView.class]) {
			[(NSTableView *)in selectRowIndexes:[NSIndexSet indexSetWithIndex:(NSUInteger)row] byExtendingSelection:NO];
		} else if ([in isKindOfClass:NSTextField.class]) {
			((NSTextField *)in).stringValue = fz_ui_string(text);
			[f controlTextDidChange:[NSNotification notificationWithName:NSControlTextDidChangeNotification object:in]];
		}
	FZ_UI_QUIET
}

char *fz_ui_form_draw(void *form, double w, double h, int dark, uint8_t *bgra, int pw, int ph) {
	FZ_UI_TRY
		FZ_UI_MAIN
		FZUIForm *f = (__bridge FZUIForm *)form;
		f.appearance = [NSAppearance appearanceNamed:dark ? NSAppearanceNameDarkAqua : NSAppearanceNameAqua];
		[f setContentSize:NSMakeSize(w, h)];
		[f.page layoutSubtreeIfNeeded];
		return fz_ui_view_draw(f.page, bgra, pw, ph);
	FZ_UI_CATCH
}
