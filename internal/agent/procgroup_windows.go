//go:build windows

package agent

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// groups holds Claude's Job Object: the Windows process group that also takes the MCP child.
var groups winsys.Groups

// setProcGroup keeps Claude's console invisible; the job is attached right after Start.
func setProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

// joinGroup puts Claude in a job before it starts the MCP proxy. If no job can be made, kill
// still ends Claude itself through its process handle, and the proxy exits on its closed stdio.
func joinGroup(cmd *exec.Cmd) { _ = groups.Start(cmd.Process.Pid) }

// killGroup ends Claude's job, which takes every process it started.
func killGroup(pid int) { _, _ = groups.Kill(pid) }

// releaseGroup closes the job once Claude is reaped.
func releaseGroup(pid int) { groups.Release(pid) }

// isNoChild never applies: a process handle, not a parent relationship, proves ownership here.
func isNoChild(error) bool { return false }

func waitExit(pid int) error { return winsys.WaitExit(pid) }

// The Claude CLI on Windows needs the profile folders and system variables that HOME and the
// XDG directories stand for on Linux. API-key names stay refused by envDenied.
func init() {
	for _, k := range []string{
		"Path", "PATHEXT", "SystemRoot", "SystemDrive", "windir", "ComSpec", "OS",
		"USERPROFILE", "USERNAME", "USERDOMAIN", "HOMEDRIVE", "HOMEPATH",
		"APPDATA", "LOCALAPPDATA", "ProgramData", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432",
		"TEMP", "TMP", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
	} {
		envAllow[k] = true
	}
}
