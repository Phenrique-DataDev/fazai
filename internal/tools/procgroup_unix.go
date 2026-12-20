//go:build !windows

package tools

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// setProcGroup makes the command lead its own process group.
func setProcGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// joinGroup has nothing to do here: Setpgid already put the command in its group at fork.
func joinGroup(*exec.Cmd) error { return nil }

// releaseGroup has nothing to release: the group ends with its last process.
func releaseGroup(int) {}

// isNoChild reports the wait error that leaves group ownership unproven without a live child.
func isNoChild(err error) bool { return errors.Is(err, unix.ECHILD) }

// killGroup SIGKILLs the process group led by pid. A group that is already gone (ESRCH) is
// expected and not an error. Any other failure is reported, and the process we own is killed
// directly as a fallback so a stuck command cannot outlast its deadline. The caller holds the
// lock that keeps the leader unreaped.
func killGroup(cmd *exec.Cmd, pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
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
