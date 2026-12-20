//go:build !windows

// Package atspi implements desktop.A11y over the AT-SPI D-Bus protocol.
//
// All bus traffic goes through the small Transport seam so the tree walk, pruning and geometry
// logic are tested against an in-memory fake; dial.go holds the one godbus-backed implementation.
package atspi

import (
	"context"
	"errors"
)

// Object addresses one accessible: a bus name plus an object path on the accessibility bus.
type Object struct {
	Dest string
	Path string
}

// Transport is the accessibility bus as the backend sees it. Reply bodies use the Go shapes godbus
// decodes: arrays of structs are [][]any, a struct is []any, object paths are dbus.ObjectPath.
type Transport interface {
	// Call invokes iface.method on o. Arguments must carry their exact D-Bus integer width
	// (int32, uint32).
	Call(ctx context.Context, o Object, iface, method string, args ...any) ([]any, error)
	// Property reads one property and returns the unwrapped variant value.
	Property(ctx context.Context, o Object, iface, name string) (any, error)
	// ProcessID returns the unix pid behind a bus name.
	ProcessID(ctx context.Context, dest string) (int, error)
	Close() error
}

var (
	// ErrNoBus means the session or accessibility bus cannot be reached.
	ErrNoBus = errors.New("atspi: accessibility bus is not available")
	// ErrGone means the object (or its application) disappeared.
	ErrGone = errors.New("atspi: accessible object no longer exists")
	// ErrClosed means the transport itself is dead and must be re-dialed.
	ErrClosed = errors.New("atspi: accessibility bus connection closed")
	// ErrMalformed means an application sent a reply of an unexpected shape.
	ErrMalformed = errors.New("atspi: malformed reply")
	// ErrActionUnconfirmed means an action was sent but its outcome is unknown (the app did not
	// answer in time, or the element vanished while handling it). Never retry blindly.
	ErrActionUnconfirmed = errors.New("atspi: the action may have been performed; take a new snapshot and inspect the result before retrying")
	// ErrNoContent means the application exposes no accessible elements.
	ErrNoContent = errors.New("atspi: application exposes no accessible elements")
)

const (
	ifAccessible = "org.a11y.atspi.Accessible"
	ifComponent  = "org.a11y.atspi.Component"
	ifAction     = "org.a11y.atspi.Action"
	ifText       = "org.a11y.atspi.Text"
	ifEditable   = "org.a11y.atspi.EditableText"
	ifValue      = "org.a11y.atspi.Value"
	ifApp        = "org.a11y.atspi.Application"
)

// registryRoot is the desktop object whose children are the applications.
var registryRoot = Object{Dest: "org.a11y.atspi.Registry", Path: "/org/a11y/atspi/accessible/root"}

// AT-SPI coordinate types for Component.GetExtents.
const coordWindow uint32 = 1

func isFatal(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrClosed) || errors.Is(err, ErrNoBus)
}
