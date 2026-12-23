// Package macos implements the desktop contracts on macOS: the screen (ScreenCaptureKit), windows
// (the window server's list, and Accessibility to focus them) and the permissions they need.
//
// Coordinates are macOS global points: the origin is the top left corner of the main display and y
// grows downwards. Display bounds, window bounds, Accessibility positions and events all use them,
// so nothing has to be converted.
//
// What to list, name and refuse is decided in plain Go and tested against fakes. The Objective-C
// side only asks macOS.
package macos

import "errors"

var (
	// ErrScreenRecording means macOS has not given fazai the Screen Recording permission.
	ErrScreenRecording = errors.New("macOS hasn't allowed fazai to record the screen: turn it on in System Settings, Privacy & Security, Screen & System Audio Recording, then start fazai again")
	// ErrAccessibility means macOS has not given fazai the Accessibility permission.
	ErrAccessibility = errors.New("macOS hasn't allowed fazai to use Accessibility: turn it on in System Settings, Privacy & Security, Accessibility")
	// ErrLocked means the screen is locked.
	ErrLocked = errors.New("the screen is locked")
	// ErrNotOnConsole means another user's session, or none, is on the screen.
	ErrNotOnConsole = errors.New("fazai's session isn't the one on the screen")
)

// sessionState is what macOS says about fazai's login session. The zero value allows nothing.
type sessionState struct {
	// onConsole is true when the login is complete and its session is the one on the screen.
	onConsole bool
	locked    bool
}

// err is why the session is not one the user is working in, or nil.
func (s sessionState) err() error {
	switch {
	case s.locked:
		return ErrLocked
	case !s.onConsole:
		return ErrNotOnConsole
	}
	return nil
}
