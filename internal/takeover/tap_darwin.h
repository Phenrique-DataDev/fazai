#pragma once
#include <stdbool.h>
#include <stdint.h>

// What the watcher reads from one event.
typedef struct {
	uint32_t type;
	int64_t pid;
	int64_t tag;
	int64_t key;
	uint64_t flags;
	bool repeat;
	int64_t subtype;
} fz_takeover_event;

// Starts the tap thread, which calls the fzTakeover* functions with h. Returns 0 or an errno.
int fz_takeover_spawn(uintptr_t h, uint64_t mask, double poll);

// How many events of a CGEventType the hardware has produced.
uint32_t fz_takeover_counter(uint32_t type);
