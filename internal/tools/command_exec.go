package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"
)

// drainDelay bounds how long Wait lingers on output pipes that a process outside the command's
// group still holds open after the command itself is gone.
const drainDelay = 500 * time.Millisecond

// execRunner is the real Runner.
//
// Process-group guarantee: every command leads its own process group. A timeout, a cancel and
// (with ReapGroup) the command's own exit kill that group, which covers everything the command
// started unless it moved a child out of the group (setsid, setpgid). Such an escapee is not
// killed; if it keeps the output open the result says so (CmdResult.OutputIncomplete).
//
// The group is only ever signalled while the leader is still unreaped: its pid (the group id)
// cannot be reused until Wait reaps it, so a signal can never reach an unrelated process. The
// leader's exit is observed with waitid(WNOWAIT), which leaves it reapable, and a mutex orders
// the context watcher against the moment reaping begins.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, c Cmd) (CmdResult, error) {
	if len(c.Argv) == 0 {
		return CmdResult{}, errors.New("empty command")
	}
	if c.Detached && c.ReapGroup {
		return CmdResult{}, errors.New("a detached command cannot also reap its group")
	}
	if err := ctx.Err(); err != nil {
		return CmdResult{}, err
	}
	// Resolve the program in the PATH of the environment it will run with, not the daemon's:
	// exec.Command would consult the daemon's own PATH.
	path, err := lookPath(c.Argv[0], c.Env)
	if err != nil {
		return CmdResult{}, fmt.Errorf("start %s: %w", c.Argv[0], err)
	}
	// Not CommandContext: its own watcher could signal after the reap. ctx is handled below.
	cmd := exec.Command(path, c.Argv[1:]...)
	cmd.Args[0] = c.Argv[0]
	cmd.Dir = c.Dir
	// A nil Env would inherit the daemon's environment: always pass a non-nil one.
	cmd.Env = append([]string{}, c.Env...)
	setProcGroup(cmd)
	cmd.WaitDelay = drainDelay
	var stdout, stderr limitBuffer
	if !c.Detached {
		// Detached commands may leave a long-lived child (wl-copy serving the selection, a
		// launched app) that inherited our descriptors: with pipes, closing our end after
		// WaitDelay could SIGPIPE it. They get /dev/null instead and report only their exit.
		stdout.max, stderr.max = c.MaxOutput, c.MaxOutput
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
	}
	if len(c.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(c.Stdin)
	}
	if err := cmd.Start(); err != nil {
		return CmdResult{}, fmt.Errorf("start %s: %w", c.Argv[0], err)
	}
	pid := cmd.Process.Pid
	if err := joinGroup(cmd); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return CmdResult{}, fmt.Errorf("start %s: %w", c.Argv[0], err)
	}

	var (
		mu       sync.Mutex // orders group signals against the reap
		reaping  bool
		ctxKill  bool    // the group was killed because ctx ended
		killErrs []error // signals that failed for a reason other than "no such process"
		watchEnd = make(chan struct{})
		watchWG  sync.WaitGroup
	)
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		select {
		case <-ctx.Done():
			mu.Lock()
			if !reaping {
				ctxKill = true
				if err := killGroup(cmd, pid); err != nil {
					killErrs = append(killErrs, err)
				}
			}
			mu.Unlock()
		case <-watchEnd:
		}
	}()

	werr := waitExit(pid)
	mu.Lock()
	if werr == nil && c.ReapGroup {
		// The leader is a zombie, not yet reaped, so its group id is still ours: stragglers
		// ("cmd &") must not outlive the command or hold the output open.
		if err := killGroup(cmd, pid); err != nil {
			killErrs = append(killErrs, err)
		}
	}
	// From here the pid may be reused: nothing signals the group again.
	reaping = true
	killed := ctxKill
	var kerr error
	if len(killErrs) > 0 {
		kerr = &GroupKillError{Err: errors.Join(killErrs...)}
	}
	mu.Unlock()
	if werr != nil && !isNoChild(werr) {
		// Group ownership is unproven: only the process we still hold a handle on is killed.
		_ = cmd.Process.Kill()
	}
	exitErr := cmd.Wait()
	close(watchEnd)
	watchWG.Wait()
	releaseGroup(pid)

	res := CmdResult{
		Stdout: stdout.buf.Bytes(), Stderr: stderr.buf.Bytes(),
		StdoutDropped: stdout.dropped, StderrDropped: stderr.dropped,
	}
	if killed {
		res.ExitCode = -1
		// errors.Join keeps errors.Is(err, ctx.Err()) true and still reports a failed signal.
		return res, errors.Join(ctx.Err(), kerr)
	}
	if kerr != nil {
		return res, kerr
	}
	var ee *exec.ExitError
	switch {
	case exitErr == nil:
	case errors.Is(exitErr, exec.ErrWaitDelay):
		// The command succeeded but something outside its group kept the output open.
		res.OutputIncomplete = true
	case errors.As(exitErr, &ee):
		res.ExitCode = ee.ExitCode()
	default:
		return res, fmt.Errorf("wait %s: %w", c.Argv[0], exitErr)
	}
	if werr != nil {
		return res, fmt.Errorf("wait for %s to exit: %w", c.Argv[0], werr)
	}
	return res, nil
}

// limitBuffer keeps the first max bytes written and counts the rest. Write always succeeds so the
// child never blocks or gets SIGPIPE on a chatty command.
type limitBuffer struct {
	buf     bytes.Buffer
	max     int
	dropped int64
}

func (l *limitBuffer) Write(p []byte) (int, error) {
	room := l.max - l.buf.Len()
	if room < 0 {
		room = 0
	}
	if room > len(p) {
		room = len(p)
	}
	l.buf.Write(p[:room])
	l.dropped += int64(len(p) - room)
	return len(p), nil
}
