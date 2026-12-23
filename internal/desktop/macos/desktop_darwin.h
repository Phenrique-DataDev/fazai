#pragma once
#include <stdbool.h>
#include <stdint.h>

// Strings are malloc'ed UTF-8 or NULL, and belong to the caller.

typedef struct { bool on_console, locked; } fz_desktop_session;

typedef struct {
	uint32_t id, mirrors;
	bool main;
	double x, y, w, h;     // global points
	double mode_w, pixel_w; // the current mode, 0 when unknown
	char *uuid;
} fz_desktop_display;

enum { FZ_DESKTOP_MAX_DISPLAYS = 32 };

typedef struct {
	bool known; // the main thread answered
	int front;
	int n;
	uint32_t ids[FZ_DESKTOP_MAX_DISPLAYS];
	char *names[FZ_DESKTOP_MAX_DISPLAYS];
} fz_desktop_main;

typedef struct {
	uint32_t id;
	int pid, layer;
	double alpha, x, y, w, h;
	bool on_screen;
	char *title, *owner;
} fz_desktop_window;

typedef struct {
	char *bundle, *path;
	int policy; // NSApplicationActivationPolicy, -1 when macOS doesn't track the process
} fz_desktop_app;

// Passive: none of these prompts or changes anything.
fz_desktop_session fz_desktop_read_session(void);
bool fz_desktop_screen_allowed(void);
bool fz_desktop_ax_allowed(void);
bool fz_desktop_listen_allowed(void);
int fz_desktop_displays(fz_desktop_display *out, int max); // the count, -1 on failure
void fz_desktop_main_facts(double wait_seconds, fz_desktop_main *out);
fz_desktop_app fz_desktop_app_info(int pid);
int fz_desktop_windows(bool on_screen, int max, fz_desktop_window **out); // the count, -1 failed, -2 over max

// These show a system prompt.
void fz_desktop_request_screen(void);
void fz_desktop_request_ax(void);
void fz_desktop_request_listen(void);

// Starts a capture. The answer comes to fzDesktopCaptured on a thread of macOS, exactly once, unless
// macOS loses it. Call it only when fz_desktop_screen_allowed: otherwise macOS prompts.
void fz_desktop_capture(uint64_t token, uint32_t display, double x, double y, double w, double h,
	int pixel_w, int pixel_h);
enum { FZ_CAPTURE_DENIED = 1, FZ_CAPTURE_NO_DISPLAY = 2, FZ_CAPTURE_FAILED = 3 };

// Draws an image into w by h opaque RGBA pixels. 0 on success, 1 when its size is another, 2 on
// failure.
int fz_desktop_image_draw(uintptr_t image, uint8_t *pix, int w, int h, int stride);
void fz_desktop_image_release(uintptr_t image);
