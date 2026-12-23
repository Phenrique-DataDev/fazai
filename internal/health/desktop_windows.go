package health

// platformDesktop is the desktop checks' text on Windows. SendInput reaches windows, and the screen
// can be read, only on the interactive desktop of a signed-in session: not in a service session
// (session 0), on a locked workstation or on the secure desktop.
var platformDesktop = desktopText{
	inputOK:       "Windows accepts synthetic pointer and keyboard input",
	inputFailed:   "Windows won't take synthetic input in this session",
	inputFix:      "Run fazai in your own signed-in desktop session, not as a service or in a disconnected remote session, and unlock it.",
	captureOK:     "Windows allows screen capture",
	captureFailed: "The screen can't be captured",
	captureFix:    "Unlock the session and run fazai on the interactive desktop, not as a service.",
	lateFix:       "Check that your session isn't locked or frozen, then check again.",
}

// platformA11yTitle names the A11y check on Windows.
const platformA11yTitle = "UI Automation"

// platformA11y is the accessibility check's text on Windows: UI Automation.
var platformA11y = a11yText{
	skipped: "UI Automation isn't checked in this build",
	ok:      "UI Automation reachable",
	missing: "UI Automation isn't available",
	late:    "UI Automation didn't answer in time",
	fix:     "Optional: fazai reads window text through UI Automation and works from screenshots without it.",
}
