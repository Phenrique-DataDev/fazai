//go:build linux

package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func newTestOpenCodeSessionRoot(t *testing.T, base string) (string, func() error) {
	t.Helper()
	priv, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=" + base}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	if _, err := priv.mkdir("cwd"); err != nil {
		t.Fatal(err)
	}
	return priv.root, release
}

func newTestStaleOpenCodeRoot(t *testing.T, base string) string {
	t.Helper()
	root, release := newTestOpenCodeSessionRoot(t, base)
	if err := release(); err != nil {
		t.Fatal(err)
	}
	return root
}

func emptyOpenCodeCWDs() (map[string]struct{}, error) {
	return map[string]struct{}{}, nil
}

func cleanupOpenCodeWithCWDs(base string, cwds map[string]struct{}) error {
	cleaner := openCodeStaleCleaner{scanCWDs: func() (map[string]struct{}, error) {
		return cwds, nil
	}}
	return cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base})
}

func testOpenCodeMarkerContents() []byte {
	return []byte(openCodeSessionLockMagic + " " + strings.Repeat("0123456789abcdef", 2) + "\n")
}

func writeTestOpenCodeMarker(t *testing.T, path string, contents []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, contents, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func makeTestOpenCodeDir(t *testing.T, base, suffix string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(base, openCodeSessionMemoryPrefix+suffix)
	if err := os.Mkdir(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLockOpenCodeSessionCreatesLockedMarkerAndReleaseIdempotent(t *testing.T) {
	base := testMemoryRoot(t)
	priv, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=" + base}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	root := priv.root

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != openCodeSessionLockName {
		t.Fatalf("root entries = %v, want only the final lock marker", entries)
	}
	markerPath := filepath.Join(root, openCodeSessionLockName)
	st, err := os.Lstat(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Mode().IsRegular() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm() != 0o600 {
		t.Fatalf("marker mode = %v, want regular 0600 non-symlink", st.Mode())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != os.Geteuid() {
		t.Fatalf("marker owner = %+v, want uid %d", st.Sys(), os.Geteuid())
	}
	contents, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !validOpenCodeMarker(contents) {
		t.Fatalf("marker contents %q failed format validation", contents)
	}

	fd, err := unix.Open(markerPath, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = unix.Close(fd)
		t.Fatal("acquired an independent lock while the session lock was held")
	}
	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		_ = unix.Close(fd)
		t.Fatalf("independent lock error = %v, want lock contention", err)
	}
	_ = unix.Close(fd)

	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatalf("second release = %v, want nil", err)
	}
	fd, err = unix.Open(markerPath, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		t.Fatalf("marker is still locked after release: %v", err)
	}
	_ = unix.Flock(fd, unix.LOCK_UN)
	_ = unix.Close(fd)
}

func TestLockOpenCodeSessionReleaseAfterRootRemovalIsIdempotent(t *testing.T) {
	base := testMemoryRoot(t)
	priv, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=" + base}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	if err := priv.remove(); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatalf("second post-removal release = %v, want nil", err)
	}
}

func TestLockOpenCodeSessionRejectsWrongPrefix(t *testing.T) {
	base := testMemoryRoot(t)
	priv, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=" + base}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err == nil || release != nil {
		t.Fatalf("lockOpenCodeSession with the wrong prefix = release present %v, err %v; want error", release != nil, err)
	}
	if err := priv.remove(); err != nil {
		t.Fatal(err)
	}
}

func TestLockOpenCodeSessionRefusesExistingMarkerWithoutFollowingSymlink(t *testing.T) {
	base := testMemoryRoot(t)
	priv, err := newPrivateDir([]string{"XDG_RUNTIME_DIR=" + base}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside-marker")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(priv.root, openCodeSessionLockName)
	if err := os.Symlink(outside, marker); err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err == nil || release != nil {
		t.Fatalf("lockOpenCodeSession with existing symlink marker = release present %v, err %v; want error", release != nil, err)
	}
	if got, err := os.Readlink(marker); err != nil || got != outside {
		t.Fatalf("marker symlink = %q, %v; want untouched link to %q", got, err, outside)
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "outside" {
		t.Fatalf("outside marker target = %q, %v; want untouched", data, err)
	}
}

func TestCleanupStaleOpenCodeDirsRemovesStaleRootAndSkipsUnsafeMutations(t *testing.T) {
	base := testMemoryRoot(t)
	stale := newTestStaleOpenCodeRoot(t, base)
	if err := os.MkdirAll(filepath.Join(stale, "cache", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "cache", "deep", "file"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(base, "outside-secret")
	if err := os.WriteFile(outsideFile, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(stale, "escape")); err != nil {
		t.Fatal(err)
	}

	unmarked := makeTestOpenCodeDir(t, base, "unmarked", 0o700)
	wrongRootMode := makeTestOpenCodeDir(t, base, "wrong-root-mode", 0o755)
	writeTestOpenCodeMarker(t, filepath.Join(wrongRootMode, openCodeSessionLockName), testOpenCodeMarkerContents(), 0o600)
	wrongMarkerMode := makeTestOpenCodeDir(t, base, "wrong-marker-mode", 0o700)
	writeTestOpenCodeMarker(t, filepath.Join(wrongMarkerMode, openCodeSessionLockName), testOpenCodeMarkerContents(), 0o644)
	badContents := makeTestOpenCodeDir(t, base, "bad-contents", 0o700)
	writeTestOpenCodeMarker(t, filepath.Join(badContents, openCodeSessionLockName), []byte("not a fazai lock\n"), 0o600)
	markerDir := makeTestOpenCodeDir(t, base, "marker-dir", 0o700)
	if err := os.Mkdir(filepath.Join(markerDir, openCodeSessionLockName), 0o700); err != nil {
		t.Fatal(err)
	}
	markerSymlinkRoot := makeTestOpenCodeDir(t, base, "marker-symlink", 0o700)
	outsideMarker := filepath.Join(base, "outside-lock-target")
	writeTestOpenCodeMarker(t, outsideMarker, testOpenCodeMarkerContents(), 0o600)
	if err := os.Symlink(outsideMarker, filepath.Join(markerSymlinkRoot, openCodeSessionLockName)); err != nil {
		t.Fatal(err)
	}
	hardlinked := newTestStaleOpenCodeRoot(t, base)
	if err := os.Link(filepath.Join(hardlinked, openCodeSessionLockName), filepath.Join(hardlinked, "marker-copy")); err != nil {
		t.Fatal(err)
	}

	outsideDir := filepath.Join(base, "outside-dir")
	if err := os.Mkdir(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "sentinel"), []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	rootSymlink := filepath.Join(base, openCodeSessionMemoryPrefix+"root-symlink")
	if err := os.Symlink(outsideDir, rootSymlink); err != nil {
		t.Fatal(err)
	}
	exactPrefixOnly := filepath.Join(base, openCodeSessionMemoryPrefix)
	if err := os.Mkdir(exactPrefixOnly, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(base, "unrelated-file")
	if err := os.WriteFile(unrelated, []byte("unrelated"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := cleanupOpenCodeWithCWDs(base, map[string]struct{}{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale root still exists: %v", err)
	}
	data, err := os.ReadFile(outsideFile)
	if err != nil || string(data) != "outside-secret" {
		t.Fatalf("outside symlink target = %q, %v; want untouched", data, err)
	}
	for _, path := range []string{
		unmarked, wrongRootMode, wrongMarkerMode, badContents, markerDir, markerSymlinkRoot,
		hardlinked, rootSymlink, exactPrefixOnly, unrelated, outsideMarker,
	} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("unsafe or unrelated path %s was removed or mutated: %v", path, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(outsideDir, "sentinel")); err != nil {
		t.Fatalf("root symlink target contents removed: %v", err)
	}
}

func TestCleanupStaleOpenCodeDirsRejectsFIFOMarkerWithoutBlocking(t *testing.T) {
	base := testMemoryRoot(t)
	root := makeTestOpenCodeDir(t, base, "fifo-marker", 0o700)
	fifo := filepath.Join(root, openCodeSessionLockName)
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	unblock := func() {
		fd, err := unix.Open(fifo, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err == nil {
			_ = unix.Close(fd)
		}
	}
	defer unblock()

	done := make(chan error, 1)
	go func() {
		done <- cleanupOpenCodeWithCWDs(base, map[string]struct{}{})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		// A blocking FIFO open must be released and joined before the fixture root can be
		// removed, otherwise a failed assertion leaves a cleaner running on deleted state.
		deadline := time.Now().Add(2 * time.Second)
		var err error
		for {
			unblock()
			select {
			case err = <-done:
			default:
				if time.Now().After(deadline) {
					t.Fatal("cleanup stayed blocked after the FIFO reader was unblocked")
				}
				time.Sleep(10 * time.Millisecond)
				continue
			}
			break
		}
		if err != nil {
			t.Fatalf("cleanup after unblocking FIFO marker = %v, want nil", err)
		}
		t.Fatal("cleanup blocked opening a FIFO marker")
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("root with invalid FIFO marker was removed: %v", err)
	}
	if _, err := os.Lstat(fifo); err != nil {
		t.Fatalf("invalid FIFO marker was removed: %v", err)
	}
}

func TestCleanupStaleOpenCodeDirsRetainsMarkerAfterPartialRemovalFailure(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	partialFile := filepath.Join(root, "aaa-partial-file")
	if err := os.WriteFile(partialFile, []byte("removed before failure"), 0o600); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "zzz-deep")
	path := deep
	for i := 0; i < openCodeSessionMaxTreeDepth+2; i++ {
		path = filepath.Join(path, "d")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(path, "credential")
	if err := os.WriteFile(secret, []byte("credential"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := cleanupOpenCodeWithCWDs(base, map[string]struct{}{})
	if err == nil || !strings.Contains(err.Error(), "empty session directory") {
		t.Fatalf("cleanup error = %v, want deterministic removal failure", err)
	}
	if _, err := os.Lstat(partialFile); !os.IsNotExist(err) {
		t.Fatalf("partial-removal proof file still exists: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, openCodeSessionLockName)); err != nil {
		t.Fatalf("recoverable lock marker missing after partial failure: %v", err)
	}
	if _, err := os.Lstat(secret); err != nil {
		t.Fatalf("unremoved credential file missing after partial failure: %v", err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("root missing after partial failure: %v", err)
	}
	if err := os.RemoveAll(deep); err != nil {
		t.Fatal(err)
	}
	if err := cleanupOpenCodeWithCWDs(base, map[string]struct{}{}); err != nil {
		t.Fatalf("retry with the retained marker: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("root still exists after marker-preserving retry: %v", err)
	}
}

func TestCleanupStaleOpenCodeDirsSkipsLiveLockedRootThenRemovesAfterRelease(t *testing.T) {
	base := testMemoryRoot(t)
	root, release := newTestOpenCodeSessionRoot(t, base)
	if err := cleanupOpenCodeWithCWDs(base, map[string]struct{}{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, openCodeSessionLockName)); err != nil {
		t.Fatalf("live locked root marker missing after cleanup: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := cleanupOpenCodeWithCWDs(base, map[string]struct{}{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("released stale root still exists: %v", err)
	}
}

func TestCleanupStaleOpenCodeDirsHonorsCWDGuard(t *testing.T) {
	for _, tc := range []struct {
		name string
		cwd  func(root string) string
		want bool
	}{
		{"cwd", func(root string) string { return filepath.Join(root, "cwd") }, true},
		{"root", func(root string) string { return root }, true},
		{"nested", func(root string) string { return filepath.Join(root, "cwd", "child") }, true},
		{"unrelated", func(string) string { return "/tmp" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := testMemoryRoot(t)
			root := newTestStaleOpenCodeRoot(t, base)
			cwds := map[string]struct{}{tc.cwd(root): {}}
			if err := cleanupOpenCodeWithCWDs(base, cwds); err != nil {
				t.Fatal(err)
			}
			_, err := os.Lstat(root)
			if tc.want && err != nil {
				t.Fatalf("root with live cwd was removed: %v", err)
			}
			if !tc.want && !os.IsNotExist(err) {
				t.Fatalf("root without live cwd still exists: %v", err)
			}
		})
	}
}

func TestScanSameUIDCWDsSyntheticProcRootFindsOwnCWD(t *testing.T) {
	base := testMemoryRoot(t)
	procRoot := filepath.Join(base, "proc")
	if err := os.Mkdir(procRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	ownCWD, err := os.Readlink("/proc/self/cwd")
	if err != nil {
		t.Fatal(err)
	}
	pidDir := filepath.Join(procRoot, "12345")
	if err := os.Mkdir(pidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ownCWD, filepath.Join(pidDir, "cwd")); err != nil {
		t.Fatal(err)
	}
	cwds, err := scanSameUIDCWDsIn(procRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cwds[filepath.Clean(ownCWD)]; !ok {
		t.Fatalf("scanned cwds = %v, want own cwd %q", cwds, ownCWD)
	}
}

func TestCleanupStaleOpenCodeDirsSyntheticProcCWDGuard(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	procRoot := filepath.Join(base, "proc")
	if err := os.Mkdir(procRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	pidDir := filepath.Join(procRoot, "12345")
	if err := os.Mkdir(pidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	liveCWD := filepath.Join(root, "cwd")
	if err := os.Symlink(liveCWD, filepath.Join(pidDir, "cwd")); err != nil {
		t.Fatal(err)
	}
	cleaner := openCodeStaleCleaner{scanCWDs: func() (map[string]struct{}, error) {
		return scanSameUIDCWDsIn(procRoot)
	}}
	if err := cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); err != nil {
		t.Fatalf("root containing synthetic live cwd was removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, openCodeSessionLockName)); err != nil {
		t.Fatalf("root containing synthetic live cwd lost its marker: %v", err)
	}

	if err := os.Remove(filepath.Join(pidDir, "cwd")); err != nil {
		t.Fatal(err)
	}
	if err := cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("stale root still exists after the synthetic live cwd disappeared: %v", err)
	}
}

func TestCleanupStaleOpenCodeDirsExportedWrapperPreservesActualOwnCWD(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	ownCWD := filepath.Join(root, "cwd")
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(ownCWD); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(previous); err != nil {
			t.Errorf("restore test working directory: %v", err)
		}
	})
	err = CleanupStaleOpenCodeDirs([]string{"XDG_RUNTIME_DIR=" + base})
	if err != nil && !strings.Contains(err.Error(), "working directory scan incomplete") {
		t.Fatalf("CleanupStaleOpenCodeDirs error = %v, want nil or conservative scan failure", err)
	}
	if _, statErr := os.Lstat(root); statErr != nil {
		t.Fatalf("root containing actual own cwd was removed: %v", statErr)
	}
	if _, statErr := os.Lstat(filepath.Join(root, openCodeSessionLockName)); statErr != nil {
		t.Fatalf("root containing actual own cwd lost its marker: %v", statErr)
	}
}

func TestCleanupStaleOpenCodeDirsExportedWrapperNoCandidates(t *testing.T) {
	base := testMemoryRoot(t)
	if err := CleanupStaleOpenCodeDirs([]string{"XDG_RUNTIME_DIR=" + base}); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupStaleOpenCodeDirsIncompleteSyntheticProcScanSkipsDeletion(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	procRoot := filepath.Join(base, "proc")
	if err := os.Mkdir(procRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	pidDir := filepath.Join(procRoot, "12345")
	if err := os.Mkdir(pidDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(pidDir, "cwd"), 0o700); err != nil {
		t.Fatal(err)
	}
	cleaner := openCodeStaleCleaner{scanCWDs: func() (map[string]struct{}, error) {
		return scanSameUIDCWDsIn(procRoot)
	}}
	err := cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base})
	if err == nil || !strings.Contains(err.Error(), "working directory scan incomplete") {
		t.Fatalf("cleanup error = %v, want conservative incomplete-scan failure", err)
	}
	if _, statErr := os.Lstat(root); statErr != nil {
		t.Fatalf("root removed despite incomplete synthetic proc scan: %v", statErr)
	}
}

func TestCleanupStaleOpenCodeDirsScanErrorSkipsAllDeletion(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	scanErr := errors.New("incomplete process inspection")
	cleaner := openCodeStaleCleaner{scanCWDs: func() (map[string]struct{}, error) {
		return nil, scanErr
	}}
	err := cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base})
	if err == nil || !strings.Contains(err.Error(), "working directory scan incomplete") {
		t.Fatalf("cleanup error = %v, want conservative scan failure", err)
	}
	if _, statErr := os.Lstat(root); statErr != nil {
		t.Fatalf("root removed despite incomplete process inspection: %v", statErr)
	}
}

func TestCleanupStaleOpenCodeDirsRequiresAbsoluteVerifiedRuntimeDir(t *testing.T) {
	for name, env := range map[string][]string{
		"missing":  {},
		"relative": {"XDG_RUNTIME_DIR=relative/runtime"},
		"procfs":   {"XDG_RUNTIME_DIR=/proc"},
	} {
		cleaner := openCodeStaleCleaner{scanCWDs: emptyOpenCodeCWDs}
		if err := cleaner.clean(env); err == nil {
			t.Errorf("%s: cleanup succeeded without an absolute verified memory runtime directory", name)
		}
	}
}

func TestCleanupStaleOpenCodeDirsConcurrentCleaners(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	const cleaners = 4
	errs := make(chan error, cleaners)
	var wg sync.WaitGroup
	for i := 0; i < cleaners; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- cleanupOpenCodeWithCWDs(base, map[string]struct{}{})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent cleanup error: %v", err)
		}
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("stale root still exists after concurrent cleanup: %v", err)
	}
}

func TestCleanupStaleOpenCodeDirsDoesNotRemoveReplacedPath(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	payload := filepath.Join(root, "cwd", "payload")
	if err := os.WriteFile(payload, []byte("original payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	beforeSys, ok := before.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("root owner information unavailable")
	}
	movedOriginal := filepath.Join(base, "moved-original")
	var hookErr error
	cleaner := openCodeStaleCleaner{
		scanCWDs: emptyOpenCodeCWDs,
		beforeRemove: func(path string) {
			if path != root {
				hookErr = errors.New("replacement hook saw unexpected root")
				return
			}
			if err := os.Rename(root, movedOriginal); err != nil {
				hookErr = err
				return
			}
			if err := os.Mkdir(root, 0o700); err != nil {
				hookErr = err
				return
			}
			if err := os.Chmod(root, 0o700); err != nil {
				hookErr = err
			}
		},
	}
	if err := cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base}); err != nil {
		t.Fatal(err)
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	after, err := os.Lstat(root)
	if err != nil {
		t.Fatalf("replacement directory was removed: %v", err)
	}
	afterSys, ok := after.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("replacement owner information unavailable")
	}
	if afterSys.Dev == beforeSys.Dev && afterSys.Ino == beforeSys.Ino {
		t.Fatal("replacement fixture reused the original inode; replacement was not proven")
	}
	moved, err := os.Lstat(movedOriginal)
	if err != nil {
		t.Fatalf("renamed original root was not preserved: %v", err)
	}
	movedSys, ok := moved.Sys().(*syscall.Stat_t)
	if !ok || movedSys.Dev != beforeSys.Dev || movedSys.Ino != beforeSys.Ino {
		t.Fatalf("renamed original identity = %+v, want original dev/inode %+v", moved.Sys(), beforeSys)
	}
	if _, err := os.Lstat(filepath.Join(movedOriginal, openCodeSessionLockName)); err != nil {
		t.Fatalf("renamed original marker was removed before the inode recheck: %v", err)
	}
	movedPayload, err := os.ReadFile(filepath.Join(movedOriginal, "cwd", "payload"))
	if err != nil || string(movedPayload) != "original payload" {
		t.Fatalf("renamed original cwd payload = %q, %v; want untouched", movedPayload, err)
	}
}

func TestCleanupStaleOpenCodeDirsTreatsDisappearanceAsBenign(t *testing.T) {
	base := testMemoryRoot(t)
	root := newTestStaleOpenCodeRoot(t, base)
	var hookErr error
	cleaner := openCodeStaleCleaner{
		scanCWDs: emptyOpenCodeCWDs,
		beforeRemove: func(string) {
			hookErr = os.RemoveAll(root)
		},
	}
	if err := cleaner.clean([]string{"XDG_RUNTIME_DIR=" + base}); err != nil {
		t.Fatal(err)
	}
	if hookErr != nil {
		t.Fatal(hookErr)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("disappeared root unexpectedly exists: %v", err)
	}
}
