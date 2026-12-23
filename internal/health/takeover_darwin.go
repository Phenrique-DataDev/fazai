package health

import (
	"errors"
	"strings"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

// platformTakeover explains the event tap: it needs the Input Monitoring permission, and it can't
// see the keyboard while Secure Input is on.
var platformTakeover = takeoverHints{
	permission: func(err error, fault string) bool {
		return errors.Is(err, takeover.ErrInputMonitoring) || strings.Contains(fault, takeover.ErrInputMonitoring.Error())
	},
	permissionSummary: "macOS hasn't allowed fazai to watch the keyboard and mouse",
	permissionFix:     "Turn fazai on in System Settings, Privacy & Security, Input Monitoring, then start it again.",
	otherFix:          func(error, string) string { return "" },
}
