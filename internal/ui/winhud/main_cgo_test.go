//go:build darwin && cgo

package winhud

import (
	"os"
	"testing"
)

var mainWork = make(chan func())

// TestMain keeps the main thread for the few tests that make real windows, which are never
// shown: AppKit works on no other.
func TestMain(m *testing.M) {
	done := make(chan int)
	go func() { done <- m.Run() }()
	for {
		select {
		case fn := <-mainWork:
			fn()
		case code := <-done:
			os.Exit(code)
		}
	}
}

// onMain runs fn on the main thread and waits for it.
func onMain(fn func()) {
	done := make(chan struct{})
	mainWork <- func() { defer close(done); fn() }
	<-done
}
