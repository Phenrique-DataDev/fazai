//go:build !darwin

package agent

// OpenCodeUnsupported explains why OpenCode can't run on this system; nil when it can.
func OpenCodeUnsupported() error { return nil }
