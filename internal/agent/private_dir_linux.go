//go:build linux

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// privateBase needs no state on Linux: the memory root is verified once at creation.
type privateBase struct{}

// mkdirPlatform creates one new 0700 subdirectory directly under the private root and verifies
// it is still memory-backed and owned by this process.
func (d *privateDir) mkdirPlatform(name string) (string, error) {
	path := filepath.Join(d.root, name)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", fmt.Errorf("create private %s directory: %w", name, err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return "", fmt.Errorf("secure private %s directory: %w", name, err)
	}
	if err := verifyPrivateRoot(path); err != nil {
		return "", fmt.Errorf("verify private %s directory: %w", name, err)
	}
	return path, nil
}

// verifyBeforeRemove keeps the Linux behavior: the root lives under a 0700 or sticky memory
// directory no one else can swap, so removal needs no extra check.
func (d *privateDir) verifyBeforeRemove() error { return nil }

// rootHeld is always false: Linux removes a directory that is still some process's cwd.
func (d *privateDir) rootHeld(error) bool { return false }

// newPrivateDir creates a private root under the first verified memory root: the user's
// XDG_RUNTIME_DIR from env (when it is an absolute path) and then /dev/shm. It fails closed if
// neither is a real directory on tmpfs or ramfs.
func newPrivateDir(env []string, prefix string) (*privateDir, error) {
	var candidates []string
	if rt := envValue(env, "XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		candidates = append(candidates, rt)
	}
	candidates = append(candidates, "/dev/shm")
	return newPrivateDirIn(candidates, prefix)
}

// openCodeSessionPrivateDir creates the session root on the user's verified runtime tmpfs. There
// is deliberately no /dev/shm fallback: the copied login database must live under
// XDG_RUNTIME_DIR, which only this user can reach.
func openCodeSessionPrivateDir(baseEnv []string) (*privateDir, error) {
	runtimeRoot := envValue(baseEnv, "XDG_RUNTIME_DIR")
	if runtimeRoot == "" {
		return nil, fmt.Errorf("agent: OpenCode sessions require XDG_RUNTIME_DIR on a verified tmpfs")
	}
	return newPrivateDirIn([]string{runtimeRoot}, openCodeSessionMemoryPrefix)
}

// newPrivateDirIn is newPrivateDir with an explicit candidate list, kept separate so the
// absent/unverified root path is testable without touching the host's /dev/shm.
func newPrivateDirIn(candidates []string, prefix string) (*privateDir, error) {
	if prefix == "" {
		prefix = "fazai-"
	}
	if prefix == "." || prefix == ".." || strings.ContainsAny(prefix, "/\x00") {
		return nil, fmt.Errorf("agent: invalid private directory prefix %q", prefix)
	}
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
		dir, err := os.MkdirTemp(base, prefix)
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
		return &privateDir{root: dir}, nil
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no candidate directories")
	}
	return nil, fmt.Errorf("agent: no verified tmpfs/ramfs directory for private state (%s)", strings.Join(reasons, "; "))
}

// verifyMemoryDir checks that path is a real directory (not a symlink) mounted on tmpfs or
// ramfs. /dev/shm is deliberately allowed even though its sticky 1777 mode is not private: the
// private root created beneath it is 0700 and owned by this process.
func verifyMemoryDir(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("not an absolute path")
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("is a symlink")
	}
	if !st.IsDir() {
		return fmt.Errorf("not a directory")
	}
	// A user's own 0700 base has no group/other write. Shared-writable bases are only safe
	// with the sticky bit (as on /dev/shm): others cannot remove our private root.
	if perm := st.Mode().Perm(); perm&0o022 != 0 && st.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("shared writable directory without sticky bit (mode %04o)", perm)
	}
	var sfs unix.Statfs_t
	if err := unix.Statfs(path, &sfs); err != nil {
		return fmt.Errorf("stat filesystem: %w", err)
	}
	switch sfs.Type {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return nil
	default:
		return fmt.Errorf("filesystem type %#x is not tmpfs or ramfs", uint64(sfs.Type))
	}
}

// verifyPrivateRoot checks the root we created ourselves: a real 0700 directory owned by this
// process on a memory filesystem.
func verifyPrivateRoot(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("not a directory")
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("mode %04o, want 0700", perm)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	if err := verifyMemoryDir(path); err != nil {
		return err
	}
	return nil
}
