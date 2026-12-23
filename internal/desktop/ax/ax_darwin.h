#pragma once
#include <stdbool.h>
#include <stdint.h>

// An owned AXUIElementRef as a number, so Go can compare and store it. 0 is none.
typedef uintptr_t fz_ax_ref;

// Every function that returns int returns an AXError, or FZ_AX_EXCEPTION when an Objective-C
// exception was caught. Strings are malloc'ed UTF-8, cut to a fixed length, or NULL.
#define FZ_AX_EXCEPTION 1

// Boolean attributes an element may not have.
enum { FZ_AX_ABSENT = 0, FZ_AX_NO = 1, FZ_AX_YES = 2 };

typedef struct {
	char *role, *subrole, *role_desc;
	char *title, *desc, *help, *placeholder;
	bool secure_known;       // the element said what it is, so secure fields can be told apart
	bool protected_content;
	int enabled, focused, selected, minimized, disclosing, expanded;
	double x, y, w, h; // all 0 when unknown
} fz_ax_attrs;

typedef struct {
	fz_ax_ref ref;
	char *title;
	double x, y, w, h;
	bool minimized, focused, main;
} fz_ax_window;

// Passive. Never prompts.
bool fz_ax_trusted(void);

// Reads. Each waits at most the messaging timeout for each exchange with the application.
int fz_ax_read_attrs(fz_ax_ref e, fz_ax_attrs *out);
void fz_ax_free_attrs(fz_ax_attrs *a);
int fz_ax_title_element(fz_ax_ref e, fz_ax_ref *out);
int fz_ax_actions(fz_ax_ref e, char **lines); // one per line
int fz_ax_settable(fz_ax_ref e, const char *attr, bool *out);
int fz_ax_value(fz_ax_ref e, char **text, double *number, bool *is_number, bool *is_protected);
int fz_ax_children(fz_ax_ref e, const char *attr, int max, fz_ax_ref *out, int *n);
int fz_ax_windows(int pid, int max, fz_ax_window *out, int *n);
int fz_ax_menu_bar(int pid, fz_ax_ref *out);
int fz_ax_app_flag(int pid, const char *attr, bool *out);
int fz_ax_frontmost(void); // a pid, 0 when unknown
void fz_ax_release(fz_ax_ref e);

// Effects in another application.
int fz_ax_perform(fz_ax_ref e, const char *action);
int fz_ax_set_bool(fz_ax_ref e, const char *attr, bool v);
int fz_ax_set_text(fz_ax_ref e, const char *utf8, int len);
int fz_ax_set_app_flag(int pid, const char *attr, bool v);
bool fz_ax_activate(int pid);
