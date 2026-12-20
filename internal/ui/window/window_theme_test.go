//go:build !windows

package window

import (
	"testing"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

func TestAppearanceIsLight(t *testing.T) {
	for _, c := range []struct {
		name  string
		in    appearanceInput
		light bool
	}{
		{"nothing set", appearanceInput{}, true},
		{"scheme dark", appearanceInput{hasScheme: true, scheme: gtk.InterfaceColorSchemeDark}, false},
		{"scheme light beats prefer dark", appearanceInput{hasScheme: true, scheme: gtk.InterfaceColorSchemeLight, preferDark: true}, true},
		{"scheme light beats a dark theme", appearanceInput{hasScheme: true, scheme: gtk.InterfaceColorSchemeLight, themeName: "Adwaita-dark"}, true},
		{"scheme default falls back to prefer dark", appearanceInput{hasScheme: true, scheme: gtk.InterfaceColorSchemeDefault, preferDark: true}, false},
		{"scheme unsupported falls back to the theme", appearanceInput{hasScheme: true, scheme: gtk.InterfaceColorSchemeUnsupported, themeName: "Adwaita-dark"}, false},
		{"scheme value without the property is ignored", appearanceInput{scheme: gtk.InterfaceColorSchemeDark}, true},
		{"prefer dark", appearanceInput{preferDark: true}, false},
		{"dark theme name", appearanceInput{themeName: "Adwaita-dark"}, false},
		{"dark variant syntax", appearanceInput{themeName: "Adwaita:dark"}, false},
		{"theme name case", appearanceInput{themeName: "Breeze-Dark"}, false},
		{"light theme", appearanceInput{themeName: "Adwaita"}, true},
		{"dark inside a name", appearanceInput{themeName: "Darkness-light"}, true},
	} {
		if got := c.in.isLight(); got != c.light {
			t.Errorf("%s: isLight(%+v) = %v, want %v", c.name, c.in, got, c.light)
		}
	}
}
