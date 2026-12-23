package main

// platformDaemonUsage is the daemon part of the usage text, which names the UI and input of
// each platform.
const platformDaemonUsage = `  daemon            run fazai (default)
    --demo          scripted demo turn, no Hex, agent or real input
    --headless      no interface (events logged to stderr), only with --demo
`

// platformCommandsUsage is the part of the usage text that differs by platform: doctor's checks
// and the browser commands.
const platformCommandsUsage = `  doctor            check Hex, the selected agent, permissions, screen, input
` + browserCommandsUsage
