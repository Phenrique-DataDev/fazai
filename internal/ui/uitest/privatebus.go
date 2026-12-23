//go:build linux

package uitest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// privateTrayBusTimeout bounds every dial and bus method the live-tray guard makes, so a
// broken bus cannot hang the test binary.
const privateTrayBusTimeout = 2 * time.Second

// PrivateTrayBus is a validated private dbus-run-session bus for live tray tests. Client is
// the primary connection; Dial makes extra independent connections to the same validated
// socket. The zero value is not valid.
type PrivateTrayBus struct {
	Client *dbus.Conn

	path string
}

// RequirePrivateTrayBus connects only to a dbus-run-session bus whose socket is a
// caller-owned real socket under /tmp, never through autolaunch, an abstract socket or the
// desktop's XDG bus. The strict name check runs before a test registers any well-known
// service. Do not mark bus tests parallel.
func RequirePrivateTrayBus(t testing.TB) *PrivateTrayBus {
	t.Helper()
	if os.Getenv("FAZAI_LIVE_TRAY") != "1" {
		t.Skip("set FAZAI_LIVE_TRAY=1 inside dbus-run-session to run live tray tests")
	}
	path, err := privateTrayBusPath(os.Getenv("DBUS_SESSION_BUS_ADDRESS"))
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateTrayBusSocket(path); err != nil {
		t.Fatal(err)
	}
	conn, err := dialPrivateTrayBus(path)
	if err != nil {
		t.Fatalf("connect private tray bus: %v", err)
	}
	bus := &PrivateTrayBus{Client: conn, path: path}
	t.Cleanup(func() { _ = conn.Close() })

	var names []string
	if err := privateTrayBusCall(conn.BusObject(), "org.freedesktop.DBus.ListNames").Store(&names); err != nil {
		t.Fatalf("list private bus names: %v", err)
	}
	for _, name := range names {
		if name == "org.freedesktop.DBus" || strings.HasPrefix(name, ":") {
			continue
		}
		t.Fatalf("bus is not private: well-known name %q is already present", name)
	}
	return bus
}

// Dial opens another independent connection to the validated private bus. It does not repeat
// the empty-bus check: callers use it after starting watcher services of their own.
func (b *PrivateTrayBus) Dial(t testing.TB) *dbus.Conn {
	t.Helper()
	if b == nil || b.path == "" {
		t.Fatal("PrivateTrayBus.Dial before RequirePrivateTrayBus")
	}
	conn, err := dialPrivateTrayBus(b.path)
	if err != nil {
		t.Fatalf("dial private tray bus: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// privateTrayBusPath validates the complete session-bus address and returns the unescaped
// filesystem socket path. These are exactly the live-tray guard's shape checks.
func privateTrayBusPath(address string) (string, error) {
	if address == "" || address == "autolaunch:" || strings.Contains(address, ";") {
		return "", fmt.Errorf("unsafe session bus address %q: expected one unix:path dbus-run-session address", address)
	}
	rest, ok := strings.CutPrefix(address, "unix:path=")
	if !ok {
		return "", fmt.Errorf("unsafe session bus address %q: only unix:path is private", address)
	}
	rawPath, params, hasParams := strings.Cut(rest, ",")
	if rawPath == "" {
		return "", fmt.Errorf("unsafe session bus address %q: empty path", address)
	}
	if hasParams && params == "" {
		return "", fmt.Errorf("unsafe session bus address %q: empty parameter list", address)
	}
	if params != "" {
		guid, ok := strings.CutPrefix(params, "guid=")
		if !ok || !validPrivateTrayBusGUID(guid) {
			return "", fmt.Errorf("unsafe session bus address %q: only an optional valid guid parameter is allowed", address)
		}
	}
	path, err := dbus.UnescapeBusAddressValue(rawPath)
	if err != nil {
		return "", fmt.Errorf("unsafe session bus address %q: bad path escaping: %v", address, err)
	}
	clean := filepath.Clean(path)
	if clean != path || !filepath.IsAbs(path) || filepath.Dir(path) != "/tmp" ||
		!strings.HasPrefix(filepath.Base(path), "dbus-") {
		return "", fmt.Errorf("unsafe session bus path %q: expected a clean /tmp/dbus-* socket", path)
	}
	return path, nil
}

func validPrivateTrayBusGUID(guid string) bool {
	if len(guid) != 32 {
		return false
	}
	for _, c := range guid {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' {
			continue
		}
		return false
	}
	return true
}

func validatePrivateTrayBusSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("private bus socket %q invalid: %v", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("private bus socket %q must be a real unix socket (mode %v)", path, info.Mode())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int64(st.Uid) != int64(os.Getuid()) {
		return fmt.Errorf("private bus socket %q is not owned by uid %d", path, os.Getuid())
	}
	return nil
}

// dialPrivateTrayBus connects, authenticates and says Hello with one socket deadline. The
// deadline is cleared only after a complete handshake, so later normal bus traffic is untimed;
// individual guard and test method calls carry their own contexts.
func dialPrivateTrayBus(path string) (*dbus.Conn, error) {
	deadline := time.Now().Add(privateTrayBusTimeout)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	uc, ok := raw.(*net.UnixConn)
	if !ok {
		_ = raw.Close()
		return nil, errors.New("bus socket is not a unix connection")
	}
	if err := uc.SetDeadline(deadline); err != nil {
		_ = uc.Close()
		return nil, fmt.Errorf("bounding bus handshake: %w", err)
	}
	conn, err := dbus.DialUnix(uc)
	if err == nil {
		if err = conn.Auth(nil); err == nil {
			err = conn.Hello()
		}
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		} else {
			_ = uc.Close()
		}
		return nil, fmt.Errorf("bus handshake: %w", err)
	}
	if err := uc.SetDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clearing bus handshake deadline: %w", err)
	}
	return conn, nil
}

// privateTrayBusCall bounds the guard's bus method calls.
func privateTrayBusCall(obj dbus.BusObject, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), privateTrayBusTimeout)
	defer cancel()
	return obj.CallWithContext(ctx, method, 0, args...)
}
