package agent

import (
	"path/filepath"
	"slices"
	"strings"
)

// systemBinDirs are the shared install folders missing from the PATH macOS gives an app opened from
// the Finder or at login (/usr/bin:/bin:/usr/sbin:/sbin): Homebrew on Apple silicon, then Homebrew
// on Intel and most installers.
var systemBinDirs = []string{"/opt/homebrew/bin", "/usr/local/bin"}

// PathWithInstallDirs returns path followed by the install folders LookPath knows and path lacks. An
// app needs it as its own PATH: finding codex is not enough when it is a script that starts with
// `#!/usr/bin/env node`. The added folders come last, so they never replace a system command.
func PathWithInstallDirs(path, home string) string {
	dirs := filepath.SplitList(path)
	add := func(dir string) {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	if filepath.IsAbs(home) {
		for _, d := range userBinDirs {
			add(filepath.Join(home, d))
		}
	}
	for _, d := range systemBinDirs {
		add(d)
	}
	return strings.Join(dirs, string(filepath.ListSeparator))
}
