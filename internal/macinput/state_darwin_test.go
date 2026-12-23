//go:build darwin && cgo

package macinput

import (
	"sync"
	"testing"
)

// Read only asks questions, from any thread at once. What it answers depends on the machine.
func TestReadIsSafeFromManyThreads(t *testing.T) {
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				Read()
			}
		})
	}
	wg.Wait()
}
