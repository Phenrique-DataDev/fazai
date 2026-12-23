package winhud

import (
	"errors"
	"fmt"
	"slices"
)

// surfaceOps is one fazai window as the overlay drives it. The loop implements it over a
// hidden layered HWND it created; tests use fakes. Every method runs on the UI thread and
// reports failure only after reading the state back, so a nil error means the change holds.
type surfaceOps interface {
	// handle is the window's HWND, for display affinity.
	handle() uintptr
	// setVisible shows the window without activating it, or hides it.
	setVisible(on bool) error
	// setPassThrough makes the window transparent to pointer input across processes, or
	// restores its normal hit testing.
	setPassThrough(on bool) error
	// present shows c as the window's content with its top-left at device (x, y), signed.
	present(c *canvas, x, y int) error
	// destroy frees the window. The owner calls it after unregister.
	destroy() error
}

// surfaceRole says whether a surface takes pointer input at all.
type surfaceRole uint8

const (
	// rolePassive never takes input: its pass-through is set at registration and kept.
	rolePassive surfaceRole = iota
	// roleInteractive takes clicks (the HUD's buttons) except while a pointer guard holds it.
	roleInteractive
	// roleWindow is the settings window. It takes keys as well as clicks, so letting input
	// through is not enough: its setPassThrough always refuses and a pointer guard hides it.
	roleWindow
)

// overlayPlatform is what the guards need from Windows beyond one window: display affinity and
// the compositor. Tests fake it.
type overlayPlatform interface {
	// exclude sets the window's display affinity to exclude it from capture and reads it back.
	exclude(hwnd uintptr) error
	// flush waits until the compositor presented the changes made so far.
	flush() error
}

// screenConfirmer is an overlayPlatform that can also tell whether what should be on screen is.
// Without it a flush is all there is to know.
type screenConfirmer interface {
	// confirm is flush, and fails too when a surface meant to be on screen is not.
	confirm() error
}

// errSurfaceGone reports use of a surface after unregister or close.
var errSurfaceGone = errors.New("winhud: surface is not registered")

// surfaceRef is a registered surface: its owner's intent and the guards' holds. Every field is
// UI-thread state. Visible on screen means intended, held by no guard and the overlay open.
type surfaceRef struct {
	o    *overlay
	role surfaceRole
	ops  surfaceOps

	intended bool
	// shown is the visibility last confirmed; known is false until one is, or after a
	// failure left it uncertain, so the next apply repeats the call.
	shown, known bool
	// capHold and ptrHold keep the surface hidden for a capture or pointer guard; ptrSet
	// records a pass-through this guard applied and must undo; excluded is the display
	// affinity last confirmed.
	capHold, ptrHold, ptrSet bool
	excluded                 bool
	gone                     bool
}

// register enrolls ops before its first show. It applies display affinity (a failure there is
// left to the capture guard, which then hides everything), makes a passive surface transparent
// to input (a failure refuses the surface), confirms it hidden, and enters any guard already
// in effect: a capture keeps it hidden until restoration, a pointer guard makes it
// transparent or keeps it hidden. A guard still being acquired covers it in its own pass. On
// error the caller still owns and destroys ops.
func (o *overlay) register(role surfaceRole, ops surfaceOps) (*surfaceRef, error) {
	if ops == nil {
		return nil, errors.New("winhud: register a nil surface")
	}
	if o.isClosed() {
		return nil, errOverlayClosed
	}
	s := &surfaceRef{o: o, role: role, ops: ops}
	s.excluded = o.d.Platform.exclude(ops.handle()) == nil
	if role == rolePassive {
		if err := ops.setPassThrough(true); err != nil {
			return nil, fmt.Errorf("winhud: make a passive surface ignore input: %w", err)
		}
	}
	s.capHold = o.held[guardCapture]
	if o.held[guardPointer] {
		if err := s.passThrough(); err != nil {
			s.ptrHold = true
		}
	}
	if err := s.apply(); err != nil {
		return nil, err
	}
	o.surfaces = append(o.surfaces, s)
	return s, nil
}

// setIntended records whether the owner wants s on screen and applies what the guards allow.
// The latest intent is what a guard restores.
func (s *surfaceRef) setIntended(on bool) error {
	if s.gone {
		return errSurfaceGone
	}
	s.intended = on
	return s.apply()
}

// unregister removes s from the overlay; the owner then destroys it. Later calls do nothing.
func (s *surfaceRef) unregister() error {
	if s.gone {
		return nil
	}
	s.gone = true
	s.o.surfaces = slices.DeleteFunc(s.o.surfaces, func(r *surfaceRef) bool { return r == s })
	return nil
}

// want is the visibility s should have now.
func (s *surfaceRef) want() bool {
	return s.intended && !s.capHold && !s.ptrHold && !s.gone && !s.o.uiClosed
}

// shownNow reports a visibility confirmed on screen.
func (s *surfaceRef) shownNow() bool { return s.known && s.shown }

// apply brings the window in line with want, calling it only when the confirmed state differs.
func (s *surfaceRef) apply() error {
	w := s.want()
	if s.known && s.shown == w {
		return nil
	}
	if err := s.ops.setVisible(w); err != nil {
		s.known = false
		if w {
			return fmt.Errorf("winhud: show a surface: %w", err)
		}
		return fmt.Errorf("winhud: hide a surface: %w", err)
	}
	s.shown, s.known = w, true
	return nil
}

// passThrough applies a pointer guard's transparency to s and records it for restoration. It
// is recorded even when it failed, since the change may have landed before the readback.
func (s *surfaceRef) passThrough() error {
	s.ptrSet = true
	return s.ops.setPassThrough(true)
}
