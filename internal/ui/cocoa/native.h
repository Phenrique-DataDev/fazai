#ifndef FZ_UI_NATIVE_H
#define FZ_UI_NATIVE_H
#import <AppKit/AppKit.h>
#include <stdint.h>

// Messages for Go, malloc'd.
char *fz_ui_error(NSString *what);
char *fz_ui_exception(NSException *e);

// The body of every entry point: no exception and no autoreleased object leaves it.
#define FZ_UI_TRY @autoreleasepool { @try {
#define FZ_UI_CATCH } @catch (NSException *e) { return fz_ui_exception(e); } } return NULL;
// The body of an entry point or callback with nobody to tell.
#define FZ_UI_QUIET } @catch (NSException *e) { NSLog(@"fazai: %@: %@", e.name, e.reason); } }

// AppKit objects are only touched on the main thread.
#define FZ_UI_MAIN if (!NSThread.isMainThread) return fz_ui_error(@"not on the main thread");

// Milliseconds since startup, on the clock events are stamped with.
uint64_t fz_ui_millis(NSTimeInterval stamp);
// Whether this process made the event: fazai's own injected input.
int fz_ui_own_event(CGEventRef event);
// Desktop points (origin at the main display's top left, y down) to AppKit's and back.
NSRect fz_ui_flip(double x, double y, double w, double h);

// Go, called on the main thread.
extern void fz_ui_go_wake(void);
extern void fz_ui_go_timer(void);
extern void fz_ui_go_screens(void);
extern void fz_ui_go_quit(void);
extern void fz_ui_go_pointer(uint64_t panel, int kind, double x, double y, double wheel, uint64_t at, int own);
extern void fz_ui_go_menu_fill(uint64_t menu, uint64_t at, int own);
extern void fz_ui_go_menu_up(uint64_t menu, int up);
extern void fz_ui_go_menu_choose(uint64_t menu, int tag, int own);
extern void fz_ui_go_hotkey(uint32_t id, uint64_t at, int own);
// Whether a window that takes the keyboard may handle an event. secondary is a click that would
// open a menu, which no guard covers.
extern int fz_ui_go_input(uint64_t window, int secondary, uint64_t at, int own);
// The prompt was sent with text, or left when NULL.
extern void fz_ui_go_prompt(uint64_t prompt, char *text);

// The input behind an action in a form: real is a recent click or key in its own window.
typedef struct {
	int real, own;
	uint64_t at;
} fz_ui_cause;
extern void fz_ui_go_form_click(uint64_t form, int ctl, int on, fz_ui_cause from);
extern void fz_ui_go_form_edit(uint64_t form, int ctl, char *text, fz_ui_cause from);
extern void fz_ui_go_form_pick(uint64_t form, int ctl, int row, fz_ui_cause from);
extern void fz_ui_go_form_key(uint64_t form, int ctl, int escape, fz_ui_cause from);
extern void fz_ui_go_form_tell(uint64_t form, int what);

// For a window that takes the keyboard: whether to drop an event before AppKit sees it, and
// whether a key was one of the usual editing shortcuts, now done.
BOOL fz_ui_drops(uint64_t window, NSEvent *e);
BOOL fz_ui_edits(NSWindow *w, NSEvent *e);
// Draws a view that is on no screen into w x h premultiplied BGRA pixels.
char *fz_ui_view_draw(NSView *v, uint8_t *bgra, int w, int h);

#endif
