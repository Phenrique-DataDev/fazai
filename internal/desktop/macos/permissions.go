package macos

// Permissions is what the user has allowed fazai in System Settings, Privacy & Security.
type Permissions struct {
	ScreenRecording bool // to see the screen and window titles
	Accessibility   bool // to read apps, focus windows and send input
	InputMonitoring bool // to notice the user taking over
}

// CheckPermissions asks macOS what is allowed. It never prompts, so it may run at any time.
// macOS answers a running process about Screen Recording as of its start: after the user allows
// it, fazai has to start again.
func CheckPermissions() Permissions {
	n := nativeDesktop{}
	return Permissions{
		ScreenRecording: n.allows(screenRecording),
		Accessibility:   n.allows(accessibility),
		InputMonitoring: n.allows(inputMonitoring),
	}
}

// permission is one of them. macOS takes some 15 ms to answer for one, so calls ask only for what
// they need.
type permission int

const (
	screenRecording permission = iota
	accessibility
	inputMonitoring
)

// The three functions below show a system prompt, or add fazai to a list in System Settings. Call
// them only for a click of the user that asks for it: never from a probe, a tool or at startup.
// They return at once; what the user decides shows in CheckPermissions later.

// RequestScreenRecording asks the user to allow Screen Recording.
func RequestScreenRecording() { requestScreenRecording() }

// RequestAccessibility asks the user to allow Accessibility.
func RequestAccessibility() { requestAccessibility() }

// RequestInputMonitoring asks the user to allow Input Monitoring.
func RequestInputMonitoring() { requestInputMonitoring() }
