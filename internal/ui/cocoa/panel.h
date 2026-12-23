#ifndef FZ_UI_PANEL_H
#define FZ_UI_PANEL_H
#include <stddef.h>
#include <stdint.h>

// A borderless panel that never takes the keyboard or activates fazai, on every Space and over
// full-screen apps. Main thread only; functions returning char * follow app.h.

// Makes a hidden panel. A passive one never takes input; an interactive one, a level above it,
// reports its input under id.
char *fz_ui_panel_new(int interactive, uint64_t id, void **panel);
// Copies w x h premultiplied BGRA pixels into the panel, at a rectangle in desktop points.
char *fz_ui_panel_present(void *panel, const uint8_t *bgra, size_t w, size_t h, double x, double y, double pw, double ph);
// Orders the panel in or out and reads back its state and window number.
char *fz_ui_panel_show(void *panel, int on, int *visible, int *number);
// Makes the panel ignore the mouse, or take it, and reads it back.
char *fz_ui_panel_ignore(void *panel, int on, int *ignores);
// Whether a click at the panel's centre would land on it, as the window server has it now.
char *fz_ui_panel_hit(void *panel, int *hit);
void fz_ui_panel_free(void *panel);

typedef struct {
	int visible, key, main, ignores, everywhere, fullscreen, opaque, hides;
	long level;
	double x, y, w, h; // AppKit points
} fz_ui_panel_state;
void fz_ui_panel_read(void *panel, fz_ui_panel_state *out);

#endif
