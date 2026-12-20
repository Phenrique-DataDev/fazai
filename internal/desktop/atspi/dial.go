//go:build !windows

package atspi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	busName = "org.a11y.Bus"
	busPath = "/org/a11y/bus"

	// handshakeTimeout bounds one connect+auth+hello; a wedged bus must not hold the daemon.
	handshakeTimeout = 5 * time.Second
	// writeTimeout bounds one write to the bus when the caller's context has no earlier deadline.
	writeTimeout = 5 * time.Second
)

// busConn is a connected, authenticated bus connection and the socket under it. godbus sends
// synchronously and cannot interrupt a blocked write, so the socket is kept to bound writes.
type busConn struct {
	conn *dbus.Conn
	sock *net.UnixConn
}

// Dial connects to the accessibility bus: it asks the session bus (org.a11y.Bus.GetAddress) where
// the accessibility bus lives and connects there.
//
// It never starts anything: it reads DBUS_SESSION_BUS_ADDRESS (or $XDG_RUNTIME_DIR/bus) and does
// not use godbus's ConnectSessionBus, which can autolaunch a session bus with dbus-launch. It does
// not change the user's accessibility setting. If the session bus or at-spi2-core is missing it
// returns ErrNoBus.
func Dial(ctx context.Context) (Transport, error) {
	addrs := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if addrs == "" {
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			addrs = "unix:path=" + dir + "/bus"
		}
	}
	if addrs == "" {
		return nil, fmt.Errorf("%w: no session bus (DBUS_SESSION_BUS_ADDRESS and XDG_RUNTIME_DIR are unset)", ErrNoBus)
	}
	sess, err := dialAddresses(ctx, addrs)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: session bus: %v", ErrNoBus, err)
	}
	defer sess.conn.Close()

	// Same bounded-send path as every other call: ctx deadline, cancellation, stalled-write handling.
	st := &dbusTransport{conn: sess.conn, sock: sess.sock}
	call, err := st.invoke(ctx, sess.conn.Object(busName, busPath), busName+".GetAddress")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: asking the session bus for the accessibility bus: %v", ErrNoBus, err)
	}
	var addr string
	if err := call.Store(&addr); err != nil || addr == "" {
		return nil, fmt.Errorf("%w: the session bus returned no accessibility bus address", ErrNoBus)
	}

	a11y, err := dialAddresses(ctx, addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: accessibility bus: %v", ErrNoBus, err)
	}
	return &dbusTransport{conn: a11y.conn, sock: a11y.sock}, nil
}

// dialAddresses tries each ';'-separated D-Bus address and returns the first connection that
// completes the handshake. Only unix sockets are supported, which is all a desktop session uses.
func dialAddresses(ctx context.Context, addrs string) (*busConn, error) {
	var errs []error
	for _, a := range strings.Split(addrs, ";") {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		target, err := unixTarget(a)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		c, err := connectUnix(ctx, target)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil, errors.New("empty bus address")
	}
	return nil, errors.Join(errs...)
}

// unixTarget extracts the socket from "unix:path=…" or "unix:abstract=…" (guid etc. are ignored).
func unixTarget(addr string) (string, error) {
	rest, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		return "", fmt.Errorf("unsupported bus address %q (only unix sockets)", addr)
	}
	for _, kv := range strings.Split(rest, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		val, err := url.PathUnescape(v)
		if err != nil || val == "" {
			return "", fmt.Errorf("bad bus address %q", addr)
		}
		switch k {
		case "path":
			return val, nil
		case "abstract":
			return "@" + val, nil
		}
	}
	return "", fmt.Errorf("unsupported bus address %q (no path or abstract socket)", addr)
}

// connectUnix dials, authenticates and says Hello within handshakeTimeout and ctx. When either
// ends first the socket is closed, which unblocks godbus's reader and writer, so the handshake
// returns instead of hanging. The closing callback is joined before returning: nothing of this
// call outlives it except the live connection on success.
func connectUnix(ctx context.Context, target string) (*busConn, error) {
	hctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()

	var d net.Dialer
	nc, err := d.DialContext(hctx, "unix", target)
	if err != nil {
		return nil, err
	}
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		nc.Close()
		return nil, errors.New("bus socket is not a unix connection")
	}
	closed := make(chan struct{})
	stop := context.AfterFunc(hctx, func() {
		uc.Close()
		close(closed)
	})
	// settle ends the callback's life: either it never ran (stop wins) or we wait for it to finish.
	settle := func() (ran bool) {
		if stop() {
			return false
		}
		<-closed
		return true
	}

	conn, err := dbus.DialUnix(uc)
	if err == nil {
		if err = conn.Auth(nil); err == nil {
			err = conn.Hello()
		}
	}
	if settle() {
		// hctx ended and closed the socket under us.
		if conn != nil {
			conn.Close()
		}
		if cerr := hctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, errors.New("bus connection closed during handshake")
	}
	if err != nil {
		if conn != nil {
			conn.Close()
		} else {
			uc.Close()
		}
		return nil, err
	}
	return &busConn{conn: conn, sock: uc}, nil
}

type dbusTransport struct {
	conn *dbus.Conn
	sock *net.UnixConn
}

// boundWrites limits how long sending may block. godbus writes under a lock on the caller's
// goroutine and cannot abandon a blocked write (and a stuck write also stalls every other sender),
// so the socket's write deadline is the only lever: the caller's deadline or writeTimeout, brought
// forward to now if ctx is cancelled. It is reset at the start of every call; concurrent calls of
// one operation share one context, hence one deadline. The returned func ends the watch and must
// run as soon as the send is over.
func (t *dbusTransport) boundWrites(ctx context.Context) (done func()) {
	deadline := time.Now().Add(writeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = t.sock.SetWriteDeadline(deadline)
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = t.sock.SetWriteDeadline(time.Now())
		close(fired)
	})
	return func() {
		if !stop() {
			<-fired
		}
	}
}

// invoke sends one method call and waits for its reply or ctx.
//
// The send is made with a context of its own that is cancelled only after the reply, so that a
// write that times out reports os.ErrDeadlineExceeded instead of racing godbus's own context
// handling. A timed-out write may have left half a message on the socket: the stream is then
// unusable, so it is closed and the connection reported dead (ErrClosed). Waiting for the reply
// is unaffected by write deadlines and ends with ctx.
func (t *dbusTransport) invoke(ctx context.Context, obj dbus.BusObject, method string, args ...any) (*dbus.Call, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sendCtx, cancel := context.WithCancel(context.Background())
	defer cancel() // ends godbus's tracking of the call, answered or not

	endWatch := t.boundWrites(ctx)
	call := obj.GoWithContext(sendCtx, method, 0, make(chan *dbus.Call, 1), args...)
	endWatch()

	// A call that already finished (send failure or instant reply) wins over a context that ended
	// at the same moment, so a stalled write is never reported as a plain cancellation.
	select {
	case <-call.Done:
	default:
		select {
		case <-call.Done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if call.Err != nil {
		if errors.Is(call.Err, os.ErrDeadlineExceeded) {
			t.conn.Close()
			return nil, fmt.Errorf("%w: a write to the bus stalled: %v", ErrClosed, call.Err)
		}
		return nil, mapError(ctx, call.Err)
	}
	return call, nil
}

func (t *dbusTransport) Call(ctx context.Context, o Object, iface, method string, args ...any) ([]any, error) {
	call, err := t.invoke(ctx, t.conn.Object(o.Dest, dbus.ObjectPath(o.Path)), iface+"."+method, args...)
	if err != nil {
		return nil, err
	}
	return call.Body, nil
}

func (t *dbusTransport) Property(ctx context.Context, o Object, iface, name string) (any, error) {
	body, err := t.Call(ctx, o, "org.freedesktop.DBus.Properties", "Get", iface, name)
	if err != nil {
		return nil, err
	}
	if len(body) != 1 {
		return nil, fmt.Errorf("%w: property %s.%s", ErrMalformed, iface, name)
	}
	v, ok := body[0].(dbus.Variant)
	if !ok {
		return nil, fmt.Errorf("%w: property %s.%s is not a variant", ErrMalformed, iface, name)
	}
	return v.Value(), nil
}

func (t *dbusTransport) ProcessID(ctx context.Context, dest string) (int, error) {
	call, err := t.invoke(ctx, t.conn.BusObject(), "org.freedesktop.DBus.GetConnectionUnixProcessID", dest)
	if err != nil {
		return 0, err
	}
	var pid uint32
	if err := call.Store(&pid); err != nil {
		return 0, fmt.Errorf("%w: process id of %s: %v", ErrMalformed, dest, err)
	}
	return int(pid), nil
}

func (t *dbusTransport) Close() error { return t.conn.Close() }

// mapError turns godbus errors into the package's sentinels so callers need not know godbus.
func mapError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, dbus.ErrClosed) {
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	var name string
	var val dbus.Error
	var ptr *dbus.Error
	switch {
	case errors.As(err, &val):
		name = val.Name
	case errors.As(err, &ptr) && ptr != nil:
		name = ptr.Name
	}
	switch name {
	case "org.freedesktop.DBus.Error.UnknownObject",
		"org.freedesktop.DBus.Error.ServiceUnknown",
		"org.freedesktop.DBus.Error.NameHasNoOwner":
		return fmt.Errorf("%w: %v", ErrGone, err)
	case "org.freedesktop.DBus.Error.Disconnected":
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	return err
}
