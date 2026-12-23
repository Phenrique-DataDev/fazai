//go:build !windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// userBinDirs are the per-user folders agent CLIs install into, relative to the home folder. A
// systemd --user service or a desktop launcher often runs with a PATH that has none of them
// (systemd's default is /usr/local/bin:/usr/bin), so a CLI the user's shell finds would look
// missing to the daemon. Order matters: ~/.local/bin is where the official Claude Code and Codex
// installers put their binaries, ahead of older or version-manager copies.
var userBinDirs = []string{
	".local/bin",              // Claude Code and Codex installers, pipx, many others
	".claude/local",           // Claude Code's older per-user install
	".opencode/bin",           // OpenCode's installer
	".bun/bin",                // bun global installs
	".npm-global/bin",         // npm with a per-user prefix
	".volta/bin",              // Volta
	".local/share/mise/shims", // mise
}

// LookPath finds a bare command name like exec.LookPath, then in the install folders
// above when PATH doesn't have it. The result is absolute. Names with a slash are not looked up.
func LookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err == nil {
		return filepath.Abs(p)
	}
	if strings.ContainsRune(name, '/') || !errors.Is(err, exec.ErrNotFound) {
		return "", err
	}
	home, herr := os.UserHomeDir()
	if herr != nil || !filepath.IsAbs(home) {
		return "", err
	}
	var also []string
	for _, d := range userBinDirs {
		// exec.LookPath with a path checks that it is a regular, executable file.
		if p, perr := exec.LookPath(filepath.Join(home, d, name)); perr == nil {
			return p, nil
		}
		also = append(also, "~/"+d)
	}
	for _, d := range systemBinDirs {
		if p, perr := exec.LookPath(filepath.Join(d, name)); perr == nil {
			return p, nil
		}
		also = append(also, d)
	}
	return "", fmt.Errorf("%w (also looked in %s)", err, strings.Join(also, ", "))
}

func lookPath(name string) (string, error) { return LookPath(name) }
