//go:build !windows

package window

import (
	"fmt"
	"strings"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/gtkcss"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// The GtkSettings properties that carry the desktop's appearance. Each is read and watched
// only when this GTK has it, so an older or newer GTK logs no property warnings.
const (
	propColorScheme = "gtk-interface-color-scheme" // GTK 4.20+, follows the portal
	propPreferDark  = "gtk-application-prefer-dark-theme"
	propThemeName   = "gtk-theme-name"
)

// appearanceInput is what GtkSettings says about the desktop's appearance. A field is
// meaningful only when this GTK has the property behind it.
type appearanceInput struct {
	hasScheme  bool
	scheme     gtk.InterfaceColorScheme
	preferDark bool
	themeName  string
}

// isLight picks the window's appearance: an explicit dark or light color scheme wins;
// unsupported and default carry no choice, and then a dark preference or a "-dark" theme
// name means dark; anything else is light.
func (in appearanceInput) isLight() bool {
	if in.hasScheme {
		switch in.scheme {
		case gtk.InterfaceColorSchemeDark:
			return false
		case gtk.InterfaceColorSchemeLight:
			return true
		}
	}
	if in.preferDark {
		return false
	}
	name := strings.ToLower(in.themeName)
	return !strings.HasSuffix(name, "-dark") && !strings.HasSuffix(name, ":dark")
}

// appearance installs the window stylesheet for the desktop's appearance and swaps it when
// the appearance changes. Both stylesheets are parsed once, up front, so a switch is a
// provider swap with nothing left to fail.
type appearance struct {
	display   *gdk.Display
	settings  *coreglib.Object
	providers [2]*gtk.CSSProvider // dark, light
	installed *gtk.CSSProvider
	handlers  []coreglib.SignalHandle
	light     bool
	closed    bool
}

func newAppearance(display *gdk.Display) (*appearance, error) {
	if display == nil {
		return nil, fmt.Errorf("window: no display")
	}
	a := &appearance{display: display}
	for i, light := range []bool{false, true} {
		p, err := gtkcss.Load(style.WindowCSS(light))
		if err != nil {
			return nil, fmt.Errorf("window: load the %s stylesheet: %w", appearanceName(light), err)
		}
		a.providers[i] = p
	}
	if s := gtk.SettingsGetForDisplay(display); s != nil {
		a.settings = coreglib.BaseObject(s)
		for _, prop := range []string{propColorScheme, propPreferDark, propThemeName} {
			if a.has(prop) {
				a.handlers = append(a.handlers, a.settings.NotifyProperty(prop, a.update))
			}
		}
	}
	a.light = a.read().isLight()
	a.install()
	return a, nil
}

func appearanceName(light bool) string {
	if light {
		return "light"
	}
	return "dark"
}

func (a *appearance) has(prop string) bool {
	return a.settings != nil && a.settings.PropertyType(prop) != coreglib.TypeInvalid
}

// read collects the appearance properties this GTK has.
func (a *appearance) read() appearanceInput {
	var in appearanceInput
	if a.has(propColorScheme) {
		if v, ok := a.settings.ObjectProperty(propColorScheme).(gtk.InterfaceColorScheme); ok {
			in.hasScheme, in.scheme = true, v
		}
	}
	if a.has(propPreferDark) {
		in.preferDark, _ = a.settings.ObjectProperty(propPreferDark).(bool)
	}
	if a.has(propThemeName) {
		in.themeName, _ = a.settings.ObjectProperty(propThemeName).(string)
	}
	return in
}

// update follows a settings change; it runs on the GTK main thread.
func (a *appearance) update() {
	if a.closed {
		return
	}
	light := a.read().isLight()
	if light == a.light {
		return
	}
	a.light = light
	a.install()
}

// install puts the current appearance's provider on the display, the new one before the
// old one leaves so no frame is drawn unstyled.
func (a *appearance) install() {
	p := a.providers[0]
	if a.light {
		p = a.providers[1]
	}
	if p == a.installed {
		return
	}
	gtk.StyleContextAddProviderForDisplay(a.display, p, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	if a.installed != nil {
		gtk.StyleContextRemoveProviderForDisplay(a.display, a.installed)
	}
	a.installed = p
}

// close stops following the settings and removes the stylesheet. It is idempotent.
func (a *appearance) close() {
	if a.closed {
		return
	}
	a.closed = true
	for _, h := range a.handlers {
		a.settings.HandlerDisconnect(h)
	}
	a.handlers = nil
	if a.installed != nil {
		gtk.StyleContextRemoveProviderForDisplay(a.display, a.installed)
		a.installed = nil
	}
}
