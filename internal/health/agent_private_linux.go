package health

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// privateDirCandidates lists the memory-backed roots to try: the user's absolute
// XDG_RUNTIME_DIR from env, then /dev/shm. There is no on-disk fallback: if none verifies,
// preparePrivateDir fails closed so CLI artifacts never leave memory.
func privateDirCandidates(env []string) []string {
	var candidates []string
	if rt := envValue(env, "XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		candidates = append(candidates, rt)
	}
	candidates = append(candidates, "/dev/shm")
	return candidates
}

// verifyMemoryDir checks that path is a real directory (not a symlink) on tmpfs or ramfs, and
// that a shared-writable base is sticky (as /dev/shm is) so another user cannot remove our root.
func verifyMemoryDir(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("not an absolute path")
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("is a symlink")
	}
	if !st.IsDir() {
		return errors.New("not a directory")
	}
	if perm := st.Mode().Perm(); perm&0o022 != 0 && st.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("shared writable directory without sticky bit (mode %04o)", perm)
	}
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(path, &sfs); err != nil {
		return fmt.Errorf("stat filesystem: %w", err)
	}
	switch uint64(sfs.Type) {
	case tmpfsMagic, ramfsMagic:
		return nil
	default:
		return fmt.Errorf("filesystem type %#x is not tmpfs or ramfs", uint64(sfs.Type))
	}
}

// verifyPrivateRoot checks the root created beneath a verified memory base: a real 0700
// directory owned by this process on tmpfs or ramfs.
func verifyPrivateRoot(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return errors.New("not a directory")
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("mode %04o, want 0700", perm)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return verifyMemoryDir(path)
}

// preparePrivateDirIn tries each candidate base and creates a verified 0700 temp root beneath the
// first usable memory filesystem. It is the narrow seam for testing absent/unsafe bases.
func preparePrivateDirIn(candidates []string) (string, error) {
	var reasons []string
	for _, candidate := range candidates {
		base := filepath.Clean(candidate)
		if base == "." || base == "" || !filepath.IsAbs(base) {
			reasons = append(reasons, fmt.Sprintf("%q: not an absolute path", candidate))
			continue
		}
		if err := verifyMemoryDir(base); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		dir, err := os.MkdirTemp(base, "fazai-health-")
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			reasons = append(reasons, fmt.Sprintf("%s: chmod private directory: %v", base, err))
			continue
		}
		if err := verifyPrivateRoot(dir); err != nil {
			_ = os.RemoveAll(dir)
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		return dir, nil
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no candidate directories")
	}
	return "", fmt.Errorf("health: no verified tmpfs/ramfs directory for private state (%s)", strings.Join(reasons, "; "))
}

// defaultPrivateTree is the Linux private root for agent checks: a verified 0700 directory on a
// memory filesystem, never on disk.
func defaultPrivateTree(env []string) (*privateTree, error) {
	dir, err := preparePrivateDirIn(privateDirCandidates(env))
	if err != nil {
		return nil, err
	}
	return plainTree(dir), nil
}
