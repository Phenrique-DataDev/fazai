//go:build !windows

package orchestrator

// nextClockTick is a no-op where the wall clock has nanosecond steps.
func nextClockTick() {}
