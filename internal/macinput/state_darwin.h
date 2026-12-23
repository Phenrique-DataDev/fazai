#pragma once
#include <stdbool.h>

typedef struct {
	bool accessibility;
	bool secure_input;
	bool on_console;
	bool locked;
} fz_macinput_state;

fz_macinput_state fz_macinput_read(void);
bool fz_macinput_post_allowed(void);
bool fz_macinput_listen_allowed(void);
