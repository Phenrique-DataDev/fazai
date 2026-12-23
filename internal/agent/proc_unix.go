//go:build !windows

package agent

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// procGroup is an agent child and everything it starts: on POSIX the process group it leads.
// The group id is the leader's pid, so it is only ever signalled while the leader is unreaped.
type procGroup struct {
	pid int
}

// agentCommand builds the command for an agent CLI: name (or fallback) resolved to an absolute
// path now, so a later change of working directory cannot change which binary runs.
func agentCommand(name, fallback string, args, _ []string) (*exec.Cmd, error) {
	exe, err := resolveExecutable(name, fallback)
	if err != nil {
		return nil, err
	}
	return exec.Command(exe, args...), nil
}

// startProcGroup starts cmd as the leader of a new process group, so a kill also takes the
// children it starts (Claude's MCP proxy, an app-server's helpers).
func startProcGroup(cmd *exec.Cmd) (*procGroup, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &procGroup{pid: cmd.Process.Pid}, nil
}

// waitUnowned reports a waitExit failure after which the group may no longer be ours (ECHILD):
// nothing, not even the leader, may be killed then.
func (g *procGroup) waitUnowned(err error) bool { return errors.Is(err, unix.ECHILD) }

// abandon ends what it still can after waitExit failed: only the leader os/exec holds a handle
// on, never the group id, whose ownership is unproven.
func (g *procGroup) abandon(cmd *exec.Cmd, werr error) {
	if !g.waitUnowned(werr) {
		_ = cmd.Process.Kill()
	}
}

// release has nothing to free on POSIX: the group ends with its last process, and the
// straggler kill before the reap already covers it, as it always has. Cleanup is never gated.
func (g *procGroup) release() (drained bool, err error) { return true, nil }

// groupGone reports a kill failure that only means the group has already ended.
func groupGone(err error) bool { return errors.Is(err, syscall.ESRCH) }

// closeWriteEnd closes the parent's end of a child's stdin and then done. POSIX pipes are
// pollable, so this returns at once and also wakes a write blocked on the pipe.
func closeWriteEnd(f *os.File, done chan struct{}) {
	_ = f.Close()
	close(done)
}
