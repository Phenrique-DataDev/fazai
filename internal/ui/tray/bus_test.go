//go:build linux

package tray

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/nathabonfim59/fazai/internal/core"
)

func TestBusWatcherContract(t *testing.T) {
	if busWatcherName != "org.kde.StatusNotifierWatcher" {
		t.Errorf("busWatcherName = %q, want org.kde.StatusNotifierWatcher", busWatcherName)
	}
	if busWatcherIface != "org.kde.StatusNotifierWatcher" {
		t.Errorf("busWatcherIface = %q, want org.kde.StatusNotifierWatcher", busWatcherIface)
	}
	if string(busWatcherPath) != "/StatusNotifierWatcher" {
		t.Errorf("busWatcherPath = %q, want /StatusNotifierWatcher (Waybar exports the watcher at the root path)", busWatcherPath)
	}
}

func TestBusUnixTarget(t *testing.T) {
	cases := []struct {
		addr, want string
		bad        bool
	}{
		{"unix:path=/run/user/1000/bus", "/run/user/1000/bus", false},
		{"unix:path=/run/user/1000/bus,guid=abc", "/run/user/1000/bus", false},
		{"unix:guid=abc,path=/a%20b", "/a b", false},
		{"unix:abstract=/tmp/dbus-x", "@/tmp/dbus-x", false},
		{"tcp:host=localhost,port=1", "", true},
		{"unix:guid=abc", "", true},
		{"unix:path=", "", true},
		{"unix:path=%zz", "", true},
		{"", "", true},
	}
	for _, c := range cases {
		got, err := busUnixTarget(c.addr)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("busUnixTarget(%q) = %q, %v", c.addr, got, err)
		}
	}
}

func TestBusDialSessionAbsent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := busDialSession(ctx); err == nil {
		t.Error("no address: expected error")
	}

	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := busDialSession(ctx); err == nil {
		t.Error("missing runtime bus socket: expected error")
	}

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "absent"))
	start := time.Now()
	if _, err := busDialSession(ctx); err == nil {
		t.Error("missing socket: expected error")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("missing socket took %s to fail", d)
	}

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "tcp:host=localhost,port=1")
	if _, err := busDialSession(ctx); err == nil {
		t.Error("unsupported transport: expected error")
	}

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "autolaunch:")
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := busDialSession(ctx); err == nil {
		t.Error("autolaunch without runtime dir: expected error")
	}
}

// A bus socket that accepts the connection and never answers must not hold the runner: the
// handshake context closes the socket and the dial returns promptly.
func TestBusDialHandshakeAbandonedOnCancel(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot listen on a unix socket here: %v", err)
	}
	defer ln.Close()
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = io.Copy(io.Discard, c) // returns when the client closes its end
		_ = c.Close()
	}()

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+sock)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := busDialSession(ctx); err == nil {
		t.Fatal("dialing a silent bus socket succeeded")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("handshake took %s to give up", d)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("bus socket was left open after the handshake was abandoned")
	}
}

func TestRunAbsentBusSilent(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "absent"))
	t.Setenv("XDG_RUNTIME_DIR", "")

	changes := make(chan Snapshot)
	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), Snapshot{State: core.StateIdle}, changes, func(Action) {})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run without bus = %v, want nil", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run without bus did not return promptly")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, Snapshot{State: core.StateIdle}, make(chan Snapshot), func(Action) {}); err != nil {
		t.Errorf("Run with canceled context = %v, want nil", err)
	}
}

func TestRunRejectsNilAction(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "absent"))
	t.Setenv("XDG_RUNTIME_DIR", "")
	if err := Run(context.Background(), Snapshot{State: core.StateIdle}, make(chan Snapshot), nil); err == nil || !strings.Contains(err.Error(), "nil action") {
		t.Fatalf("Run with nil act = %v, want nil action error", err)
	}
}

func TestBusItemName(t *testing.T) {
	prefix := fmt.Sprintf("%s-%d-", busItemPrefix, os.Getpid())
	seen := map[string]bool{}
	for i := 0; i < 4; i++ {
		name := busItemName()
		if !strings.HasPrefix(name, prefix) {
			t.Errorf("busItemName() = %q, want prefix %q", name, prefix)
		}
		if seen[name] {
			t.Errorf("busItemName() repeated %q", name)
		}
		seen[name] = true
	}
}

func TestBusWatcherOwner(t *testing.T) {
	cases := []struct {
		name     string
		sig      *dbus.Signal
		owner    string
		relevant bool
	}{
		{
			name: "new owner",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{busWatcherName, ":1.2", ":1.3"}},
			owner: ":1.3", relevant: true,
		},
		{
			name: "watcher left",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{busWatcherName, ":1.2", ""}},
			owner: "", relevant: true,
		},
		{
			name: "other name",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{"org.example.Other", ":1.2", ":1.3"}},
			relevant: false,
		},
		{
			name: "other signal",
			sig: &dbus.Signal{Name: "org.kde.StatusNotifierItem.NewStatus",
				Body: []any{busWatcherName, ":1.2", ":1.3"}},
			relevant: false,
		},
		{
			name:     "short body",
			sig:      &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged", Body: []any{busWatcherName}},
			relevant: false,
		},
		{
			name: "non-string name",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{7, ":1.2", ":1.3"}},
			relevant: false,
		},
		{
			name: "non-string old owner",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{busWatcherName, 7, ":1.3"}},
			relevant: false,
		},
		{
			name: "non-string new owner",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{busWatcherName, ":1.2", 7}},
			relevant: false,
		},
		{
			name: "long body",
			sig: &dbus.Signal{Name: "org.freedesktop.DBus.NameOwnerChanged",
				Body: []any{busWatcherName, ":1.2", ":1.3", ":1.4"}},
			relevant: false,
		},
		{name: "nil", sig: nil, relevant: false},
	}
	for _, c := range cases {
		owner, relevant := busWatcherOwner(c.sig)
		if owner != c.owner || relevant != c.relevant {
			t.Errorf("%s: busWatcherOwner = (%q, %v), want (%q, %v)", c.name, owner, relevant, c.owner, c.relevant)
		}
	}
}
