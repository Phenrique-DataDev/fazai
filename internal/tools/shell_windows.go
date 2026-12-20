//go:build windows

package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// defaultPath is the PATH a command gets when the daemon's environment has none.
var defaultPath = filepath.Join(systemRoot(), "System32") + ";" + systemRoot()

// shellName is how run_command's description names the shell.
const shellName = "cmd.exe /d /s /c"

// shellArgv runs cmdline through cmd.exe. AutoRun is skipped (/d) so a user's registry hook
// cannot change what the approved line does.
func shellArgv(cmdline string) []string {
	comspec := os.Getenv("ComSpec")
	if comspec == "" || !filepath.IsAbs(comspec) {
		comspec = filepath.Join(systemRoot(), "System32", "cmd.exe")
	}
	return []string{comspec, "/d", "/s", "/c", cmdline}
}

// isPathKey matches the PATH variable; Windows names are case-insensitive ("Path" is usual).
func isPathKey(k string) bool { return strings.EqualFold(k, "PATH") }

// rawShellLine hands cmd.exe the approved line verbatim. The usual argv quoting escapes quotes
// with backslashes, which cmd.exe does not understand: with /s the line between the outer quotes
// is taken as typed.
func rawShellLine(cmd *exec.Cmd) {
	a := cmd.Args
	if len(a) != 5 || a[1] != "/d" || a[2] != "/s" || a[3] != "/c" {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CmdLine = syscall.EscapeArg(a[0]) + ` /d /s /c "` + a[4] + `"`
}

func systemRoot() string {
	if r := os.Getenv("SystemRoot"); r != "" && filepath.IsAbs(r) {
		return r
	}
	return `C:\Windows`
}

// Windows programs need more of the environment than POSIX ones: without SystemRoot many fail
// to start, and the profile folders replace HOME and the XDG directories. Secret-looking names
// stay refused by envSecretish.
func init() {
	for _, k := range []string{
		"Path", "PATHEXT", "SystemRoot", "SystemDrive", "windir", "ComSpec", "OS",
		"USERPROFILE", "USERNAME", "USERDOMAIN", "HOMEDRIVE", "HOMEPATH",
		"APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
		"CommonProgramFiles", "CommonProgramFiles(x86)", "CommonProgramW6432",
		"PUBLIC", "TEMP", "TMP", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
	} {
		envAllow[k] = true
	}
}
