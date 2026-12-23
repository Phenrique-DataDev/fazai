package macos

import (
	"errors"
	"fmt"
)

// What went wrong in a capture: FZ_CAPTURE_* in desktop_darwin.h.
const (
	captureDenied    = 1
	captureNoDisplay = 2
)

func captureError(kind int, detail string) error {
	switch kind {
	case captureDenied:
		return fmt.Errorf("macos: %w (%s)", ErrScreenRecording, detail)
	case captureNoDisplay:
		return errors.New("macos: the display moved or went away while it was captured; try again")
	}
	return fmt.Errorf("macos: capture failed: %s", detail)
}
