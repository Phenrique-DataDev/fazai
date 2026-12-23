//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

var errOpenCodeNestedMount = errors.New("nested mount point left in place")

// lockOpenCodeSession creates the session root's only lock marker. The marker is written and
// locked while it still has a private temporary name, then exposed by a no-replace rename, so a
// cleaner can never observe a valid unlocked marker for a root whose session is still being
// prepared. The returned release must run after the private root has been removed.
func lockOpenCodeSession(priv *privateDir) (func() error, error) {
	if priv == nil || priv.root == "" {
		return nil, fmt.Errorf("agent: OpenCode private directory is not initialized")
	}
	if !isOpenCodeSessionDirName(filepath.Base(priv.root)) {
		return nil, fmt.Errorf("agent: OpenCode private directory does not use the session prefix")
	}
	if err := verifyPrivateRoot(priv.root); err != nil {
		return nil, fmt.Errorf("agent: verify OpenCode private directory before locking: %w", err)
	}

	token, contents, err := newOpenCodeMarkerContents()
	if err != nil {
		return nil, err
	}
	tmpPath := filepath.Join(priv.root, openCodeSessionLockName+".creating-"+token)
	finalPath := filepath.Join(priv.root, openCodeSessionLockName)

	fd, err := unix.Open(tmpPath, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("agent: create OpenCode session lock: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Close(fd)
			_ = os.Remove(tmpPath)
		}
	}()
	if err := unix.Fchmod(fd, 0o600); err != nil {
		return nil, fmt.Errorf("agent: secure OpenCode session lock: %w", err)
	}
	if err := writeOpenCodeLock(fd, contents); err != nil {
		return nil, fmt.Errorf("agent: write OpenCode session lock: %w", err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, fmt.Errorf("agent: lock OpenCode session marker: %w", err)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, tmpPath, unix.AT_FDCWD, finalPath, unix.RENAME_NOREPLACE); err != nil {
		return nil, fmt.Errorf("agent: expose OpenCode session lock: %w", err)
	}

	lock := &openCodeSessionLock{fd: fd}
	cleanup = false
	return lock.release, nil
}

func writeOpenCodeLock(fd int, contents []byte) error {
	for len(contents) != 0 {
		n, err := unix.Write(fd, contents)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		contents = contents[n:]
	}
	return nil
}

type openCodeSessionLock struct {
	mu sync.Mutex
	fd int
}

func (l *openCodeSessionLock) release() error {
	l.mu.Lock()
	fd := l.fd
	l.fd = -1
	l.mu.Unlock()
	if fd < 0 {
		return nil
	}
	if err := unix.Close(fd); err != nil {
		return fmt.Errorf("agent: release OpenCode session lock: %w", err)
	}
	return nil
}

// cleanStaleOpenCodeDirs scans the caller's verified XDG_RUNTIME_DIR memory filesystem. Unlike
// private directory creation it has no /dev/shm fallback: without an absolute verified runtime
// directory there is no trusted bounded location to scan.
func cleanStaleOpenCodeDirs(baseEnv []string) error {
	cleaner := openCodeStaleCleaner{scanCWDs: scanSameUIDCWDs}
	return cleaner.clean(baseEnv)
}

type openCodeCWDScanner func() (map[string]struct{}, error)

type openCodeStaleCleaner struct {
	scanCWDs openCodeCWDScanner
	// beforeRemove is used only by tests to hold the post-lock replacement race open.
	beforeRemove func(root string)
}

func (c openCodeStaleCleaner) clean(baseEnv []string) error {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	runtimeDir := envValue(baseEnv, "XDG_RUNTIME_DIR")
	if runtimeDir == "" || !filepath.IsAbs(runtimeDir) {
		return fmt.Errorf("agent: XDG_RUNTIME_DIR is not an absolute path; stale OpenCode session directories left in place")
	}
	if err := verifyMemoryDir(runtimeDir); err != nil {
		return fmt.Errorf("agent: XDG_RUNTIME_DIR is not a verified memory filesystem: %w", err)
	}
	base, err := openNoSymlinkDir(runtimeDir)
	if err != nil {
		return fmt.Errorf("agent: open XDG runtime directory for stale OpenCode cleanup: %w", err)
	}
	defer base.Close()

	names, err := base.Readdirnames(-1)
	if err != nil {
		return fmt.Errorf("agent: read XDG runtime directory for stale OpenCode cleanup: %w", err)
	}
	var candidates []string
	for _, name := range names {
		if isOpenCodeSessionDirName(name) {
			candidates = append(candidates, name)
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	scan := c.scanCWDs
	if scan == nil {
		scan = scanSameUIDCWDs
	}
	cwds, err := scan()
	if err != nil {
		return fmt.Errorf("agent: process working directory scan incomplete; stale OpenCode session directories left in place: %w", err)
	}
	var errs []error
	for _, name := range candidates {
		if err := c.cleanOne(base, filepath.Join(runtimeDir, name), name, cwds); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (c openCodeStaleCleaner) cleanOne(base *os.File, rootPath, name string, cwds map[string]struct{}) error {
	baseFD := int(base.Fd())
	root, err := openChildNoFollow(baseFD, name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		if openCodeGone(err) || errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EACCES) ||
			errors.Is(err, unix.EPERM) || errors.Is(err, unix.EXDEV) {
			return nil
		}
		return fmt.Errorf("open session directory: %w", err)
	}
	defer root.Close()

	// The path check reuses the private-root contract; the descriptor check then pins the
	// object actually being cleaned so a replaced path cannot redirect deletion.
	if err := verifyPrivateRoot(rootPath); err != nil {
		return nil
	}
	rootStat, err := verifyOpenCodeRootFD(root)
	if err != nil {
		return nil
	}

	marker, err := openChildNoFollow(int(root.Fd()), openCodeSessionLockName, unix.O_RDONLY|unix.O_NONBLOCK)
	if err != nil {
		return nil
	}
	defer marker.Close()
	if err := verifyOpenCodeMarkerFD(marker); err != nil {
		return nil
	}
	contents, err := readOpenCodeMarker(marker)
	if err != nil || !validOpenCodeMarker(contents) {
		return nil
	}
	if err := unix.Flock(int(marker.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil
		}
		return fmt.Errorf("lock stale session marker: %w", err)
	}

	if openCodeCWDInUse(rootPath, cwds) {
		return nil
	}
	if same, err := openCodeSameChild(baseFD, name, rootStat); err != nil {
		if openCodeGone(err) {
			return nil
		}
		return fmt.Errorf("recheck session directory: %w", err)
	} else if !same {
		return nil
	}

	if c.beforeRemove != nil {
		c.beforeRemove(rootPath)
		if same, err := openCodeSameChild(baseFD, name, rootStat); err != nil {
			if openCodeGone(err) {
				return nil
			}
			return fmt.Errorf("recheck session directory after replacement window: %w", err)
		} else if !same {
			return nil
		}
	}
	if err := emptyOpenCodeDir(root, 0, openCodeSessionLockName); err != nil {
		if openCodeGone(err) {
			return nil
		}
		return fmt.Errorf("empty session directory: %w", err)
	}
	if same, err := openCodeSameChild(baseFD, name, rootStat); err != nil {
		if openCodeGone(err) {
			return nil
		}
		return fmt.Errorf("recheck emptied session directory: %w", err)
	} else if !same {
		return nil
	}
	if err := verifyOnlyOpenCodeMarkerRemains(root); err != nil {
		if openCodeGone(err) {
			return nil
		}
		return fmt.Errorf("verify session directory holds only the lock marker: %w", err)
	}
	if err := unlinkOpenCodeChild(int(root.Fd()), openCodeSessionLockName, 0); err != nil {
		return fmt.Errorf("remove session lock marker: %w", err)
	}
	if same, err := openCodeSameChild(baseFD, name, rootStat); err != nil {
		if openCodeGone(err) {
			return nil
		}
		return fmt.Errorf("recheck session directory before removal: %w", err)
	} else if !same {
		return nil
	}
	if err := unix.Unlinkat(baseFD, name, unix.AT_REMOVEDIR); err != nil {
		if openCodeGone(err) || errors.Is(err, unix.ENOTDIR) {
			return nil
		}
		return fmt.Errorf("remove session directory: %w", err)
	}
	return nil
}

func openNoSymlinkDir(path string) (*os.File, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func openChildNoFollow(dirfd int, name string, flags int) (*os.File, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return nil, fmt.Errorf("invalid child name")
	}
	fd, err := unix.Openat2(dirfd, name, &unix.OpenHow{
		Flags:   uint64(flags | unix.O_CLOEXEC),
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func verifyOnlyOpenCodeMarkerRemains(root *os.File) error {
	fd, err := unix.Openat2(int(root.Fd()), ".", &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return err
	}
	check := os.NewFile(uintptr(fd), ".")
	defer check.Close()
	entries, err := check.ReadDir(-1)
	if err != nil {
		return err
	}
	foundMarker := false
	for _, entry := range entries {
		if entry.Name() == openCodeSessionLockName {
			foundMarker = true
			continue
		}
		return fmt.Errorf("unexpected entries remain")
	}
	if !foundMarker {
		return fmt.Errorf("lock marker is missing")
	}
	return nil
}

func verifyOpenCodeRootFD(root *os.File) (unix.Stat_t, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &st); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return st, fmt.Errorf("not a directory")
	}
	if st.Mode&0o7777 != 0o700 {
		return st, fmt.Errorf("mode %04o, want 0700", st.Mode&0o7777)
	}
	if int(st.Uid) != os.Geteuid() {
		return st, fmt.Errorf("owned by uid %d, want %d", st.Uid, os.Geteuid())
	}
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(int(root.Fd()), &sfs); err != nil {
		return st, err
	}
	switch sfs.Type {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return st, nil
	default:
		return st, fmt.Errorf("filesystem type %#x is not tmpfs or ramfs", uint64(sfs.Type))
	}
}

func verifyOpenCodeMarkerFD(marker *os.File) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(marker.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("not a regular file")
	}
	if st.Mode&0o7777 != 0o600 {
		return fmt.Errorf("mode %04o, want 0600", st.Mode&0o7777)
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, want %d", st.Uid, os.Geteuid())
	}
	if st.Nlink != 1 {
		return fmt.Errorf("has %d hard links, want one", st.Nlink)
	}
	return nil
}

func openCodeSameChild(dirfd int, name string, want unix.Stat_t) (bool, error) {
	var got unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &got, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return false, err
	}
	return got.Mode&unix.S_IFMT == unix.S_IFDIR && got.Dev == want.Dev && got.Ino == want.Ino, nil
}

func emptyOpenCodeDir(dir *os.File, depth int, skipName string) error {
	if depth >= openCodeSessionMaxTreeDepth {
		return fmt.Errorf("directory nesting is too deep")
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var errs []error
	for _, entry := range entries {
		name := entry.Name()
		if name == skipName {
			continue
		}
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			errs = append(errs, fmt.Errorf("invalid directory entry"))
			continue
		}
		if err := removeOpenCodeChild(int(dir.Fd()), name, depth); err != nil && !openCodeGone(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func removeOpenCodeChild(parentFD int, name string, depth int) error {
	var st unix.Stat_t
	if err := unix.Fstatat(parentFD, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unlinkOpenCodeChild(parentFD, name, 0)
	}
	child, err := openChildNoFollow(parentFD, name, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		// A nested mount is foreign storage: leave its mountpoint behind rather than crossing
		// into it. The error stops marker removal so cleanup can be retried after it unmounts.
		if errors.Is(err, unix.EXDEV) {
			return errOpenCodeNestedMount
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return unlinkOpenCodeChild(parentFD, name, 0)
		}
		return err
	}
	defer child.Close()
	var opened unix.Stat_t
	if err := unix.Fstat(int(child.Fd()), &opened); err != nil {
		return err
	}
	if opened.Dev != st.Dev || opened.Ino != st.Ino {
		return fmt.Errorf("directory changed before removal")
	}
	if err := emptyOpenCodeDir(child, depth+1, ""); err != nil {
		return err
	}
	if same, err := openCodeSameChild(parentFD, name, st); err != nil {
		return err
	} else if !same {
		return fmt.Errorf("directory replaced during removal")
	}
	return unlinkOpenCodeChild(parentFD, name, unix.AT_REMOVEDIR)
}

func unlinkOpenCodeChild(parentFD int, name string, flags int) error {
	if err := unix.Unlinkat(parentFD, name, flags); err != nil && !openCodeGone(err) {
		return err
	}
	return nil
}

func openCodeGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) ||
		errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ESRCH) || errors.Is(err, unix.ESTALE)
}

func openCodeCWDInUse(root string, cwds map[string]struct{}) bool {
	root = filepath.Clean(root)
	for cwd := range cwds {
		cwd = filepath.Clean(cwd)
		if cwd == root || strings.HasPrefix(cwd, root+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

func scanSameUIDCWDs() (map[string]struct{}, error) {
	return scanSameUIDCWDsIn("/proc")
}

func scanSameUIDCWDsIn(procRoot string) (map[string]struct{}, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("read process directory: %w", err)
	}
	uid := os.Geteuid()
	cwds := make(map[string]struct{})
	var firstErr error
	for _, entry := range entries {
		name := entry.Name()
		if !openCodeNumeric(name) {
			continue
		}
		proc := filepath.Join(procRoot, name)
		st, err := os.Lstat(proc)
		if err != nil {
			if !openCodeGone(err) && firstErr == nil {
				firstErr = fmt.Errorf("inspect process %s: %w", name, err)
			}
			continue
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			if firstErr == nil {
				firstErr = fmt.Errorf("inspect process %s: owner information unavailable", name)
			}
			continue
		}
		if int(sys.Uid) != uid {
			continue
		}
		cwd, err := os.Readlink(filepath.Join(proc, "cwd"))
		if err != nil {
			if !openCodeGone(err) && firstErr == nil {
				firstErr = fmt.Errorf("inspect process %s working directory: %w", name, err)
			}
			continue
		}
		if cwd != "" {
			cwds[filepath.Clean(cwd)] = struct{}{}
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return cwds, nil
}

func openCodeNumeric(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
