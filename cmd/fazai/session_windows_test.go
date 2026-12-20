//go:build windows

package main

import "testing"

func TestCheckSessionInteractive(t *testing.T) {
	// Tests run in a signed-in session (or CI's interactive service session is not 0 either).
	if err := checkSession(daemonOptions{Demo: true}, nil); err != nil {
		t.Fatalf("demo: %v", err)
	}
}
