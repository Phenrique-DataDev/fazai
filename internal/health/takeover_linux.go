//go:build linux

package health

import (
	"errors"
	"strings"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

// platformTakeover is the Linux text: the evdev watcher reads /dev/input, which needs the input
// group.
var platformTakeover = takeoverHints{
	permission: func(err error, fault string) bool {
		return errors.Is(err, takeover.ErrPermission) || strings.Contains(strings.ToLower(fault), "permission denied")
	},
	permissionSummary: "Can't read the keyboard and mouse",
	permissionFix:     "Add your user to the input group (sudo usermod -aG input $USER), then log out and back in.",
	otherFix:          func(error, string) string { return "" },
}
