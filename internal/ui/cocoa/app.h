#ifndef FZ_UI_APP_H
#define FZ_UI_APP_H
#include <stddef.h>
#include <stdint.h>

// Every function returning char * returns NULL on success or a message the caller frees. All but
// fz_ui_signal, fz_ui_uptime and fz_ui_windows belong to the main thread.

int fz_ui_on_main(void);
uint64_t fz_ui_uptime(void);

// Makes the application (no Dock icon) and its wake source and timer. Nothing is shown. A faceless
// one may never show anything nor become active, which is what tests run.
char *fz_ui_app_start(int faceless);
// Runs events until fz_ui_app_stop.
char *fz_ui_app_run(void);
void fz_ui_app_stop(void);
void fz_ui_app_finish(void);
// Has fz_ui_go_wake called, once for any number of signals. Does nothing before start and after
// finish.
void fz_ui_signal(void);
// Has fz_ui_go_timer called once after seconds; negative disarms.
char *fz_ui_timer(double seconds);

typedef struct {
	uint32_t display;
	// AppKit points: y up from the main display's bottom edge.
	double x, y, w, h;     // the whole display
	double vx, vy, vw, vh; // without the menu bar and the Dock
	double top, left, bottom, right; // covered by the camera housing
	double scale;
	int fps;
} fz_ui_screen;
// Fills up to max displays, the main one first.
char *fz_ui_screens(fz_ui_screen *out, int max, int *count);

typedef struct {
	int number, level;
} fz_ui_window;
// This process's windows on screen now, as the window server has them. count may exceed max.
char *fz_ui_windows(fz_ui_window *out, int max, int *count);

#endif
