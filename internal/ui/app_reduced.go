//go:build !windows

package ui

import (
	"fmt"
	"log/slog"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

const animationsProp = "gtk-enable-animations"

// watchAnimations is the one source of the desktop's reduced-motion setting: it reads
// gtk-enable-animations once, for the seed, and calls apply on the GTK main thread each time
// it changes. A value that is not a bool is logged and ignored, so the preference never
// changes by accident; a seed that is not one leaves animations on. stop disconnects and is
// idempotent. Without a settings object animations stay on.
func watchAnimations(s *gtk.Settings, apply func(reduced bool)) (reduced bool, stop func()) {
	if s == nil {
		return false, func() {}
	}
	read := func() (bool, bool) {
		v := s.ObjectProperty(animationsProp)
		r, ok := reducedFrom(v)
		if !ok {
			slog.Warn("ui: ignoring a non-bool animation setting, reduced motion unchanged",
				"property", animationsProp, "type", fmt.Sprintf("%T", v))
		}
		return r, ok
	}
	handle := s.NotifyProperty(animationsProp, func() {
		if r, ok := read(); ok {
			apply(r)
		}
	})
	stopped := false
	reduced, _ = read()
	return reduced, func() {
		if !stopped {
			stopped = true
			s.HandlerDisconnect(handle)
		}
	}
}

// reducedFrom turns a gtk-enable-animations value into reduced motion; ok is false for
// anything but a bool.
func reducedFrom(v any) (reduced, ok bool) {
	on, ok := v.(bool)
	return ok && !on, ok
}

// setReduced takes a new reduced-motion value from the watch, on the main thread, and hands
// it on when it changed. Before activation it is only kept for the seed; after shutdown the
// HUD is gone and the overlay host is closed, so nothing moves.
func (a *App) setReduced(on bool) {
	if on == a.reduced {
		return
	}
	a.reduced = on
	a.pushReduced()
}

// pushReduced gives the current value to the HUD's pose and the overlay's rings. Activation
// calls it before the first Refresh, so nothing is drawn with the wrong motion.
func (a *App) pushReduced() {
	if a.hud != nil {
		a.hud.SetReduced(a.reduced)
	}
	if a.surfaces.host != nil {
		a.surfaces.host.setReduced(a.reduced)
	}
}

// stopAnimations disconnects the watch once; GTK shutdown calls it before the HUD and the
// overlay are torn down, and again after the loop returns.
func (a *App) stopAnimations() {
	if a.unwatchAnimations != nil {
		a.unwatchAnimations()
		a.unwatchAnimations = nil
	}
}
