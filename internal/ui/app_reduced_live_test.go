//go:build !windows

package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

// onGTK runs fn on the running app's GTK main thread and waits for it.
func onGTK(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	glib.IdleAdd(func() {
		defer close(done)
		fn()
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the GTK main thread")
	}
}

// checkLiveReducedWatch flips the real gtk-enable-animations on the GTK main thread while the
// app runs: the host's one watch follows every change, and a stopped watch hears nothing
// more. The setting is restored.
func checkLiveReducedWatch(t *testing.T, app *App) {
	t.Helper()
	onGTK(t, func() {
		s := gtk.SettingsGetDefault()
		if s == nil {
			t.Error("reduced watch: no GTK settings")
			return
		}
		const prop = "gtk-enable-animations"
		orig, ok := s.ObjectProperty(prop).(bool)
		if !ok {
			t.Errorf("reduced watch: %s is %T, want bool", prop, s.ObjectProperty(prop))
			return
		}
		defer s.SetObjectProperty(prop, orig)
		if app.unwatchAnimations == nil {
			t.Error("reduced watch: the app is not watching the setting")
		}
		if app.reduced != !orig {
			t.Errorf("reduced watch: seed %v with animations %v", app.reduced, orig)
		}
		for _, enable := range []bool{false, true, false, true} {
			s.SetObjectProperty(prop, enable)
			if app.reduced != !enable {
				t.Errorf("reduced watch: animations %v gave reduced %v", enable, app.reduced)
			}
		}

		var seen []bool
		_, stop := watchAnimations(s, func(r bool) { seen = append(seen, r) })
		s.SetObjectProperty(prop, false)
		stop()
		stop()
		s.SetObjectProperty(prop, true)
		if !slices.Equal(seen, []bool{true}) {
			t.Errorf("reduced watch: a watch saw %v across a stop, want [true]", seen)
		}
	})
}
