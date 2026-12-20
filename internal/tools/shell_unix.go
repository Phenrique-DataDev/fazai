//go:build !windows

package tools

// defaultPath is the PATH a command gets when the daemon's environment has none.
const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// shellName is how run_command's description names the shell.
const shellName = "/bin/sh -c"

// shellArgv runs cmdline through the POSIX shell.
func shellArgv(cmdline string) []string { return []string{"/bin/sh", "-c", cmdline} }

// isPathKey matches the PATH variable; POSIX names are case-sensitive.
func isPathKey(k string) bool { return k == "PATH" }
