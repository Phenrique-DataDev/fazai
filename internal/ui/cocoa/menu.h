#ifndef FZ_UI_MENU_H
#define FZ_UI_MENU_H
#include <stddef.h>
#include <stdint.h>

// The menu bar item and its menu. Main thread only; functions returning char * follow app.h.

// Makes the menu, empty and nowhere. It asks fz_ui_go_menu_fill for its items whenever it is
// about to open; without any it does not open.
char *fz_ui_menu_new(uint64_t id, void **menu);
// Adds an item, from inside fz_ui_go_menu_fill. Choosing it reports tag.
char *fz_ui_menu_add(void *menu, int tag, const char *label, int enabled, int checked);
// Closes the menu at once if it is open. Nothing is chosen.
void fz_ui_menu_cancel(void *menu);
void fz_ui_menu_free(void *menu);

// For tests, which never open it: fills the menu, counts its items and chooses one.
int fz_ui_menu_filled(void *menu);
void fz_ui_menu_choose(void *menu, int index);

// Puts an item that opens the menu in the menu bar.
char *fz_ui_status_new(void *menu, void **item);
// Shows square premultiplied BGRA images of small and large pixels a side, at points a side.
char *fz_ui_status_icon(void *item, const uint8_t *small, size_t ns, const uint8_t *large, size_t nl, double points,
			const char *title);
void fz_ui_status_free(void *item);

#endif
