//go:build !windows

package browser

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

type installBrowser struct {
	name string
	dir  string
}

// Install writes fazai's per-user native messaging host wrapper and manifest for browser
// ("chrome", "chromium", "helium", "brave" or "all") below configDir, the
// folder browsers keep their profiles in. An empty configDir uses the platform's own: the XDG config
// root on Linux, ~/Library/Application Support on macOS.
// executable must be an absolute path to an executable regular file; symlinks are resolved so
// the wrapper does not depend on a later-moving link. Install returns the manifest paths in
// browser order. Each file is replaced atomically, so repeating an install converges to the
// same contents without following or preserving a symlinked target.
func Install(configDir, executable, browser string) ([]string, error) {
	root, err := installConfigRoot(configDir)
	if err != nil {
		return nil, err
	}
	exe, err := resolveInstallExecutable(executable)
	if err != nil {
		return nil, err
	}
	browsers, err := selectInstallBrowsers(browser)
	if err != nil {
		return nil, err
	}

	wrapper := filepath.Join(root, "fazai", "browser-host")
	if err := writeInstallFile(wrapper, installWrapperScript(exe), 0o700); err != nil {
		return nil, err
	}

	manifest, err := installManifest(wrapper)
	if err != nil {
		return nil, err
	}
	installed := make([]string, 0, len(browsers))
	for _, b := range browsers {
		dir := filepath.Join(root, b.dir, "NativeMessagingHosts")
		path := filepath.Join(dir, HostName+".json")
		if slices.Contains(installed, path) {
			continue // two browsers read the same folder
		}
		if err := writeInstallFile(path, manifest, 0o600); err != nil {
			return installed, err
		}
		installed = append(installed, path)
	}
	return installed, nil
}

func installConfigRoot(configDir string) (string, error) {
	if configDir != "" {
		if !filepath.IsAbs(configDir) {
			return "", fmt.Errorf("browser install: config directory %q is not absolute", configDir)
		}
		return filepath.Clean(configDir), nil
	}
	return defaultConfigRoot()
}

func resolveInstallExecutable(path string) (string, error) {
	if path == "" {
		return "", errors.New("browser install: executable path is empty")
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("browser install: executable path %q contains control characters", path)
		}
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("browser install: executable path %q is not absolute", path)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("browser install: resolve executable %s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("browser install: stat executable %s: %w", resolved, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("browser install: executable %s is not a regular file", resolved)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("browser install: executable %s has no execute permission", resolved)
	}
	return resolved, nil
}

// InstallBrowsers names the browsers Install accepts besides "all", in install order.
func InstallBrowsers() []string {
	names := make([]string, 0, len(installBrowserDirs))
	for _, b := range installBrowserDirs {
		names = append(names, b.name)
	}
	return names
}

func selectInstallBrowsers(browser string) ([]installBrowser, error) {
	if browser == "all" {
		return installBrowserDirs, nil
	}
	for _, b := range installBrowserDirs {
		if browser == b.name {
			return []installBrowser{b}, nil
		}
	}
	return nil, fmt.Errorf("browser install: browser %q is not one of chrome, chromium, helium, brave, all", browser)
}

func installWrapperScript(executable string) []byte {
	return []byte("#!/bin/sh\nexec " + installShellQuote(executable) + " browser-host \"$@\"\n")
}

// installShellQuote uses POSIX shell single-quote escaping: even a quote in the binary path
// cannot split the command or make the forwarded "$@" expand inside another word.
func installShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// writeInstallFile writes atomically and privately: a temp file in the final directory is
// synced, renamed over path (replacing a symlink instead of writing through it), and the
// directory is synced. MkdirAll gives only newly created directories private permissions;
// existing directories keep the user's modes, including symlinked configuration locations.
func writeInstallFile(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("browser install: create %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return fmt.Errorf("browser install: create temp file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("browser install: write %s: %w", path, err)
	}
	if err := tmp.Chmod(mode); err != nil {
		return cleanup(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("browser install: write %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("browser install: replace %s: %w", path, err)
	}
	if err := syncInstallDir(dir); err != nil {
		return fmt.Errorf("browser install: finish %s write: %w", path, err)
	}
	return nil
}

func syncInstallDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
