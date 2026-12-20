//go:build !windows

package agent

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// setProcGroup gives Claude its own process group so a kill also takes the MCP child.
func setProcGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// joinGroup has nothing to do here: Setpgid already put Claude in its group at fork.
func joinGroup(*exec.Cmd) {}

// killGroup SIGKILLs the process group led by pid. The caller guarantees pid is still unreaped.
func killGroup(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

// releaseGroup has nothing to release: the group ends with its last process.
func releaseGroup(int) {}

// isNoChild reports the wait error that leaves group ownership unproven without a live child.
func isNoChild(err error) bool { return errors.Is(err, unix.ECHILD) }

// waitExit blocks until the process has exited without reaping it, so its pid stays reserved
// while stragglers of its group are signalled. Any error means that could not be established.
func waitExit(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err
		}
	}
}
