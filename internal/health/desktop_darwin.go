package health

// platformDesktop is the desktop checks' text on macOS: each needs a permission only the user can
// give, in the session that is on the screen. The detail says which of the two is missing.
var platformDesktop = desktopText{
	inputOK:       "macOS lets fazai use the mouse and keyboard",
	inputFailed:   "macOS won't take input from fazai",
	inputFix:      "Turn on fazai in System Settings, Privacy & Security, Accessibility. The screen must be unlocked and in your session.",
	captureOK:     "macOS lets fazai see the screen",
	captureFailed: "The screen can't be captured",
	captureFix:    "Turn on fazai in System Settings, Privacy & Security, Screen & System Audio Recording, then start fazai again. The screen must be unlocked and in your session.",
	lateFix:       "Check that your session isn't locked or frozen, then check again.",
}
