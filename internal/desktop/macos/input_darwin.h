#pragma once
#include <stdbool.h>
#include <stdint.h>

// The mark every event carries. Set once, before anything else.
void fz_input_set_tag(int64_t tag);

// Functions that can fail return NULL, or a static description of what went wrong.

enum { FZ_INPUT_MOVE, FZ_INPUT_BUTTON, FZ_INPUT_WHEEL, FZ_INPUT_KEY, FZ_INPUT_TEXT };

#define FZ_INPUT_TEXT_UNITS 20
#define FZ_INPUT_KEY_CODES 128
#define FZ_INPUT_LAYOUT_UNITS (2 * 4 * FZ_INPUT_KEY_CODES)
#define FZ_INPUT_MAX_DISPLAYS 32

typedef struct {
	int32_t kind;
	bool down;
	double x, y;
	int32_t button;
	int32_t clicks;
	int32_t dx, dy;
	uint16_t key;
	uint64_t flags;
	uint16_t text[FZ_INPUT_TEXT_UNITS];
	int32_t text_len;
} fz_input_event;

// What macOS would deliver for an fz_input_event.
typedef struct {
	uint32_t type;
	int64_t pid, tag;
	double x, y;
	int64_t button, clicks;
	int64_t key;
	uint64_t flags;
	int64_t dx, dy;
	uint16_t text[64];
	int32_t text_len;
} fz_input_built;

typedef struct { double x, y, w, h; } fz_input_rect;

// Builds every event, then posts them in order. Nothing is posted unless all could be built.
const char *fz_input_post(const fz_input_event *evs, int n, int *posted);

// Builds an event and reads it back without posting it, for tests.
const char *fz_input_build(const fz_input_event *ev, fz_input_built *out);

const char *fz_input_pointer(double *x, double *y);
const char *fz_input_displays(fz_input_rect *out, int *n);

// Fills out, [layer][extra][code], from a keyboard layout; NULL means the current one. Text Input
// Sources must be used on the main thread, so elsewhere this waits for the main run loop.
const char *fz_input_layout(const char *layout_id, uint16_t *out);

// What the shared event source does to the user's own events. Only read, for tests.
void fz_input_source(double *suppression, uint32_t *after_event, uint32_t *during_drag);
