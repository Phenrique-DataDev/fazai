//go:build !windows

package agent

// platformDesktop names the desktop fazai drives, in the system prompt's first sentence.
const platformDesktop = "Linux desktop (Wayland)"

// a11yGapHint tells Claude which apps expose no accessibility elements and why.
const a11yGapHint = "Some apps expose no elements (Chromium-based ones need --force-renderer-accessibility); use screenshots and pointer tools there."
