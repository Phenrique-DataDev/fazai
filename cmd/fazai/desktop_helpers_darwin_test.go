package main

import "testing"

// desktopHelperFixture is what launch_app, open_url and the clipboard tools hand the injected
// runner here: the commands macOS ships, by absolute path, with exact argv.
func desktopHelperFixture(*testing.T) m2DesktopHelpers {
	return m2DesktopHelpers{
		app:      "Safari",
		launched: "Launched Safari.",
		clipGet:  "/usr/bin/pbpaste",
		argv: [][]string{
			{"/usr/bin/open", "-a", "Safari"},
			{"/usr/bin/open", "https://example.com/a?b=1"},
			{"/usr/bin/pbcopy"},
			{"/usr/bin/pbpaste", "-Prefer", "txt"},
		},
	}
}
