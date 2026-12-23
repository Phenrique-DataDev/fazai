package health

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreparePrivateDirFailsClosedWithoutVerifiedBase(t *testing.T) {
	if dir, err := preparePrivateDirIn(nil); err == nil || dir != "" || !strings.Contains(err.Error(), "no verified tmpfs/ramfs") {
		t.Fatalf("no candidates: dir=%q err=%v", dir, err)
	}
	if dir, err := preparePrivateDirIn([]string{filepath.Join(t.TempDir(), "missing")}); err == nil || dir != "" || !strings.Contains(err.Error(), "no verified tmpfs/ramfs") {
		t.Fatalf("missing base: dir=%q err=%v", dir, err)
	}
	if dir, err := preparePrivateDirIn([]string{"relative/dir"}); err == nil || dir != "" || !strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("relative base: dir=%q err=%v", dir, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir, err := preparePrivateDirIn([]string{file}); err == nil || dir != "" || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file base: dir=%q err=%v", dir, err)
	}
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	if dir, err := preparePrivateDirIn([]string{link}); err == nil || dir != "" || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("symlink base: dir=%q err=%v", dir, err)
	}
	unsafe := t.TempDir()
	if err := os.Chmod(unsafe, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unsafe, 0o700) })
	if dir, err := preparePrivateDirIn([]string{unsafe}); err == nil || dir != "" || !strings.Contains(err.Error(), "shared writable directory without sticky bit") {
		t.Fatalf("unsafe base: dir=%q err=%v", dir, err)
	}
}
