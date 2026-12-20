//go:build !windows

// Package gtkcss loads GTK CSS without the crash in gotk4's parse error reporting.
package gtkcss

import (
	"errors"
	"fmt"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

// ErrParse is the error Load wraps when GTK reports a CSS problem.
var ErrParse = errors.New("GTK CSS parsing error")

// Load parses css into a new provider, not yet added to any display. When GTK reports
// parse errors the provider is still returned, holding the rules GTK could parse, with an
// error wrapping ErrParse that counts them; the caller decides whether to install it. Call
// it on the GTK thread: GTK reports parse errors synchronously while it loads, so the
// handler is gone again when Load returns.
//
// The handler takes no arguments on purpose. gotk4 v0.4.1's generated ConnectParsingError
// hands the signal's GError to gerror.Take, which frees it, but the signal only lends it
// and GTK frees it again after emission: free(): invalid pointer, and the process aborts.
// A func() handler takes coreglib's no-argument fast path, which never unmarshals the
// section or the error, so only the count is reported.
func Load(css string) (*gtk.CSSProvider, error) {
	p := gtk.NewCSSProvider()
	obj := coreglib.BaseObject(p)
	n := 0
	h := obj.Connect("parsing-error", func() { n++ })
	p.LoadFromString(css)
	obj.HandlerDisconnect(h)
	if n > 0 {
		return p, fmt.Errorf("%w: %d reported", ErrParse, n)
	}
	return p, nil
}
