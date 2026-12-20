//go:build windows

package orchestrator

import "os"

// On Windows the settings and history fall back to %APPDATA% and %LOCALAPPDATA% when no XDG
// variable is set. Point both at a throwaway folder so no test can reach the user's real profile,
// the Windows counterpart of the HOME and XDG sandboxes the tests set on Linux.
func init() {
	dir, err := os.MkdirTemp("", "fazai-test-profile-")
	if err != nil {
		panic(err)
	}
	for _, k := range []string{"APPDATA", "LOCALAPPDATA"} {
		if err := os.Setenv(k, dir); err != nil {
			panic(err)
		}
	}
}
