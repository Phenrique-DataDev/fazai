//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testMemoryRoot creates an isolated temp directory on a verified tmpfs/ramfs root. Tests put
// XDG_RUNTIME_DIR there so private directory creation and cleanup never touch the user's real
// runtime directory or disk.
func testMemoryRoot(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{os.Getenv("XDG_RUNTIME_DIR"), "/dev/shm"} {
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		if err := verifyMemoryDir(candidate); err != nil {
			continue
		}
		base, err := os.MkdirTemp(candidate, "fazai-test-")
		if err != nil {
			continue
		}
		if err := os.Chmod(base, 0o700); err != nil {
			_ = os.RemoveAll(base)
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(base) })
		return base
	}
	t.Skip("no tmpfs/ramfs directory is available for private directory tests")
	return ""
}

func TestVerifyMemoryDirRejectsUnverifiedPaths(t *testing.T) {
	base := testMemoryRoot(t)
	for name, path := range map[string]string{
		"procfs":     "/proc",
		"missing":    filepath.Join(base, "does-not-exist"),
		"regular":    filepath.Join(base, "file"),
		"symlink":    filepath.Join(base, "link"),
		"empty":      "",
		"relative":   "relative/path",
		"brokenlink": filepath.Join(base, "broken"),
	} {
		if name == "regular" {
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if name == "symlink" {
			dir := filepath.Join(base, "real")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(dir, path); err != nil {
				t.Fatal(err)
			}
		}
		if name == "brokenlink" {
			if err := os.Symlink(filepath.Join(base, "nope"), path); err != nil {
				t.Fatal(err)
			}
		}
		if err := verifyMemoryDir(path); err == nil {
			t.Errorf("%s (%q): verifyMemoryDir passed", name, path)
		}
	}
}

func TestNewPrivateDirInFailsClosedWithoutVerifiedRoot(t *testing.T) {
	for _, candidates := range [][]string{nil, {}, {"/proc", "/nonexistent-fazai-root"}} {
		dir, err := newPrivateDirIn(candidates, "fazai-test-")
		if err == nil || dir != nil {
			t.Fatalf("newPrivateDirIn(%v) = %v, %v; want error", candidates, dir, err)
		}
		if !strings.Contains(err.Error(), "no verified tmpfs/ramfs directory") {
			t.Fatalf("error = %v, want clear reason", err)
		}
	}
	for _, prefix := range []string{"../bad", "a/b", "bad\x00name"} {
		if _, err := newPrivateDirIn([]string{testMemoryRoot(t)}, prefix); err == nil {
			t.Errorf("prefix %q accepted", prefix)
		}
	}
}

func TestNewPrivateDirCreatesVerifiedTreeAndCleansUp(t *testing.T) {
	base := testMemoryRoot(t)
	dir, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=" + base}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir.root, base+string(os.PathSeparator)) {
		t.Fatalf("root = %q, want under %q", dir.root, base)
	}
	st, err := os.Lstat(dir.root)
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm() != 0o700 {
		t.Fatalf("root mode = %v, want real directory 0700", st.Mode())
	}
	if err := verifyMemoryDir(dir.root); err != nil {
		t.Fatalf("root on memory filesystem: %v", err)
	}

	sub, err := dir.mkdir("cwd")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyMemoryDir(sub); err != nil {
		t.Fatalf("subdirectory on memory filesystem: %v", err)
	}
	if st, err := os.Lstat(sub); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("subdirectory = %v, %v", st, err)
	}
	if _, err := dir.mkdir("cwd"); err == nil {
		t.Fatal("creating the same subdirectory twice succeeded")
	}
	for _, bad := range []string{"", ".", "..", "a/b", "a\x00b"} {
		if _, err := dir.mkdir(bad); err == nil {
			t.Errorf("mkdir(%q) succeeded", bad)
		}
	}

	// Cleanup removes the tree but must never follow a symlink out of it.
	outside := filepath.Join(base, "outside-secret")
	if err := os.WriteFile(outside, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir.root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := dir.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir.root); !os.IsNotExist(err) {
		t.Fatalf("root still exists after remove: %v", err)
	}
	if err := dir.remove(); err != nil {
		t.Fatalf("second remove = %v, want nil", err)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatalf("outside target removed with symlink cleanup: %v", err)
	}
	if string(data) != "outside-secret" {
		t.Fatalf("outside target content = %q", data)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "outside-secret" {
		t.Fatalf("base entries after cleanup = %v", entries)
	}
}

func TestNewPrivateDirInRejectsSharedWritableNonStickyBase(t *testing.T) {
	base := testMemoryRoot(t)
	shared := filepath.Join(base, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := verifyMemoryDir(shared); err == nil || !strings.Contains(err.Error(), "shared writable") {
		t.Fatalf("verifyMemoryDir(shared 0777) = %v, want shared-writable rejection", err)
	}
	if dir, err := newPrivateDirIn([]string{shared}, "fazai-test-"); err == nil || dir != nil {
		t.Fatalf("newPrivateDirIn(shared 0777) = %v, %v; want error", dir, err)
	}
	if entries, err := os.ReadDir(shared); err != nil || len(entries) != 0 {
		t.Fatalf("shared base entries = %v, %v; want no private root created", entries, err)
	}

	// A sticky shared base (like /dev/shm) is allowed: others cannot delete our 0700 root.
	sticky := filepath.Join(base, "sticky")
	if err := os.Mkdir(sticky, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sticky, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	if err := verifyMemoryDir(sticky); err != nil {
		t.Fatalf("verifyMemoryDir(sticky 1777) = %v, want allowed", err)
	}
	dir, err := newPrivateDirIn([]string{sticky}, "fazai-test-")
	if err != nil {
		t.Fatalf("newPrivateDirIn(sticky 1777) = %v", err)
	}
	if err := dir.remove(); err != nil {
		t.Fatal(err)
	}
}

func TestNewPrivateDirFallsBackToDevShm(t *testing.T) {
	if err := verifyMemoryDir("/dev/shm"); err != nil {
		t.Skipf("/dev/shm is not verified tmpfs/ramfs: %v", err)
	}
	dir, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=/proc"}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir.root, "/dev/shm"+string(os.PathSeparator)) {
		t.Fatalf("root = %q, want /dev/shm fallback", dir.root)
	}
	root := dir.root
	if err := dir.remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("fallback root still exists: %v", err)
	}
}
