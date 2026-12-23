#ifndef FZ_UI_FORM_H
#define FZ_UI_FORM_H
#include <stdint.h>

// A titled window of native controls that takes the keyboard without activating fazai. Go decides
// where every control goes and what it shows. Lengths are points, y down from the top left of the
// window's content or, for a control in the scrolled body, of the body. Main thread only;
// functions returning char * follow app.h.

enum {
	fz_ui_ctl_text,
	fz_ui_ctl_heading,
	fz_ui_ctl_button,
	fz_ui_ctl_radio,
	fz_ui_ctl_check,
	fz_ui_ctl_edit,
	fz_ui_ctl_list,
	fz_ui_ctl_message, // read-only text that scrolls
};

char *fz_ui_form_new(uint64_t id, const char *title, double w, double h, double minw, double minh, void **form);
// Adds a control. group tells radio groups apart, from 0 to 7; name is for assistive technology.
char *fz_ui_form_add(void *form, int ctl, int kind, int body, int muted, int group, const char *text, const char *name);
// Changes a control; text NULL leaves its text alone.
char *fz_ui_form_set(void *form, int ctl, const char *text, int hidden, int enabled, int on);
// Fills a list with rows separated by newlines and selects one, or none with -1.
char *fz_ui_form_rows(void *form, int ctl, const char *rows, int changed, int selected);
char *fz_ui_form_place(void *form, int ctl, double x, double y, double w, double h);
// Sets where the scrolled body starts and how tall its content is.
char *fz_ui_form_body(void *form, double top, double content);
void fz_ui_form_size(void *form, double *w, double *h);
double fz_ui_form_width(void *form, int ctl);
double fz_ui_form_height(void *form, int ctl, double w);
void fz_ui_form_metrics(double *line, double *row);
void fz_ui_form_focus(void *form, int ctl);

// key also gives it the keyboard; center puts it in the middle of the main display's work area.
char *fz_ui_form_show(void *form, int key, int center, int *visible, int *number);
char *fz_ui_form_hide(void *form, int *visible, int *key);
int fz_ui_form_is_key(void *form);
void fz_ui_form_free(void *form);

// For tests, which never show it.
void fz_ui_form_act(void *form, int ctl, const char *text, int row);
char *fz_ui_form_draw(void *form, double w, double h, int dark, uint8_t *bgra, int pw, int ph);

#endif
