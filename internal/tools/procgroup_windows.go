//go:build windows

package tools

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// groups holds one Job Object per running command: the Windows process group.
var groups winsys.Groups

// setProcGroup prepares the command; the job itself is attached right after Start. Console
// programs get no console window of their own: the daemon has none to share, and a flashing
// window would steal focus from what the agent is working on.
func setProcGroup(cmd *exec.Cmd) {
	rawShellLine(cmd)
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// joinGroup puts the just-started command in a job of its own, so a timeout or cancel ends
// everything it started afterwards.
func joinGroup(cmd *exec.Cmd) error { return groups.Start(cmd.Process.Pid) }

// isNoChild never applies: a process handle, not a parent relationship, proves ownership here.
func isNoChild(error) bool { return false }

// killGroup ends the command's job. Without a job (it could not be created) the process we own
// is killed directly, the same fallback as a failed group signal on Linux.
func killGroup(cmd *exec.Cmd, pid int) error {
	ok, err := groups.Kill(pid)
	if ok && err == nil {
		return nil
	}
	if kerr := cmd.Process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
		return fmt.Errorf("terminate job of process %d: %v (and killing the process: %v)", pid, err, kerr)
	}
	if err != nil {
		return fmt.Errorf("terminate job of process %d: %w (the process itself was killed)", pid, err)
	}
	return nil
}

// releaseGroup closes the job once the command is reaped and nothing may signal it again.
func releaseGroup(pid int) { groups.Release(pid) }

func waitExit(pid int) error { return winsys.WaitExit(pid) }

// lookPath resolves name like exec.LookPath but against the PATH in env, trying PATHEXT
// extensions. A name with a path separator is used as is. Relative PATH entries are skipped.
func lookPath(name string, env []string) (string, error) {
	if strings.ContainsAny(name, `/\`) {
		return name, nil
	}
	pathVar, pathExt := "", ""
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(k) {
		case "PATH":
			pathVar = v
		case "PATHEXT":
			pathExt = v
		}
	}
	if pathExt == "" {
		pathExt = ".COM;.EXE;.BAT;.CMD"
	}
	exts := []string{""}
	if filepath.Ext(name) == "" {
		exts = filepath.SplitList(strings.ToLower(pathExt))
	}
	for _, dir := range filepath.SplitList(pathVar) {
		if !filepath.IsAbs(dir) {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				return p, nil
			}
		}
	}
	return "", exec.ErrNotFound
}
