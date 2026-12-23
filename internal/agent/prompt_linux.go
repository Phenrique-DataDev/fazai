package agent

// platformDesktop names the desktop fazai drives, in the system prompt's first sentence.
const platformDesktop = "Linux desktop (Wayland)"

// a11yGapHint tells the model which apps expose no accessibility elements and why. AT-SPI sees
// Chromium only when it runs with the renderer accessibility flag.
const a11yGapHint = "Some apps expose no elements (Chromium-based ones need --force-renderer-accessibility); use screenshots and pointer tools there."

// runCommandShellHint is empty: on Linux run_command's shell is the POSIX sh models assume.
const runCommandShellHint = ""

// keysHint has nothing to add: press_keys names the keys as this keyboard does.
const keysHint = ""
