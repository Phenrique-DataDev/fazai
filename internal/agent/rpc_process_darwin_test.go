package agent

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/nathabonfim59/fazai/internal/macsys"
)

// rpcProcStartTime returns the kernel start time of pid, used to verify that a numeric pid read
// back from a file still names the process this test started before signalling it.
func rpcProcStartTime(pid int) (string, error) {
	p, err := macsys.Lookup(pid)
	if errors.Is(err, macsys.ErrNoProcess) {
		// The shared tests look for the error Linux gives for a missing /proc entry.
		return "", fmt.Errorf("%w: %w", os.ErrNotExist, err)
	}
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(p.Started.UnixMicro(), 10), nil
}

// rpcProcDead reports whether pid is gone or exiting.
func rpcProcDead(pid int) (bool, error) {
	p, err := macsys.Lookup(pid)
	if errors.Is(err, macsys.ErrNoProcess) {
		return true, nil
	}
	return p.Exiting, err
}

// rpcHandle names one process by pid and start time: macOS has no pidfd.
type rpcHandle struct {
	pid   int
	start string
}

func openRPCHandle(pid int) (*rpcHandle, error) {
	start, err := rpcProcStartTime(pid)
	if err != nil {
		return nil, err
	}
	return &rpcHandle{pid: pid, start: start}, nil
}

func (h *rpcHandle) close() {}

func (h *rpcHandle) running() bool {
	start, err := rpcProcStartTime(h.pid)
	if err != nil || start != h.start {
		return false
	}
	dead, err := rpcProcDead(h.pid)
	return err == nil && !dead
}

func (h *rpcHandle) kill() {
	if h.running() {
		_ = syscall.Kill(h.pid, syscall.SIGKILL)
	}
}

// alive reports whether the process is still running after d.
func (h *rpcHandle) alive(d time.Duration) bool {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if !h.running() {
			return false
		}
	}
	return h.running()
}
