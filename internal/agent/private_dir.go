package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"
)

// privateDir is a unique directory tree only the current user can reach. Agent children get
// their config, home, caches, state and empty working directory beneath it, and remove deletes
// the whole tree. On Linux it lives on a verified memory filesystem (tmpfs or ramfs) with mode
// 0700; on Windows it lives under LOCALAPPDATA with a protected DACL granting only the user; on
// macOS it is a 0700 folder on disk, under the user's caches.
type privateDir struct {
	root string
	// base is the trusted, already verified parent the root was created in: on Windows the
	// root is re-verified against it before every use or removal.
	base privateBase

	mu   sync.Mutex
	gone bool
}

// checkPrivateName refuses dot elements, separators and NUL, as Linux always has. Windows
// applies winsys.CheckWindowsName on top (backslash, colon, device names and more).
func checkPrivateName(kind, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("agent: invalid private %s %q", kind, name)
	}
	return nil
}

// mkdir creates one new private subdirectory directly under the root and verifies it. It fails
// if anything already has that name.
func (d *privateDir) mkdir(name string) (string, error) {
	if d == nil || d.root == "" {
		return "", fmt.Errorf("agent: private directory is not initialized")
	}
	if err := checkPrivateName("subdirectory", name); err != nil {
		return "", err
	}
	return d.mkdirPlatform(name)
}

// remove deletes the private tree. It is idempotent so error paths and normal cleanup can both
// call it safely; the cleanup function returned in a launch spec wraps this.
func (d *privateDir) remove() error {
	if d == nil || d.root == "" {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gone {
		return nil
	}
	if err := d.verifyBeforeRemove(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			d.gone = true
			return nil
		}
		return fmt.Errorf("remove private directory %s: %w", d.root, err)
	}
	err := os.RemoveAll(d.root)
	if err != nil {
		err = retryHeldRemove(err, d.rootHeld, d.verifyBeforeRemove, func() error { return os.Remove(d.root) })
	}
	if err != nil {
		return fmt.Errorf("remove private directory %s: %w", d.root, err)
	}
	d.gone = true
	return nil
}

// A child that just exited can keep its working directory open for a moment on Windows.
const (
	heldRemoveLimit = 500 * time.Millisecond
	heldRemoveStep  = 25 * time.Millisecond
)

// retryHeldRemove retries remove while held says the last error means the emptied root is still
// open elsewhere, for at most heldRemoveLimit. check runs before every try. A refused check or
// any other error stops at once and is reported together with the error that was being retried.
func retryHeldRemove(err error, held func(error) bool, check, remove func() error) error {
	for start := time.Now(); held(err) && time.Since(start) < heldRemoveLimit; {
		time.Sleep(heldRemoveStep)
		next := check()
		if next == nil {
			next = remove()
			if held(next) {
				err = next
				continue
			}
		}
		if next == nil || errors.Is(next, fs.ErrNotExist) {
			return nil
		}
		return errors.Join(err, next)
	}
	return err
}

// PrivateTree is the exported face of privateDir for other packages (health probes) that must
// prepare the same isolated per-run tree as agent sessions.
type PrivateTree struct{ d *privateDir }

// NewPrivateTree creates a fresh private tree as agent sessions do, from the base environment
// env (nil means os.Environ()). prefix names the tree, e.g. "fazai-health-".
func NewPrivateTree(env []string, prefix string) (*PrivateTree, error) {
	if env == nil {
		env = os.Environ()
	}
	d, err := newPrivateDir(env, prefix)
	if err != nil {
		return nil, err
	}
	return &PrivateTree{d: d}, nil
}

// Root returns the tree's absolute root path.
func (t *PrivateTree) Root() string { return t.d.root }

// Mkdir creates one new private subdirectory directly under the root.
func (t *PrivateTree) Mkdir(name string) (string, error) { return t.d.mkdir(name) }

// Remove deletes the whole tree. It is idempotent.
func (t *PrivateTree) Remove() error { return t.d.remove() }

// envKeyEqual reports whether two environment keys name the same variable as the platform
// sees it: exactly on Linux, case-insensitively on Windows (envFold).
func envKeyEqual(a, b string) bool { return envFold(a) == envFold(b) }

// envValue returns the last value for key in a KEY=VALUE environment slice. Keys match as the
// platform matches them: exactly on Linux, case-insensitively on Windows.
func envValue(env []string, key string) string {
	value := ""
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if ok && envKeyEqual(k, key) {
			value = v
		}
	}
	return value
}
