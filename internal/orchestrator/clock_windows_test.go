//go:build windows

package orchestrator

import "time"

// nextClockTick waits out one Windows system-clock step (up to ~16 ms), so two conversations a
// test creates back to back get distinct times and the history order the test expects. On Linux
// the clock has nanosecond steps and the turns themselves separate them.
func nextClockTick() {
	start := time.Now()
	for time.Now().Equal(start) {
		time.Sleep(time.Millisecond)
	}
}
