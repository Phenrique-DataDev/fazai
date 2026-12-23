//go:build darwin && !cgo

package macinput

// Read allows nothing: without cgo there is no way to ask macOS.
func Read() State { return State{} }

// PostAllowed is always false without cgo.
func PostAllowed() bool { return false }

// ListenAllowed is always false without cgo.
func ListenAllowed() bool { return false }
