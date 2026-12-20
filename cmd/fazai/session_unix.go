//go:build !windows

package main

import "errors"

// checkSession fails fast outside a Wayland session, so a systemd unit started before the
// compositor exported its environment exits non-zero and is restarted instead of running blind.
func checkSession(opts daemonOptions, getenv func(string) string) error {
	if !opts.Demo && getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("WAYLAND_DISPLAY is missing; start fazai inside your Wayland session")
	}
	return nil
}
