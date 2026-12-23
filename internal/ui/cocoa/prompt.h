#ifndef FZ_UI_PROMPT_H
#define FZ_UI_PROMPT_H
#include <stdint.h>

// The panel to type a request in: one field on a dark plate. It takes the keyboard without
// activating fazai, so the app in front stays in front. Main thread only; functions returning
// char * follow app.h.

typedef struct {
	uint32_t plate, border, text, muted; // 0xRRGGBB
	double radius, inset, size;                  // points
} fz_ui_prompt_look;

char *fz_ui_prompt_new(uint64_t id, const char *placeholder, const char *name, fz_ui_prompt_look look, void **prompt);
// Shows the panel at a rectangle in desktop points; key also gives it the keyboard.
char *fz_ui_prompt_show(void *prompt, double x, double y, double w, double h, int key, int *visible, int *number);
char *fz_ui_prompt_hide(void *prompt, int *visible, int *key);
int fz_ui_prompt_is_key(void *prompt);
char *fz_ui_prompt_clear(void *prompt);
void fz_ui_prompt_free(void *prompt);

// For tests, which never show it: types text and presses Return or Esc.
void fz_ui_prompt_type(void *prompt, const char *text, int escape);
// Draws the panel's content into w x h premultiplied BGRA pixels.
char *fz_ui_prompt_draw(void *prompt, double pw, double ph, uint8_t *bgra, int w, int h);

#endif
