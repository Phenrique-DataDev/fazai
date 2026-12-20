//go:build windows

package agent

// platformDesktop names the desktop fazai drives, in the system prompt's first sentence.
const platformDesktop = "Windows desktop"

// a11yGapHint tells Claude which apps expose no accessibility elements. UI Automation covers
// Win32, WPF, UWP and Chromium without flags; games and canvas-drawn windows are the gap.
const a11yGapHint = "Some apps expose few or no elements (games, canvas-drawn and some custom-drawn windows); use screenshots and pointer tools there."
