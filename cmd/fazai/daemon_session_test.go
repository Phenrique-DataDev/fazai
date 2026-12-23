//go:build linux

package main

import "testing"

// Windows has no WAYLAND_DISPLAY: session_windows_test.go covers its session check.
func TestCheckSession(t *testing.T) {
	none := func(string) string { return "" }
	wl := func(k string) string {
		if k == "WAYLAND_DISPLAY" {
			return "wayland-1"
		}
		return ""
	}
	if checkSession(daemonOptions{}, none) == nil {
		t.Fatal("daemon without WAYLAND_DISPLAY must fail")
	}
	if err := checkSession(daemonOptions{}, wl); err != nil {
		t.Fatal(err)
	}
	if err := checkSession(daemonOptions{Demo: true}, none); err != nil {
		t.Fatalf("demo needs no session: %v", err)
	}
}
