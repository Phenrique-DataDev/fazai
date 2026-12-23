package main

// platformDaemonUsage is the daemon part of the usage text, which names the UI and input of
// each platform.
const platformDaemonUsage = `  daemon            run fazai (default)
    --demo          scripted demo turn, no Hex/Claude/compositor input
    --headless      no GTK UI (events logged to stderr)
`

// platformCommandsUsage is the part of the usage text that differs by platform: doctor's checks
// and the browser commands.
const platformCommandsUsage = `  doctor            check Hex, the selected agent, niri, input group, protocols
` + browserCommandsUsage
