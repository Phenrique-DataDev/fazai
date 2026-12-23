package health

// platformA11yTitle names the A11y check on macOS.
const platformA11yTitle = "Accessibility"

// platformA11y is the accessibility check's text on macOS: the Accessibility permission.
var platformA11y = a11yText{
	skipped: "Accessibility isn't checked in this build",
	ok:      "Accessibility allowed",
	missing: "Accessibility isn't available",
	late:    "Accessibility didn't answer in time",
	fix:     "Turn on fazai in System Settings, Privacy & Security, Accessibility, then check again. fazai can still see through screenshots without it.",
}
