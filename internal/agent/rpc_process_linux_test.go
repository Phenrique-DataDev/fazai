package agent

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// rpcProcStartTime returns the kernel start time of pid, used to verify that a numeric pid read
// back from a file still names the process this test started before signalling it.
func rpcProcStartTime(pid int) (string, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", err
	}
	s := string(b)
	i := strings.LastIndex(s, ") ")
	if i < 0 {
		return "", errors.New("unexpected /proc stat format")
	}
	fields := strings.Fields(s[i+2:])
	if len(fields) < 20 {
		return "", errors.New("short /proc stat")
	}
	return fields[19], nil
}

// rpcProcDead reports whether pid is gone or a zombie.
func rpcProcDead(pid int) (bool, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	s := string(b)
	i := strings.LastIndex(s, ") ")
	if i < 0 || i+2 >= len(s) {
		return false, errors.New("unexpected /proc stat format")
	}
	return s[i+2] == 'Z' || s[i+2] == 'X', nil
}

// rpcHandle names one process for good: a pidfd, which never refers to a later owner of the pid.
type rpcHandle struct{ pidfd int }

func openRPCHandle(pid int) (*rpcHandle, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, err
	}
	return &rpcHandle{pidfd: fd}, nil
}

func (h *rpcHandle) close() { _ = unix.Close(h.pidfd) }
func (h *rpcHandle) kill()  { _ = unix.PidfdSendSignal(h.pidfd, unix.SIGKILL, nil, 0) }

// alive reports whether the process is still running after d: the poll event fires on exit
// (including zombie), so a timeout means it has not exited.
func (h *rpcHandle) alive(d time.Duration) bool {
	fds := []unix.PollFd{{Fd: int32(h.pidfd), Events: unix.POLLIN}}
	deadline := time.Now().Add(d)
	for {
		timeout := int(time.Until(deadline).Milliseconds())
		if timeout < 0 {
			timeout = 0
		}
		n, err := unix.Poll(fds, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false
		}
		return n == 0
	}
}
