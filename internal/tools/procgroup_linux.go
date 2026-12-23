package tools

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// signalGroup SIGKILLs every process of the group led by pid.
func signalGroup(pid int) error { return syscall.Kill(-pid, syscall.SIGKILL) }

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
