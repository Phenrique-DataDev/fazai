// Package macinput holds what fazai's synthetic input and its takeover watcher must agree on under
// macOS: how fazai's own events are marked, and when the session is one fazai may act in or watch.
// It imports neither side, so both can use it.
package macinput

import "errors"

// EventTag marks fazai's events in kCGEventSourceUserData ("FAZAI_IN"). The watcher ignores an
// event only when it carries this tag and comes from fazai's own process.
const EventTag int64 = 0x46415A41495F494E

var (
	// ErrAccessibility means fazai may not post events.
	ErrAccessibility = errors.New("macOS hasn't allowed fazai to use the mouse and keyboard (System Settings, Privacy & Security, Accessibility)")
	// ErrSecureInput means some app turned on Secure Event Input, usually for a password.
	ErrSecureInput = errors.New("a password field or another app is protecting the keyboard (Secure Input)")
	// ErrLocked means the screen is locked.
	ErrLocked = errors.New("the screen is locked")
	// ErrNotOnConsole means another user's session, or none, is on the screen.
	ErrNotOnConsole = errors.New("fazai's session isn't the one on the screen")
)

// State is what macOS says right now. The zero State allows nothing.
type State struct {
	// Accessibility is AXIsProcessTrusted: the permission that lets fazai post events.
	Accessibility bool
	// SecureInput is on while any process protects keyboard input; event taps see no keys then.
	SecureInput bool
	// OnConsole is true when this login session is complete and is the one on the screen.
	OnConsole bool
	// Locked is true while the lock screen is up.
	Locked bool
}

// SessionErr is why the session is not one the user is working in, or nil.
func (s State) SessionErr() error {
	switch {
	case s.Locked:
		return ErrLocked
	case !s.OnConsole:
		return ErrNotOnConsole
	}
	return nil
}

// ActErr is why fazai must not send input now, or nil.
func (s State) ActErr() error {
	if err := s.SessionErr(); err != nil {
		return err
	}
	switch {
	case !s.Accessibility:
		return ErrAccessibility
	case s.SecureInput:
		return ErrSecureInput
	}
	return nil
}
