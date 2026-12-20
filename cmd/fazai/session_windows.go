//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

// checkSession fails fast in session 0, where Windows services run without a desktop: there is
// nothing to see or click there. The daemon belongs to the signed-in user's session (a Startup
// shortcut or a logon task).
func checkSession(opts daemonOptions, _ func(string) string) error {
	if opts.Demo {
		return nil
	}
	var id uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &id); err == nil && id == 0 {
		return errors.New("fazai is running in session 0 (a service) without a desktop; start it from your Windows session")
	}
	return nil
}
