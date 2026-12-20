//go:build !windows

package uitest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// RequirePrivateWayland fails the test unless the environment names the private headless
// compositor that internal/ui/testdata/live-capture.sh starts. Live GTK tests call it
// after Live so they can never open a window on the user's session.
func RequirePrivateWayland(t testing.TB) {
	t.Helper()
	if err := PrivateWayland(); err != nil {
		t.Fatal(err)
	}
}

// PrivateWayland checks for the private compositor: an explicit FAZAI_LIVE_PRIVATE=1
// marker, no inherited WAYLAND_SOCKET fd, and a plain WAYLAND_DISPLAY socket name inside a
// /tmp/fazai-live.*/xdg runtime dir, where both directories and the socket are real (not
// symlinks) and owned by this user.
func PrivateWayland() error {
	if os.Getenv("FAZAI_LIVE_PRIVATE") != "1" {
		return errors.New("refusing to run live GTK test without FAZAI_LIVE_PRIVATE=1 (use internal/ui/testdata/live-capture.sh tests)")
	}
	if os.Getenv("WAYLAND_SOCKET") != "" {
		return errors.New("refusing to run live GTK test with inherited WAYLAND_SOCKET")
	}
	wd := os.Getenv("WAYLAND_DISPLAY")
	if wd == "" || filepath.IsAbs(wd) || strings.ContainsAny(wd, `/\`) || wd == "." || wd == ".." {
		return fmt.Errorf("refusing to run live GTK test with unsafe WAYLAND_DISPLAY=%q", wd)
	}
	xdg := os.Getenv("XDG_RUNTIME_DIR")
	cleanXDG := filepath.Clean(xdg)
	parent := filepath.Dir(cleanXDG)
	if xdg == "" || cleanXDG != xdg || !filepath.IsAbs(cleanXDG) ||
		filepath.Base(cleanXDG) != "xdg" ||
		filepath.Dir(parent) != "/tmp" ||
		!strings.HasPrefix(filepath.Base(parent), "fazai-live.") ||
		len(filepath.Base(parent)) <= len("fazai-live.") {
		return fmt.Errorf("refusing to run live GTK test with non-private XDG_RUNTIME_DIR=%q", xdg)
	}

	uid := uint32(os.Getuid())
	for _, dir := range []string{parent, cleanXDG} {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("private runtime dir %q invalid: %w", dir, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("private runtime dir %q must be a real directory (mode %v)", dir, info.Mode())
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			return fmt.Errorf("private runtime dir %q is not owned by uid %d", dir, uid)
		}
	}

	sockPath := filepath.Join(cleanXDG, wd)
	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		return fmt.Errorf("private Wayland socket %q invalid: %w", sockPath, err)
	}
	if sockInfo.Mode()&os.ModeSymlink != 0 || sockInfo.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("private Wayland socket %q must be a real unix socket (mode %v)", sockPath, sockInfo.Mode())
	}
	if st, ok := sockInfo.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
		return fmt.Errorf("private Wayland socket %q is not owned by uid %d", sockPath, uid)
	}
	return nil
}
