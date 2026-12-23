//go:build darwin && cgo

package macinput

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=14.0 -Wall
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework ApplicationServices -framework Carbon -framework Foundation
#include "state_darwin.h"
*/
import "C"

// Read asks macOS for the current state. It never prompts and takes a fraction of a millisecond, so
// it can run before every batch of events. Any answer it can't get reads as "not allowed".
func Read() State {
	s := C.fz_macinput_read()
	return State{
		Accessibility: bool(s.accessibility),
		SecureInput:   bool(s.secure_input),
		OnConsole:     bool(s.on_console),
		Locked:        bool(s.locked),
	}
}

// PostAllowed reports whether macOS lets fazai post events. It never prompts, but asks the
// permission service each time (15 to 35 ms), so it is for the start of an action, not each event.
func PostAllowed() bool { return bool(C.fz_macinput_post_allowed()) }

// ListenAllowed reports whether macOS lets fazai watch events (Input Monitoring). It never prompts
// and costs as much as PostAllowed.
func ListenAllowed() bool { return bool(C.fz_macinput_listen_allowed()) }
