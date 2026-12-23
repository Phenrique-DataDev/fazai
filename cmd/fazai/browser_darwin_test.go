package main

// The browsers' folders below ~/Library/Application Support, and where "all" writes a manifest, in
// order. Brave looks where Chrome does.
const (
	chromeDir   = "Google/Chrome"
	chromiumDir = "Chromium"
	braveDir    = chromeDir
)

var allBrowserDirs = []string{chromeDir, chromiumDir, "net.imput.helium"}
