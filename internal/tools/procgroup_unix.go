//go:build !windows

package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// runProcess is execRunner's POSIX half.
//
// Process-group guarantee: every command leads its own process group. A timeout, a cancel and
// (with ReapGroup) the command's own exit kill that group, which covers everything the command
// started unless it moved a child out of the group (setsid, setpgid). Such an escapee is not
// killed; if it keeps the output open the result says so (CmdResult.OutputIncomplete).
//
// The group is only ever signalled while the leader is still unreaped: its pid (the group id)
// cannot be reused until Wait reaps it, so a signal can never reach an unrelated process. The
// leader's exit is observed with waitExit, which leaves it reapable, and a mutex orders
// the context watcher against the moment reaping begins.
func runProcess(ctx context.Context, c Cmd) (CmdResult, error) {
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = drainDelay
	var stdout, stderr limitBuffer
	if c.Lifetime != Detached {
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
	if c.Lifetime == Detached && c.KeepRunning {
		return waitOrLeave(ctx, cmd)
	}
	pid := cmd.Process.Pid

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
	if werr == nil && c.Lifetime == ReapGroup {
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
	if werr != nil && !errors.Is(werr, unix.ECHILD) {
		// Group ownership is unproven: only the process we still hold a handle on is killed.
		_ = cmd.Process.Kill()
	}
	exitErr := cmd.Wait()
	close(watchEnd)
	watchWG.Wait()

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
		res.OutputIncomplete = stdout.cut || stderr.cut
	default:
		return res, fmt.Errorf("wait %s: %w", c.Argv[0], exitErr)
	}
	if werr != nil {
		return res, fmt.Errorf("wait for %s to exit: %w", c.Argv[0], werr)
	}
	return res, nil
}

// waitOrLeave waits for cmd until ctx ends, and then leaves it running. The goroutine reaps it
// whenever it exits.
func waitOrLeave(ctx context.Context, cmd *exec.Cmd) (CmdResult, error) {
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-ctx.Done():
		return CmdResult{}, ctx.Err()
	case err := <-done:
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return CmdResult{ExitCode: ee.ExitCode()}, nil
		}
		if err != nil {
			return CmdResult{}, fmt.Errorf("wait %s: %w", cmd.Args[0], err)
		}
		return CmdResult{}, nil
	}
}

// killGroup SIGKILLs the process group led by pid. A group that is already gone (ESRCH) is
// expected and not an error. Any other failure is reported, and the process we own is killed
// directly as a fallback so a stuck command cannot outlast its deadline. The caller holds the
// lock that keeps the leader unreaped.
func killGroup(cmd *exec.Cmd, pid int) error {
	err := signalGroup(pid)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if kerr := cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
		return fmt.Errorf("signal process group %d: %w (and killing the process: %v)", pid, err, kerr)
	}
	return fmt.Errorf("signal process group %d: %w (the process itself was killed)", pid, err)
}

// lookPath resolves name like exec.LookPath but against the PATH in env. A name with a slash is
// used as is. Empty and relative PATH entries are skipped: they would depend on the working
// directory.
func lookPath(name string, env []string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	pathVar := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			pathVar = v
		}
	}
	for _, dir := range filepath.SplitList(pathVar) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}
