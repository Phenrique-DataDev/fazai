//go:build windows

package winsys

import (
	"os"
	"strings"
)

// InWindowsSandbox reports whether the process runs inside Windows Sandbox, whose only account is
// WDAGUtilityAccount. Live tests that inject input or drive other windows require it: they must
// never run on the user's own desktop.
func InWindowsSandbox() bool {
	return strings.EqualFold(os.Getenv("USERNAME"), "WDAGUtilityAccount")
}
