//go:build linux

package uitest

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateTrayBusPathAcceptsDBusRunSessionAddresses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		address string
		want    string
	}{
		{"plain", "unix:path=/tmp/dbus-abc123", "/tmp/dbus-abc123"},
		{"escaped", "unix:path=/tmp/dbus-a%20b", "/tmp/dbus-a b"},
		{"guid", "unix:path=/tmp/dbus-abc123,guid=0123456789abcdefABCDEF0123456789", "/tmp/dbus-abc123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := privateTrayBusPath(tc.address)
			if err != nil {
				t.Fatalf("privateTrayBusPath(%q): %v", tc.address, err)
			}
			if got != tc.want {
				t.Errorf("privateTrayBusPath(%q) = %q, want %q", tc.address, got, tc.want)
			}
		})
	}
}

func TestPrivateTrayBusPathRefusesUnsafeAddresses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		address string
		want    string
	}{
		{"empty", "", "expected one unix:path"},
		{"autolaunch", "autolaunch:", "expected one unix:path"},
		{"multiple", "unix:path=/tmp/dbus-a;unix:path=/tmp/dbus-b", "expected one unix:path"},
		{"abstract", "unix:abstract=/tmp/dbus-a", "only unix:path"},
		{"empty path", "unix:path=", "empty path"},
		{"empty params", "unix:path=/tmp/dbus-a,", "empty parameter list"},
		{"bad guid", "unix:path=/tmp/dbus-a,guid=abc", "optional valid guid"},
		{"extra param", "unix:path=/tmp/dbus-a,scope=private", "optional valid guid"},
		{"bad escaping", "unix:path=/tmp/dbus-%zz", "bad path escaping"},
		{"relative", "unix:path=tmp/dbus-a", "clean /tmp/dbus-*"},
		{"unclean", "unix:path=/tmp/../tmp/dbus-a", "clean /tmp/dbus-*"},
		{"nested", "unix:path=/tmp/private/dbus-a", "clean /tmp/dbus-*"},
		{"wrong prefix", "unix:path=/tmp/bus-a", "clean /tmp/dbus-*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := privateTrayBusPath(tc.address)
			if err == nil {
				t.Fatalf("privateTrayBusPath(%q) accepted", tc.address)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestValidatePrivateTrayBusSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dbus-test")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	if err := validatePrivateTrayBusSocket(path); err != nil {
		t.Fatalf("real private socket refused: %v", err)
	}
}

func TestValidatePrivateTrayBusSocketRefusesNonSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dbus-test")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateTrayBusSocket(path); err == nil || !strings.Contains(err.Error(), "real unix socket") {
		t.Fatalf("plain file error = %v, want real unix socket refusal", err)
	}
}
