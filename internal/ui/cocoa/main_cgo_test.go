//go:build darwin && cgo

package cocoa

import (
	"os"
	"testing"
)

// mainCalls runs what tests ask of the main thread. The application in these tests is faceless
// and nothing is ever ordered in: panels are made hidden and only read back.
var mainCalls = make(chan func())

func TestMain(m *testing.M) {
	faceless = true
	code := make(chan int, 1)
	go func() { code <- m.Run() }()
	for {
		select {
		case fn := <-mainCalls:
			fn()
		case c := <-code:
			os.Exit(c)
		}
	}
}

// onMain runs fn on the main thread and waits. fn must not call t.Fatal.
func onMain(fn func()) {
	done := make(chan struct{})
	mainCalls <- func() { defer close(done); fn() }
	<-done
}
