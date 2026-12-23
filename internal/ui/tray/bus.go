//go:build linux

package tray

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	busWatcherName  = "org.kde.StatusNotifierWatcher"
	busWatcherPath  = dbus.ObjectPath("/StatusNotifierWatcher")
	busWatcherIface = "org.kde.StatusNotifierWatcher"
	busItemPrefix   = "org.kde.StatusNotifierItem"

	// busCallTimeout bounds every outbound method call the tray makes (name request, watcher
	// registration) so a stalled peer cannot wedge the runner.
	busCallTimeout  = 2 * time.Second
	busSignalBuffer = 32
)

// Run exports fazai's StatusNotifierItem and menu on a private session-bus connection and keeps
// them in sync with changes until ctx is cancelled or changes is closed. Call it in a dedicated
// goroutine, never on the UI thread; it touches no GTK and spawns no processes.
//
// A missing session bus or watcher is silent: Run returns nil immediately when no bus can be
// dialed, and with a bus but no watcher it keeps serving and registers as soon as a watcher
// appears or replaces the previous owner. It returns nil on cancellation, a closed changes
// channel or a lost bus connection after closing the connection (which drops its bus name).
func Run(ctx context.Context, initial Snapshot, changes <-chan Snapshot, act func(Action)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if act == nil {
		return errors.New("tray: nil action callback")
	}
	if ctx.Err() != nil {
		return nil
	}
	bc, err := busDialSession(ctx)
	if err != nil {
		// No usable session bus (headless session, no tray host): stay silent.
		return nil
	}
	return run(ctx, bc, initial, changes, act)
}

// run serves an already dialed connection. Run owns dialing; tests call run directly so they
// can drop the underlying bus socket while the runner is live.
func run(ctx context.Context, bc *busConn, initial Snapshot, changes <-chan Snapshot, act func(Action)) error {
	if act == nil {
		bc.close()
		return errors.New("tray: nil action callback")
	}
	conn := bc.conn
	stopCancel := bc.abortOnCancel(ctx)
	defer stopCancel()
	var (
		sigs chan *dbus.Signal
		wg   sync.WaitGroup
	)
	defer func() {
		// Interrupt a blocked write before waiting for the watcher goroutine and before closing
		// conn: godbus writes hold its close RLock, so cleanup must not wait behind a stalled
		// write from this runner or godbus teardown.
		bc.interruptWrites()
		wg.Wait()
		if sigs != nil {
			conn.RemoveSignal(sigs)
		}
		bc.close()
	}()
	if ctx.Err() != nil {
		return nil
	}

	itemName, err := busRequestItemName(ctx, conn)
	if err != nil {
		if ctx.Err() != nil || conn.Context().Err() != nil {
			return nil
		}
		return fmt.Errorf("tray: requesting bus name: %w", err)
	}

	sigs = make(chan *dbus.Signal, busSignalBuffer)
	conn.Signal(sigs)

	it, err := newSNIItem(conn, initial, act)
	if err != nil {
		return fmt.Errorf("tray: %w", err)
	}
	m, err := exportMenu(conn, initial, act)
	if err != nil {
		return fmt.Errorf("tray: exporting menu: %w", err)
	}

	if err := busWatchOwnerChanges(ctx, conn); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("tray: watching StatusNotifierWatcher: %w", err)
	}
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel() // stops the watcher goroutine before the cleanup defer interrupts and waits
	wg.Add(1)
	go func() {
		defer wg.Done()
		busWatchWatcher(wctx, conn, itemName, sigs)
	}()

	for {
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-conn.Context().Done():
			return nil
		case next, ok := <-changes:
			if !ok {
				return nil
			}
			if err := it.update(next); err != nil {
				if ctx.Err() != nil || conn.Context().Err() != nil {
					return nil
				}
				return fmt.Errorf("tray: updating status notifier item: %w", err)
			}
			if err := m.update(next); err != nil {
				if ctx.Err() != nil || conn.Context().Err() != nil {
					return nil
				}
				return fmt.Errorf("tray: updating tray menu: %w", err)
			}
		}
	}
}

var busItemSeq atomic.Uint64

// busItemName returns a bus name unique to this process and item instance, as SNI requires.
func busItemName() string {
	return fmt.Sprintf("%s-%d-%d", busItemPrefix, os.Getpid(), busItemSeq.Add(1))
}

// busRequestItemName acquires an owned well-known name for this item without queueing behind an
// existing owner.
func busRequestItemName(ctx context.Context, conn *dbus.Conn) (string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		name := busItemName()
		cctx, cancel := context.WithTimeout(ctx, busCallTimeout)
		var reply uint32
		err := conn.BusObject().CallWithContext(cctx, "org.freedesktop.DBus.RequestName",
			dbus.FlagNoAutoStart, name, uint32(dbus.NameFlagDoNotQueue)).Store(&reply)
		cancel()
		if err != nil {
			return "", err
		}
		if dbus.RequestNameReply(reply) == dbus.RequestNameReplyPrimaryOwner {
			return name, nil
		}
	}
	return "", errors.New("no unique StatusNotifierItem bus name available")
}

// busWatchOwnerChanges subscribes to watcher ownership changes before the first registration
// attempt, so a watcher that appears or is replaced is never missed.
func busWatchOwnerChanges(ctx context.Context, conn *dbus.Conn) error {
	cctx, cancel := context.WithTimeout(ctx, busCallTimeout)
	defer cancel()
	return conn.AddMatchSignalContext(cctx,
		dbus.WithMatchSender("org.freedesktop.DBus"),
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, busWatcherName),
	)
}

// busRegisterItem asks the current watcher owner to track this item. FlagNoAutoStart keeps the
// bus from D-Bus-activating a watcher package when none is running.
func busRegisterItem(ctx context.Context, conn *dbus.Conn, itemName string) error {
	cctx, cancel := context.WithTimeout(ctx, busCallTimeout)
	defer cancel()
	obj := conn.Object(busWatcherName, busWatcherPath)
	return obj.CallWithContext(cctx, busWatcherIface+".RegisterStatusNotifierItem",
		dbus.FlagNoAutoStart, itemName).Err
}

// busWatcherOwner extracts the new owner from a watcher NameOwnerChanged signal. ok reports
// whether the signal is a watcher owner change at all; owner is empty when the watcher left.
func busWatcherOwner(sig *dbus.Signal) (owner string, ok bool) {
	if sig == nil || sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) != 3 {
		return "", false
	}
	name, nameOK := sig.Body[0].(string)
	_, oldOK := sig.Body[1].(string)
	newOwner, newOK := sig.Body[2].(string)
	if !nameOK || !oldOK || !newOK || name != busWatcherName {
		return "", false
	}
	return newOwner, true
}

// busWatchWatcher registers with a watcher already on the bus and re-registers whenever a
// watcher appears or replaces the previous owner. It stops when ctx ends or sigs closes.
func busWatchWatcher(ctx context.Context, conn *dbus.Conn, itemName string, sigs <-chan *dbus.Signal) {
	_ = busRegisterItem(ctx, conn, itemName)
	for {
		owner := ""
		select {
		case <-ctx.Done():
			return
		case sig, ok := <-sigs:
			if !ok {
				return
			}
			o, relevant := busWatcherOwner(sig)
			if !relevant || o == "" {
				continue
			}
			owner = o
		}

		// Fold in owner changes queued while we were idle or registering, keeping only the
		// newest owner: a replaced watcher gets one fresh registration, not a backlog.
	drain:
		for {
			select {
			case sig, ok := <-sigs:
				if !ok {
					return
				}
				if o, relevant := busWatcherOwner(sig); relevant {
					owner = o
				}
			default:
				break drain
			}
		}
		if owner == "" || ctx.Err() != nil {
			continue
		}
		_ = busRegisterItem(ctx, conn, itemName)
	}
}
