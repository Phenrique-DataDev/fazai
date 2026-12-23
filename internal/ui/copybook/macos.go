package copybook

// macOS copy: the setup checks and permissions at the top of its settings window, where the
// other systems have a page of their own or a command.
const (
	// SetupCheckMacA11y is SetupCheckA11y where there is no bus.
	SetupCheckMacA11y Key = "Accessibility"

	// SettingsTakeoverRequired follows SettingsTakeoverHint.
	SettingsTakeoverRequired Key = "It can't be turned off on macOS."

	SetupPermissionAllowed   Key = "Allowed"
	SetupPermissionMissing   Key = "Not allowed yet"
	SetupPermissionUnchecked Key = SetupMarkUnchecked
	// SetupPermissionAsk is the button that has macOS ask the user. Nothing else does.
	SetupPermissionAsk  Key = "Allow…"
	SetupPermissionHint Key = "Turn fazai on in the list that opens. It is in System Settings, under Privacy & Security."
)

// SetupLine is a check or permission as one line: its title, state and what to know about it.
func SetupLine(title, state, detail string) string {
	line := title + ": " + state
	if detail != "" {
		line += ". " + detail
	}
	return line
}

// SetupPermissionFailed says a permission could not be asked for; reason is the error's text.
func SetupPermissionFailed(reason string) string {
	return "Couldn't ask for it: " + reason
}

// SetupPermissionButton is the accessible name of the button that asks for a permission.
func SetupPermissionButton(title string) string { return "Allow " + title }
