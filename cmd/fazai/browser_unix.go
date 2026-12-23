//go:build !windows

package main

// Linux starts the host through the per-user wrapper as `fazai browser-host <origin> …`, so a
// bare origin is never a launch, and the arguments after the origin are left as they always were.

const browserInstallNote = ""

const browserCommandsUsage = `  browser install [--browser chrome|chromium|helium|brave|all]
                    let the fazai browser extension reach fazai (writes native host files)
  browser-host      native messaging host (the browser starts it)
`

func isBrowserHostLaunch([]string) bool { return false }

func checkHostArgs([]string) error { return nil }
