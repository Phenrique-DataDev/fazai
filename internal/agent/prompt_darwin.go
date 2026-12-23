package agent

// platformDesktop names the desktop fazai drives, in the system prompt's first sentence.
const platformDesktop = "Mac (macOS)"

// a11yGapHint tells the model which apps expose no accessibility elements. The macOS tree covers
// AppKit, SwiftUI and the browsers; games and canvas- or custom-drawn windows are the gap.
const a11yGapHint = "The elements come from macOS Accessibility. Some apps expose few or no elements (games, canvas-drawn and some custom-drawn windows); use screenshots and pointer tools there."

// runCommandShellHint follows "run_command executes exactly the command string you give it." The
// shell is the POSIX sh models assume, but its tools are the BSD ones.
const runCommandShellHint = " On macOS it runs through /bin/sh with the BSD versions of the usual tools, so do not rely on GNU-only options."

// keysHint keeps the model from using Ctrl where the Mac uses Command.
const keysHint = "\n- In press_keys, super is the Command key, alt is Option and ctrl is Control. Most Mac shortcuts use Command: copy is super+c and paste is super+v."
