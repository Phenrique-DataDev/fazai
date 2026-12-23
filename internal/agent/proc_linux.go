package agent

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// waitExit blocks until the leader has exited without reaping it, so its pid stays reserved
// while stragglers of its group are signalled. Any error means that could not be established.
func (g *procGroup) waitExit() error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, g.pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if err != unix.EINTR {
			return err
		}
	}
}

// kill SIGKILLs the whole process group. The caller guarantees the leader is still unreaped,
// so the group id cannot name anyone else.
func (g *procGroup) kill() error { return syscall.Kill(-g.pid, syscall.SIGKILL) }
