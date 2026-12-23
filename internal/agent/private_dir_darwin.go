package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// macOS has no memory filesystem a normal user can mount, so private trees are on disk, as on
// Windows: ~/Library/Caches/fazai/private, among the files macOS treats as disposable. Every folder
// on the way must belong to the user and be closed to writes by anyone else, so nobody can swap
// one. Codex sessions add their own guard against screenshots reaching the tree (codex_logs_darwin.go),
// and OpenCode, which stores them, is refused (opencode_config_darwin.go).

// privateLockName marks a root made here. Its owner holds an exclusive lock on it for as long as it
// uses the tree, and the system drops that lock when the process ends, however it ends. An
// unlocked marker is therefore a leftover.
const privateLockName = ".fazai-private.lock"

// privateBase is what a root needs after it was made: its identity, so a directory that takes its
// place is never deleted, and the held lock.
type privateBase struct {
	id   dirID
	lock *os.File
}

// dirID identifies a directory on this machine, whatever its path.
type dirID struct {
	dev int32
	ino uint64
}

// newPrivateDir creates a private root under the first usable base: an absolute XDG_RUNTIME_DIR
// (nobody has one by default, but it wins as on Linux, and tests use it), then the user's caches.
func newPrivateDir(env []string, prefix string) (*privateDir, error) {
	if prefix == "" {
		prefix = "fazai-"
	}
	// '*' would move os.MkdirTemp's random part.
	if err := checkPrivateName("directory prefix", prefix); err != nil || strings.Contains(prefix, "*") {
		return nil, fmt.Errorf("agent: invalid private directory prefix %q", prefix)
	}
	var reasons []string
	for _, find := range privateBases(env) {
		base, err := find(true)
		if err == nil {
			var d *privateDir
			if d, err = makePrivateRoot(base, prefix); err == nil {
				return d, nil
			}
		}
		reasons = append(reasons, err.Error())
	}
	return nil, fmt.Errorf("agent: no private directory for agent state (%s)", strings.Join(reasons, "; "))
}

// privateBases returns how to find each base, in order. A base below the caches folder is made on
// the way when create is set; otherwise a missing one reports fs.ErrNotExist.
func privateBases(env []string) []func(create bool) (string, error) {
	var bases []func(bool) (string, error)
	if rt := envValue(env, "XDG_RUNTIME_DIR"); filepath.IsAbs(rt) {
		bases = append(bases, func(bool) (string, error) { return trustedDir(rt) })
	}
	return append(bases, func(create bool) (string, error) { return cachesBase(envValue(env, "HOME"), create) })
}

// trustedDir resolves a folder the user named and checks it. Links in the user's own value are
// theirs to choose; Codex also needs the resolved path, because it reports its home resolved.
func trustedDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if err := verifyOwnedDir(resolved); err != nil {
		return "", fmt.Errorf("%s: %w", resolved, err)
	}
	var sfs unix.Statfs_t
	if err := unix.Statfs(resolved, &sfs); err != nil {
		return "", fmt.Errorf("%s: stat filesystem: %w", resolved, err)
	}
	if sfs.Flags&unix.MNT_LOCAL == 0 {
		return "", fmt.Errorf("%s is not on a local disk", resolved)
	}
	return resolved, nil
}

// cachesBase walks from home to Library/Caches/fazai/private. No element below home may be a link.
func cachesBase(home string, create bool) (string, error) {
	path, err := trustedDir(home)
	if err != nil {
		return "", fmt.Errorf("home folder: %w", err)
	}
	for _, name := range []string{"Library", "Caches", "fazai", "private"} {
		path = filepath.Join(path, name)
		if create {
			if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
		}
		if err := verifyOwnedDir(path); err != nil {
			return "", fmt.Errorf("%s: %w", path, err)
		}
	}
	// An existing folder with wider access is refused, never narrowed: something else made it.
	if err := verifyPrivateRoot(path); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return path, nil
}

// makePrivateRoot makes one fresh locked root in a verified base.
func makePrivateRoot(base, prefix string) (_ *privateDir, retErr error) {
	dir, err := os.MkdirTemp(base, prefix)
	if err != nil {
		return nil, fmt.Errorf("create private directory: %w", err)
	}
	defer func() {
		if retErr != nil {
			if err := os.RemoveAll(dir); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("remove unfinished private directory: %w", err))
			}
		}
	}()
	if err := verifyPrivateRoot(dir); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	id, err := readDirID(dir)
	if err != nil {
		return nil, err
	}
	lock, err := openPrivateLock(dir, true)
	if err != nil {
		return nil, fmt.Errorf("lock private directory: %w", err)
	}
	return &privateDir{root: dir, base: privateBase{id: id, lock: lock}}, nil
}

// openPrivateLock opens a root's marker with an exclusive lock, taken in the same system call
// (O_EXLOCK), so a new marker is never seen unlocked. A marker another process holds is EAGAIN.
func openPrivateLock(root string, create bool) (*os.File, error) {
	path := filepath.Join(root, privateLockName)
	flags := unix.O_RDWR | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_EXLOCK | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT | unix.O_EXCL
	}
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	// Non-blocking was only for the lock.
	if err := unix.SetNonblock(fd, false); err != nil {
		_ = unix.Close(fd)
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// mkdirPlatform creates one new 0700 subdirectory directly under the private root.
func (d *privateDir) mkdirPlatform(name string) (string, error) {
	if err := verifyPrivateRoot(d.root); err != nil {
		return "", fmt.Errorf("verify private directory: %w", err)
	}
	path := filepath.Join(d.root, name)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", fmt.Errorf("create private %s directory: %w", name, err)
	}
	if err := verifyPrivateRoot(path); err != nil {
		return "", fmt.Errorf("verify private %s directory: %w", name, err)
	}
	return path, nil
}

// verifyBeforeRemove refuses to delete anything but the directory this process made. It then
// empties it, all but the marker, and only after that lets go of the lock: a removal that fails or
// is cut short leaves a marked tree, which the next start can still recognize and clean. os.RemoveAll
// deletes links without following them, so the user's Codex login stays.
func (d *privateDir) verifyBeforeRemove() error {
	if err := verifyPrivateRoot(d.root); err != nil {
		return err
	}
	id, err := readDirID(d.root)
	if err != nil {
		return err
	}
	if id != d.base.id {
		return errors.New("another directory took its place")
	}
	entries, err := os.ReadDir(d.root)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.Name() != privateLockName {
			errs = append(errs, os.RemoveAll(filepath.Join(d.root, e.Name())))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if d.base.lock != nil {
		_ = d.base.lock.Close()
		d.base.lock = nil
	}
	return nil
}

// rootHeld is always false: macOS removes a directory that is still some process's cwd.
func (d *privateDir) rootHeld(error) bool { return false }

// cleanStaleOpenCodeDirs removes every private tree a crash left behind, whichever agent or check
// it was for: OpenCode makes none here. It touches only roots with an unlocked marker.
func cleanStaleOpenCodeDirs(env []string) error {
	if env == nil {
		env = os.Environ()
	}
	var errs []error
	for _, find := range privateBases(env) {
		base, err := find(false)
		if err == nil {
			err = cleanStalePrivateDirs(base)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func cleanStalePrivateDirs(base string) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		root := filepath.Join(base, e.Name())
		if !strings.HasPrefix(e.Name(), "fazai-") || verifyPrivateRoot(root) != nil {
			continue
		}
		id, err := readDirID(root)
		if err != nil {
			continue
		}
		// No marker, or one that is locked or isn't a plain file: not ours to delete.
		lock, err := openPrivateLock(root, false)
		if err != nil {
			continue
		}
		stale := &privateDir{root: root, base: privateBase{id: id, lock: lock}}
		if err := stale.remove(); err != nil {
			_ = lock.Close()
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// verifyOwnedDir checks a real directory (not a link) that belongs to the user and that nobody else
// can write to.
func verifyOwnedDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.New("not a directory")
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	if perm := st.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("others can write to it (mode %04o)", perm)
	}
	return nil
}

// verifyPrivateRoot checks a directory only the user can open: 0700 and theirs.
func verifyPrivateRoot(path string) error {
	if err := verifyOwnedDir(path); err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("mode %04o, want 0700", perm)
	}
	return nil
}

func readDirID(path string) (dirID, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return dirID{}, &fs.PathError{Op: "lstat", Path: path, Err: err}
	}
	return dirID{st.Dev, st.Ino}, nil
}
