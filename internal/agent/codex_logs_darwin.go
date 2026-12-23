package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Codex keeps no history of an ephemeral thread, but it copies its own trace log into a SQLite
// database, and its request traces hold whole requests, screenshots included. Only a filter inside
// Codex leaves those lines out. That is not enough for a tree on disk, so on macOS Codex gets no
// log database at all.

// codexNewestVersion is the newest Codex release line whose source was read for what it writes to
// disk (CodexVersionTooNew). Raise it only after checking again: the log database, the ephemeral
// thread and every new file under CODEX_HOME.
var codexNewestVersion = [2]int{0, 179}

// blockCodexLogs makes a plain file and returns its path for Codex's log_dir. Codex can't make a
// folder there, so the database never opens and Codex runs without it. The strict config refuses
// a Codex that no longer knows log_dir.
func blockCodexLogs(root string) (string, error) {
	path := filepath.Join(root, "no-logs")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return "", fmt.Errorf("block Codex logs: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("block Codex logs: %w", err)
	}
	return path, nil
}

// checkCodexLogsBlocked confirms it on the running process group pgid. An organization's managed
// Codex settings outrank fazai's and can name another log folder, so it looks at the files Codex has
// open, wherever they are. Not being able to look is a failure too, and so is a group without the
// state database: Codex always holds that one, so the process that writes to disk isn't in view (a
// wrapper may have moved it to a group of its own).
func checkCodexLogsBlocked(ctx context.Context, pgid int, logDir string) error {
	st, err := os.Lstat(logDir)
	if err != nil || !st.Mode().IsRegular() || st.Size() != 0 {
		return errors.New("Codex replaced the file that blocks its log database")
	}
	// Part of macOS. It only lists open files, here of fazai's own child processes.
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-w", "-g", strconv.Itoa(pgid), "-Fn")
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LC_ALL=C"}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || len(out) == 0 {
		return errors.New("couldn't check which files Codex has open")
	}
	if listsCodexDatabase(string(out), "logs") {
		return errors.New("Codex opened a log database on disk")
	}
	if !listsCodexDatabase(string(out), "state") {
		return errors.New("couldn't find the databases Codex has open")
	}
	return nil
}

// listsCodexDatabase reports whether lsof's field output names a Codex database whose file name
// starts with prefix (logs_2.sqlite and state_5.sqlite today) or one of its side files.
func listsCodexDatabase(fields, prefix string) bool {
	for line := range strings.Lines(fields) {
		name, ok := strings.CutPrefix(strings.TrimSpace(line), "n")
		if base := filepath.Base(name); ok && strings.HasPrefix(base, prefix) && strings.Contains(base, ".sqlite") {
			return true
		}
	}
	return false
}
