#ifndef FZ_UI_HOTKEY_H
#define FZ_UI_HOTKEY_H
#include <stdint.h>

// System-wide shortcuts. Main thread only; functions returning char * follow app.h.

// Has fz_ui_go_hotkey called with id when the key is pressed. code is a virtual key and mods are
// Carbon's modifier bits.
char *fz_ui_hotkey_new(uint32_t id, uint32_t code, uint32_t mods, void **key);
char *fz_ui_hotkey_free(void *key);
// Whether macOS itself has the shortcut and it is on. Only reads.
int fz_ui_hotkey_taken(uint32_t code, uint32_t mods);

#endif
