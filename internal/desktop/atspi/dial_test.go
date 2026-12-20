//go:build !windows

package atspi

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestUnixTarget(t *testing.T) {
	cases := []struct {
		addr, want string
		bad        bool
	}{
		{"unix:path=/run/user/1000/at-spi/bus_0", "/run/user/1000/at-spi/bus_0", false},
		{"unix:path=/run/user/1000/at-spi/bus_0,guid=abc", "/run/user/1000/at-spi/bus_0", false},
		{"unix:guid=abc,path=/a%20b", "/a b", false},
		{"unix:abstract=/tmp/dbus-x", "@/tmp/dbus-x", false},
		{"tcp:host=localhost,port=1", "", true},
		{"unix:guid=abc", "", true},
		{"unix:path=", "", true},
		{"unix:path=%zz", "", true},
		{"", "", true},
	}
	for _, c := range cases {
		got, err := unixTarget(c.addr)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("unixTarget(%q) = %q, %v", c.addr, got, err)
		}
	}
}

func TestMapError(t *testing.T) {
	gone := "org.freedesktop.DBus.Error.UnknownObject"
	if err := mapError(ctxBG, dbus.Error{Name: gone}); !errors.Is(err, ErrGone) {
		t.Errorf("value error: %v", err)
	}
	if err := mapError(ctxBG, dbus.NewError("org.freedesktop.DBus.Error.ServiceUnknown", nil)); !errors.Is(err, ErrGone) {
		t.Errorf("pointer error: %v", err)
	}
	if err := mapError(ctxBG, dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}); !errors.Is(err, ErrGone) {
		t.Errorf("no owner: %v", err)
	}
	if err := mapError(ctxBG, dbus.ErrClosed); !errors.Is(err, ErrClosed) {
		t.Errorf("closed: %v", err)
	}
	if err := mapError(ctxBG, dbus.Error{Name: "org.freedesktop.DBus.Error.Disconnected"}); !errors.Is(err, ErrClosed) {
		t.Errorf("disconnected: %v", err)
	}
	other := dbus.Error{Name: "org.example.Boom"}
	if err := mapError(ctxBG, other); errors.Is(err, ErrGone) || errors.Is(err, ErrClosed) {
		t.Errorf("unrelated error was reclassified: %v", err)
	}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if err := mapError(ctx, other); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestDialWithoutSessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	if _, err := Dial(ctxBG); !errors.Is(err, ErrNoBus) {
		t.Fatalf("no address: %v", err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(t.TempDir(), "absent"))
	if _, err := Dial(ctxBG); !errors.Is(err, ErrNoBus) {
		t.Fatalf("missing socket: %v", err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "tcp:host=localhost,port=1")
	if _, err := Dial(ctxBG); !errors.Is(err, ErrNoBus) {
		t.Fatalf("unsupported transport: %v", err)
	}
}

// A bus that accepts the connection and then says nothing must not hold the caller: the context
// ends the handshake and the socket is closed, so no goroutine is left reading it.
func TestHandshakeAbandonedOnCancel(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot listen on a unix socket here: %v", err)
	}
	defer ln.Close()
	closed := make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		io.Copy(io.Discard, c) // returns when the client closes its end
		close(closed)
	}()

	ctx, cancel := context.WithTimeout(ctxBG, 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = connectUnix(ctx, sock)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("handshake took %s to give up", d)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the socket was left open after the handshake was abandoned")
	}
}

func TestDialAddressesTriesEachAndReportsAll(t *testing.T) {
	missing := "unix:path=" + filepath.Join(t.TempDir(), "absent")
	_, err := dialAddresses(ctxBG, "tcp:host=x,port=1;"+missing+";")
	if err == nil {
		t.Fatal("dialed nothing but succeeded")
	}
	if _, err := dialAddresses(ctxBG, " ; "); err == nil {
		t.Error("empty address list succeeded")
	}
}
