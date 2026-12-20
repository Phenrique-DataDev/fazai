//go:build !windows

package uitest

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// privateRuntime builds a /tmp/fazai-live.*/xdg runtime with a real socket named wayland-1,
// as live-capture.sh does, and points the environment at it.
func privateRuntime(t *testing.T) (xdg string) {
	t.Helper()
	parent, err := os.MkdirTemp("/tmp", "fazai-live.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	xdg = filepath.Join(parent, "xdg")
	if err := os.Mkdir(xdg, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(xdg, "wayland-1"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	t.Setenv("FAZAI_LIVE_PRIVATE", "1")
	t.Setenv("WAYLAND_SOCKET", "")
	t.Setenv("WAYLAND_DISPLAY", "wayland-1")
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	return xdg
}

func TestPrivateWaylandAcceptsTheHarnessRuntime(t *testing.T) {
	privateRuntime(t)
	if err := PrivateWayland(); err != nil {
		t.Fatalf("private runtime refused: %v", err)
	}
}

func TestPrivateWaylandRefuses(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, xdg string)
		want  string
	}{
		{"no marker", func(t *testing.T, _ string) { t.Setenv("FAZAI_LIVE_PRIVATE", "") }, "FAZAI_LIVE_PRIVATE"},
		{"inherited fd", func(t *testing.T, _ string) { t.Setenv("WAYLAND_SOCKET", "3") }, "WAYLAND_SOCKET"},
		{"empty display", func(t *testing.T, _ string) { t.Setenv("WAYLAND_DISPLAY", "") }, "unsafe WAYLAND_DISPLAY"},
		{"absolute display", func(t *testing.T, xdg string) {
			t.Setenv("WAYLAND_DISPLAY", filepath.Join(xdg, "wayland-1"))
		}, "unsafe WAYLAND_DISPLAY"},
		{"display path", func(t *testing.T, _ string) { t.Setenv("WAYLAND_DISPLAY", "../wayland-1") }, "unsafe WAYLAND_DISPLAY"},
		{"session runtime", func(t *testing.T, _ string) { t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000") }, "non-private"},
		{"unclean runtime", func(t *testing.T, xdg string) { t.Setenv("XDG_RUNTIME_DIR", xdg+"/") }, "non-private"},
		{"runtime not xdg", func(t *testing.T, xdg string) { t.Setenv("XDG_RUNTIME_DIR", filepath.Dir(xdg)) }, "non-private"},
		{"bare prefix", func(t *testing.T, _ string) { t.Setenv("XDG_RUNTIME_DIR", "/tmp/fazai-live./xdg") }, "non-private"},
		{"no socket", func(t *testing.T, _ string) { t.Setenv("WAYLAND_DISPLAY", "wayland-9") }, "socket"},
		{"plain file", func(t *testing.T, xdg string) {
			if err := os.WriteFile(filepath.Join(xdg, "wayland-2"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WAYLAND_DISPLAY", "wayland-2")
		}, "real unix socket"},
		{"socket symlink", func(t *testing.T, xdg string) {
			if err := os.Symlink(filepath.Join(xdg, "wayland-1"), filepath.Join(xdg, "wayland-3")); err != nil {
				t.Fatal(err)
			}
			t.Setenv("WAYLAND_DISPLAY", "wayland-3")
		}, "real unix socket"},
		{"runtime symlink", func(t *testing.T, xdg string) {
			parent, err := os.MkdirTemp("/tmp", "fazai-live.")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.RemoveAll(parent) })
			link := filepath.Join(parent, "xdg")
			if err := os.Symlink(xdg, link); err != nil {
				t.Fatal(err)
			}
			t.Setenv("XDG_RUNTIME_DIR", link)
		}, "real directory"},
	} {
		t.Run(c.name, func(t *testing.T) {
			xdg := privateRuntime(t)
			c.setup(t, xdg)
			err := PrivateWayland()
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not mention %q", err, c.want)
			}
		})
	}
}
