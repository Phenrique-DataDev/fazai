package main

import "testing"

// desktopHelperFixture is what launch_app, open_url and the clipboard tools hand the injected
// runner here: the desktop's own helper programs with exact argv.
func desktopHelperFixture(*testing.T) m2DesktopHelpers {
	return m2DesktopHelpers{
		app:      "firefox.desktop",
		launched: "Launched firefox.",
		clipGet:  "wl-paste",
		argv: [][]string{
			{"gtk-launch", "firefox"},
			{"xdg-open", "https://example.com/a?b=1"},
			{"wl-copy", "--type", "text/plain;charset=utf-8"},
			{"wl-paste", "--no-newline", "--type", "text"},
		},
	}
}
