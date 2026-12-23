package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// testMemoryRoot is an isolated base for private trees. macOS has no memory filesystem: the shared
// tests put XDG_RUNTIME_DIR in this resolved temporary folder, never in the real caches.
func testMemoryRoot(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	return base
}

// verifyMemoryDir is what the shared tests ask of a private folder: here, 0700 and the user's.
func verifyMemoryDir(path string) error { return verifyPrivateRoot(path) }

func homeEnv(t *testing.T) (home string, env []string) {
	t.Helper()
	home = testMemoryRoot(t)
	return home, []string{"HOME=" + home}
}

func TestPrivateDirLivesInCaches(t *testing.T) {
	home, env := homeEnv(t)
	d, err := newPrivateDir(env, codexMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "Library", "Caches", "fazai", "private"); filepath.Dir(d.root) != want {
		t.Errorf("root %s is not in %s", d.root, want)
	}
	sub, err := d.mkdir("cwd")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Dir(d.root), d.root, sub} {
		if err := verifyPrivateRoot(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := d.mkdir("cwd"); err == nil {
		t.Error("an existing name was reused")
	}
	for range 2 {
		if err := d.remove(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Lstat(d.root); !os.IsNotExist(err) {
		t.Errorf("root remains: %v", err)
	}
}

func TestPrivateDirRefusesUnsafeBases(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, home string){
		"linked private folder": func(t *testing.T, home string) {
			parent := filepath.Join(home, "Library", "Caches", "fazai")
			mkdirFixturePrivate(t, parent)
			if err := os.Symlink(t.TempDir(), filepath.Join(parent, "private")); err != nil {
				t.Fatal(err)
			}
		},
		"linked caches": func(t *testing.T, home string) {
			mkdirFixturePrivate(t, filepath.Join(home, "Library"))
			if err := os.Symlink(t.TempDir(), filepath.Join(home, "Library", "Caches")); err != nil {
				t.Fatal(err)
			}
		},
		"shared caches": func(t *testing.T, home string) {
			mkdirFixturePrivate(t, filepath.Join(home, "Library", "Caches"))
			if err := os.Chmod(filepath.Join(home, "Library", "Caches"), 0o777); err != nil {
				t.Fatal(err)
			}
		},
		"readable private folder": func(t *testing.T, home string) {
			p := filepath.Join(home, "Library", "Caches", "fazai", "private")
			mkdirFixturePrivate(t, p)
			if err := os.Chmod(p, 0o755); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, env := homeEnv(t)
			spoil(t, home)
			if d, err := newPrivateDir(env, codexMemoryPrefix); err == nil {
				t.Fatalf("made %s", d.root)
			}
		})
	}
	for _, env := range [][]string{nil, {"HOME="}, {"HOME=relative"}} {
		if d, err := newPrivateDir(env, codexMemoryPrefix); err == nil {
			t.Errorf("%q: made %s", env, d.root)
		}
	}
	_, env := homeEnv(t)
	for _, prefix := range []string{"..", "a/b", "a*b"} {
		if _, err := newPrivateDir(env, prefix); err == nil {
			t.Errorf("prefix %q was accepted", prefix)
		}
	}
}

// A runtime folder others can write to is skipped, as on Linux.
func TestPrivateDirSkipsSharedRuntimeDir(t *testing.T) {
	home, env := homeEnv(t)
	shared := testMemoryRoot(t)
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	d, err := newPrivateDir(append(env, "XDG_RUNTIME_DIR="+shared), codexMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer d.remove()
	if !strings.HasPrefix(d.root, home+"/") {
		t.Errorf("root %s is not under %s", d.root, home)
	}
}

func TestPrivateDirRemoveKeepsAReplacement(t *testing.T) {
	_, env := homeEnv(t)
	d, err := newPrivateDir(env, codexMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(d.root, d.root+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(d.root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := d.remove(); err == nil {
		t.Fatal("removed a directory it did not make")
	}
	if _, err := os.Lstat(d.root); err != nil {
		t.Errorf("the replacement is gone: %v", err)
	}
}

// A removal that can't finish keeps the marker, so the next start still knows the tree is fazai's.
func TestPrivateDirFailedRemoveCanBeCleaned(t *testing.T) {
	_, env := homeEnv(t)
	d, err := newPrivateDir(env, codexMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	stuck, err := d.mkdir("stuck")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stuck, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
	if err := d.remove(); err == nil {
		t.Fatal("removed a tree it can't empty")
	}
	if _, err := os.Lstat(filepath.Join(d.root, privateLockName)); err != nil {
		t.Fatalf("the marker is gone: %v", err)
	}
	if err := d.base.lock.Close(); err != nil { // the process ends
		t.Fatal(err)
	}
	if err := os.Chmod(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CleanupStaleOpenCodeDirs(env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(d.root); !os.IsNotExist(err) {
		t.Errorf("the leftover remains: %v", err)
	}
}

func TestStaleCleanup(t *testing.T) {
	home, env := homeEnv(t)
	login := filepath.Join(home, "auth.json")
	if err := os.WriteFile(login, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CleanupStaleOpenCodeDirs(env); err != nil {
		t.Fatalf("nothing to clean: %v", err)
	}

	live, err := newPrivateDir(env, codexMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	crashed, err := newPrivateDir(env, "fazai-health-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(login, filepath.Join(crashed.root, "auth.json")); err != nil {
		t.Fatal(err)
	}
	// The system closes a dead process's files, which drops the lock.
	if err := crashed.base.lock.Close(); err != nil {
		t.Fatal(err)
	}
	base := filepath.Dir(live.root)
	unmarked := filepath.Join(base, "fazai-unmarked")
	linked := filepath.Join(base, "fazai-linked")
	mkdirFixturePrivate(t, unmarked)
	mkdirFixturePrivate(t, linked)
	if err := os.Symlink(login, filepath.Join(linked, privateLockName)); err != nil {
		t.Fatal(err)
	}

	if err := CleanupStaleOpenCodeDirs(env); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(crashed.root); !os.IsNotExist(err) {
		t.Errorf("the crashed tree remains: %v", err)
	}
	for _, p := range []string{live.root, unmarked, linked, login} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("cleanup removed %s: %v", p, err)
		}
	}
	if err := live.remove(); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateLockIsExclusive(t *testing.T) {
	_, env := homeEnv(t)
	d, err := newPrivateDir(env, codexMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	defer d.remove()
	if f, err := openPrivateLock(d.root, false); !errors.Is(err, unix.EAGAIN) {
		if f != nil {
			f.Close()
		}
		t.Fatalf("second lock = %v, want EAGAIN", err)
	}
}
