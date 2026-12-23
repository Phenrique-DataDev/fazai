//go:build linux

package tray

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/nathabonfim59/fazai/internal/core"
)

// The live tray tests share privateTrayBus from the menu tests: it checks the
// FAZAI_LIVE_TRAY=1 opt-in and refuses any bus that is not a private dbus-run-session bus.
// Run them on Boat only:
//
//	FAZAI_LIVE_TRAY=1 dbus-run-session -- go test ./internal/ui/tray -run TestLiveTray -count=1 -timeout=30s

func sniTestDialBus(t *testing.T) *dbus.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	bc, err := busDialSession(ctx)
	if err != nil {
		t.Fatalf("dialing private test bus: %v", err)
	}
	return bc.conn
}

func sniTestRequestName(conn *dbus.Conn, name string) (dbus.RequestNameReply, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var reply uint32
	err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.RequestName",
		dbus.FlagNoAutoStart, name, uint32(dbus.NameFlagDoNotQueue)).Store(&reply)
	return dbus.RequestNameReply(reply), err
}

// sniTestWatcher is a minimal org.kde.StatusNotifierWatcher fake. It records the item service
// name from RegisterStatusNotifierItem; when blocking is set the method notifies started and
// then stalls until stopped.
type sniTestWatcher struct {
	conn       *dbus.Conn
	started    chan string
	regs       chan string
	block      chan struct{}
	unblockOne sync.Once
	stopOnce   sync.Once
}

func sniTestNewWatcher(t *testing.T, blocking bool) *sniTestWatcher {
	t.Helper()
	conn := sniTestDialBus(t)
	w := &sniTestWatcher{conn: conn, started: make(chan string, 32), regs: make(chan string, 32)}
	if blocking {
		w.block = make(chan struct{})
	}
	// Pin the literal watcher object path Waybar's watcher.cpp exports instead of reusing
	// production's constant, so a wrong production path cannot hide behind the fake.
	if err := conn.Export(w, dbus.ObjectPath("/StatusNotifierWatcher"), busWatcherIface); err != nil {
		w.unblockHandler()
		_ = conn.Close()
		t.Fatalf("exporting fake watcher: %v", err)
	}
	reply, err := sniTestRequestName(conn, busWatcherName)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		w.unblockHandler()
		_ = conn.Close()
		t.Fatalf("fake watcher taking %s: reply=%v err=%v", busWatcherName, reply, err)
	}
	t.Cleanup(w.stop)
	return w
}

func (w *sniTestWatcher) RegisterStatusNotifierItem(service string) *dbus.Error {
	select {
	case w.started <- service:
	default:
	}
	if w.block != nil {
		select {
		case <-w.block:
		case <-time.After(5 * time.Second):
		}
	}
	select {
	case w.regs <- service:
	default:
	}
	return nil
}

func sniTestCheckItemName(t *testing.T, service string) {
	t.Helper()
	if service == "" {
		t.Fatal("watcher received an empty item service name")
	}
	prefix := fmt.Sprintf("%s-%d-", busItemPrefix, os.Getpid())
	if !strings.HasPrefix(service, prefix) {
		t.Errorf("registered service = %q, want prefix %q", service, prefix)
	}
}

func (w *sniTestWatcher) unblockHandler() {
	w.unblockOne.Do(func() {
		if w.block != nil {
			close(w.block)
		}
	})
}

func (w *sniTestWatcher) stop() {
	w.stopOnce.Do(func() {
		w.unblockHandler()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = w.conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ReleaseName",
			dbus.FlagNoAutoStart, busWatcherName).Err
		cancel()
		_ = w.conn.Close()
	})
}

func (w *sniTestWatcher) waitStarted(t *testing.T) string {
	t.Helper()
	select {
	case service := <-w.started:
		sniTestCheckItemName(t, service)
		return service
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for watcher registration to start")
		return ""
	}
}

func (w *sniTestWatcher) waitRegistration(t *testing.T) string {
	t.Helper()
	select {
	case service := <-w.regs:
		sniTestCheckItemName(t, service)
		return service
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for StatusNotifierWatcher registration")
		return ""
	}
}

type sniTestRun struct {
	cancel  context.CancelFunc
	changes chan Snapshot
	done    chan error
	stopped chan struct{}
}

func sniTestStartRun(t *testing.T, initial Snapshot, act func(Action)) *sniTestRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := &sniTestRun{
		cancel:  cancel,
		changes: make(chan Snapshot, 16),
		done:    make(chan error, 1),
		stopped: make(chan struct{}),
	}
	go func() {
		err := Run(ctx, initial, h.changes, act)
		h.done <- err
		close(h.stopped)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-h.stopped:
		case <-time.After(4 * time.Second):
			t.Errorf("Run did not stop within 4s of cleanup cancel")
		}
	})
	return h
}

func (h *sniTestRun) send(t *testing.T, snap Snapshot) {
	t.Helper()
	select {
	case h.changes <- snap:
	case <-time.After(2 * time.Second):
		t.Fatal("sending snapshot to Run timed out")
	}
}

func (h *sniTestRun) cancelAndWait(t *testing.T) error {
	t.Helper()
	h.cancel()
	return h.wait(t)
}

func (h *sniTestRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-h.stopped:
		return <-h.done
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not return within 4s")
		return nil
	}
}

func sniTestCall(t *testing.T, obj dbus.BusObject, method string, args ...any) *dbus.Call {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	call := obj.CallWithContext(ctx, method, dbus.FlagNoAutoStart, args...)
	if call.Err != nil {
		t.Fatalf("calling %s: %v", method, call.Err)
	}
	return call
}

func sniTestGetAllProps(t *testing.T, client *dbus.Conn, service string) map[string]dbus.Variant {
	t.Helper()
	call := sniTestCall(t, client.Object(service, sniItemPath), "org.freedesktop.DBus.Properties.GetAll", sniItemInterface)
	if len(call.Body) != 1 {
		t.Fatalf("GetAll reply has %d values, want 1", len(call.Body))
	}
	// Read the variants straight from the decoded reply: godbus Store into map[string]Variant
	// re-boxes complex values (a(iiay) becomes aav, (sa(iiay)ss) becomes av) and hides the real
	// wire signatures. PropertiesChanged does the same raw Body inspection.
	all, ok := call.Body[0].(map[string]dbus.Variant)
	if !ok {
		t.Fatalf("GetAll reply has type %T, want map[string]dbus.Variant", call.Body[0])
	}
	return all
}

func sniTestGetProp(t *testing.T, client *dbus.Conn, service, prop string) dbus.Variant {
	t.Helper()
	call := sniTestCall(t, client.Object(service, sniItemPath), "org.freedesktop.DBus.Properties.Get", sniItemInterface, prop)
	if len(call.Body) != 1 {
		t.Fatalf("Get %s reply has %d values, want 1", prop, len(call.Body))
	}
	v, ok := call.Body[0].(dbus.Variant)
	if !ok {
		t.Fatalf("Get %s reply has type %T, want dbus.Variant", prop, call.Body[0])
	}
	return v
}

func sniTestGetString(t *testing.T, client *dbus.Conn, service, prop string) string {
	t.Helper()
	v := sniTestGetProp(t, client, service, prop)
	var s string
	if err := v.Store(&s); err != nil {
		t.Fatalf("storing %s string: %v", prop, err)
	}
	return s
}

func sniTestCheckSNIProps(t *testing.T, client *dbus.Conn, service string, snap Snapshot) {
	t.Helper()
	all := sniTestGetAllProps(t, client, service)
	wantSig := map[string]string{
		"Category":            "s",
		"Id":                  "s",
		"Title":               "s",
		"Status":              "s",
		"WindowId":            "i",
		"IconThemePath":       "s",
		"Menu":                "o",
		"ItemIsMenu":          "b",
		"IconName":            "s",
		"IconPixmap":          "a(iiay)",
		"OverlayIconName":     "s",
		"OverlayIconPixmap":   "a(iiay)",
		"AttentionIconName":   "s",
		"AttentionIconPixmap": "a(iiay)",
		"AttentionMovieName":  "s",
		"ToolTip":             "(sa(iiay)ss)",
	}
	if len(all) != len(wantSig) {
		t.Errorf("GetAll returned %d properties, want %d", len(all), len(wantSig))
	}
	for name, sig := range wantSig {
		v, ok := all[name]
		if !ok {
			t.Errorf("GetAll missing property %s", name)
			continue
		}
		if got := v.Signature().String(); got != sig {
			t.Errorf("property %s wire signature = %q, want %q", name, got, sig)
		}
	}
	str := func(name string) string {
		v, ok := all[name]
		if !ok {
			return ""
		}
		var s string
		if err := v.Store(&s); err != nil {
			t.Fatalf("storing property %s: %v", name, err)
		}
		return s
	}
	if got := str("Category"); got != sniItemCategory {
		t.Errorf("Category = %q, want %q", got, sniItemCategory)
	}
	if got := str("Id"); got != sniItemID {
		t.Errorf("Id = %q, want %q", got, sniItemID)
	}
	if got := str("Title"); got != snap.Title() {
		t.Errorf("Title = %q, want %q", got, snap.Title())
	}
	if got := str("Status"); got != sniStatusFor(snap.State) {
		t.Errorf("Status = %q, want %q", got, sniStatusFor(snap.State))
	}
	for _, name := range []string{"IconThemePath", "IconName", "OverlayIconName", "AttentionIconName", "AttentionMovieName"} {
		if got := str(name); got != "" {
			t.Errorf("%s = %q, want empty", name, got)
		}
	}

	var windowID int32
	if err := all["WindowId"].Store(&windowID); err != nil || windowID != 0 {
		t.Errorf("WindowId = %d, %v; want 0", windowID, err)
	}
	var isMenu bool
	if err := all["ItemIsMenu"].Store(&isMenu); err != nil || isMenu {
		t.Errorf("ItemIsMenu = %v, %v; want false", isMenu, err)
	}
	var menu dbus.ObjectPath
	if err := all["Menu"].Store(&menu); err != nil || menu != menuPath {
		t.Errorf("Menu = %q, %v; want %q", menu, err, menuPath)
	}

	var icon []Pixmap
	if err := all["IconPixmap"].Store(&icon); err != nil {
		t.Fatalf("storing IconPixmap: %v", err)
	}
	sniTestPixmapsEqual(t, icon, snap.Pixmaps())

	var attention []Pixmap
	if err := all["AttentionIconPixmap"].Store(&attention); err != nil {
		t.Fatalf("storing AttentionIconPixmap: %v", err)
	}
	if sniNeedsAttention(snap.State) {
		sniTestPixmapsEqual(t, attention, snap.Pixmaps())
	} else if len(attention) != 0 {
		t.Errorf("AttentionIconPixmap has %d entries while Status is Active", len(attention))
	}

	var overlay []Pixmap
	if err := all["OverlayIconPixmap"].Store(&overlay); err != nil || len(overlay) != 0 {
		t.Errorf("OverlayIconPixmap = %d entries, %v; want empty", len(overlay), err)
	}

	var tip sniToolTip
	if err := all["ToolTip"].Store(&tip); err != nil {
		t.Fatalf("storing ToolTip: %v", err)
	}
	if tip.Title != snap.Title() || tip.Description != "" || tip.IconName != "" || len(tip.IconPixmap) != 0 {
		t.Errorf("ToolTip = %+v, want title %q and empty description/icon", tip, snap.Title())
	}

	// Get must agree with GetAll for a representative property.
	statusVariant := sniTestGetProp(t, client, service, "Status")
	if statusVariant.Signature().String() != "s" {
		t.Errorf("Get Status signature = %q, want s", statusVariant.Signature())
	}
	var status string
	if err := statusVariant.Store(&status); err != nil || status != str("Status") {
		t.Errorf("Get Status = %q, %v; GetAll = %q", status, err, str("Status"))
	}
}

func sniTestWatchSignals(t *testing.T, client *dbus.Conn) chan *dbus.Signal {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.AddMatchSignalContext(ctx, dbus.WithMatchInterface(sniItemInterface)); err != nil {
		t.Fatalf("adding item signal match: %v", err)
	}
	if err := client.AddMatchSignalContext(ctx, dbus.WithMatchInterface("org.freedesktop.DBus.Properties")); err != nil {
		t.Fatalf("adding properties signal match: %v", err)
	}
	ch := make(chan *dbus.Signal, 128)
	client.Signal(ch)
	t.Cleanup(func() { client.RemoveSignal(ch) })
	return ch
}

func sniTestWaitSignal(t *testing.T, ch chan *dbus.Signal, what string, want func(*dbus.Signal) bool) *dbus.Signal {
	t.Helper()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		select {
		case sig, ok := <-ch:
			if !ok {
				t.Fatalf("signal channel closed while waiting for %s", what)
			}
			if sig != nil && want(sig) {
				return sig
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", what)
			return nil
		}
	}
}

func sniTestIsItemPropertiesChanged(sig *dbus.Signal) bool {
	if sig == nil || sig.Name != "org.freedesktop.DBus.Properties.PropertiesChanged" || len(sig.Body) != 3 {
		return false
	}
	iface, _ := sig.Body[0].(string)
	return iface == sniItemInterface
}

// sniTestExpectSNISignals checks the exact org.kde.StatusNotifierItem signal members from the
// spec in emission order, followed by PropertiesChanged listing exactly changed with the given
// D-Bus signatures. status is the NewStatus argument when NewStatus is expected.
func sniTestExpectSNISignals(t *testing.T, sigs chan *dbus.Signal, signals []string, status string, changed map[string]string) {
	t.Helper()
	for _, member := range signals {
		member := member
		what := "signal " + member
		sig := sniTestWaitSignal(t, sigs, what, func(s *dbus.Signal) bool {
			return s.Name == sniItemInterface+"."+member
		})
		if member == "NewStatus" {
			if len(sig.Body) != 1 || sig.Body[0] != status {
				t.Errorf("NewStatus body = %v, want [%q]", sig.Body, status)
			}
		} else if len(sig.Body) != 0 {
			t.Errorf("%s body = %v, want empty", member, sig.Body)
		}
	}
	if len(changed) == 0 {
		return
	}
	sig := sniTestWaitSignal(t, sigs, "item PropertiesChanged", sniTestIsItemPropertiesChanged)
	props, ok := sig.Body[1].(map[string]dbus.Variant)
	if !ok {
		t.Fatalf("PropertiesChanged changed map has type %T", sig.Body[1])
	}
	if len(props) != len(changed) {
		t.Errorf("PropertiesChanged changed %d properties, want %d (%v)", len(props), len(changed), props)
	}
	for name, signature := range changed {
		v, ok := props[name]
		if !ok {
			t.Errorf("PropertiesChanged missing changed property %s", name)
			continue
		}
		if got := v.Signature().String(); got != signature {
			t.Errorf("PropertiesChanged %s signature = %q, want %q", name, got, signature)
		}
		if name == "Status" && status != "" && v.Value() != status {
			t.Errorf("PropertiesChanged Status = %v, want %q", v.Value(), status)
		}
	}
	inval, ok := sig.Body[2].([]string)
	if !ok || len(inval) != 0 {
		t.Errorf("PropertiesChanged invalidated = %v, want empty", sig.Body[2])
	}
}

func sniTestExpectNoItemSignals(t *testing.T, sigs chan *dbus.Signal, wait time.Duration) {
	t.Helper()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		select {
		case sig, ok := <-sigs:
			if !ok {
				t.Fatal("signal channel closed while checking for unexpected item signals")
			}
			if sig == nil {
				continue
			}
			if strings.HasPrefix(sig.Name, sniItemInterface+".") || sniTestIsItemPropertiesChanged(sig) {
				t.Errorf("unexpected item signal %s %v", sig.Name, sig.Body)
			}
		case <-timer.C:
			return
		}
	}
}

func sniTestNameHasOwner(t *testing.T, client *dbus.Conn, name string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var owned bool
	err := client.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner",
		dbus.FlagNoAutoStart, name).Store(&owned)
	if err != nil {
		t.Fatalf("NameHasOwner(%q): %v", name, err)
	}
	return owned
}

func sniTestWaitNameReleased(t *testing.T, client *dbus.Conn, name string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if !sniTestNameHasOwner(t, client, name) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("bus name %q is still owned after Run returned", name)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sniTestWaitItemName(t *testing.T, client *dbus.Conn) string {
	t.Helper()
	prefix := fmt.Sprintf("%s-%d-", busItemPrefix, os.Getpid())
	deadline := time.Now().Add(3 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		var names []string
		err := client.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ListNames",
			dbus.FlagNoAutoStart).Store(&names)
		cancel()
		if err != nil {
			t.Fatalf("listing bus names: %v", err)
		}
		for _, name := range names {
			if strings.HasPrefix(name, prefix) {
				return name
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no item bus name with prefix %q appeared on the bus", prefix)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLiveTraySNIPropertiesAndActivate(t *testing.T) {
	client := privateTrayBus(t)
	w := sniTestNewWatcher(t, false)
	actions := make(chan Action, 16)
	initial := Snapshot{State: core.StateIdle}
	h := sniTestStartRun(t, initial, func(a Action) { actions <- a })
	service := w.waitRegistration(t)
	sniTestCheckSNIProps(t, client, service, initial)

	obj := client.Object(service, sniItemPath)
	call := sniTestCall(t, obj, "org.freedesktop.DBus.Introspectable.Introspect")
	var introspected string
	if err := call.Store(&introspected); err != nil {
		t.Fatalf("storing introspection: %v", err)
	}
	for _, want := range []string{
		`interface name="org.kde.StatusNotifierItem"`,
		`name="IconPixmap" type="a(iiay)"`,
		`name="Menu" type="o"`,
		`name="ToolTip" type="(sa(iiay)ss)"`,
		`method name="Activate"`,
		`signal name="NewStatus"`,
	} {
		if !strings.Contains(introspected, want) {
			t.Errorf("introspection missing %q", want)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	setCall := obj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Set", dbus.FlagNoAutoStart,
		sniItemInterface, "Title", dbus.MakeVariant("other"))
	cancel()
	if setCall.Err == nil {
		t.Error("Properties.Set on a read-only item property succeeded")
	}
	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	getCall := obj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart,
		sniItemInterface, "Missing")
	cancel()
	if getCall.Err == nil {
		t.Error("Properties.Get on an unknown property succeeded")
	}

	sniTestCall(t, obj, sniItemInterface+".SecondaryActivate", int32(1), int32(2))
	sniTestCall(t, obj, sniItemInterface+".ContextMenu", int32(1), int32(2))
	sniTestCall(t, obj, sniItemInterface+".Scroll", int32(-1), "vertical")
	sniTestCall(t, obj, sniItemInterface+".Activate", int32(10), int32(20))
	select {
	case got := <-actions:
		if got != Open {
			t.Errorf("Activate dispatched %v, want %v", got, Open)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Activate did not dispatch the Open action")
	}
	select {
	case extra := <-actions:
		t.Errorf("unexpected extra action %v", extra)
	case <-time.After(150 * time.Millisecond):
	}

	if err := h.cancelAndWait(t); err != nil {
		t.Fatalf("Run returned %v on cancel, want nil", err)
	}
	sniTestWaitNameReleased(t, client, service)
}

func TestLiveTraySNISignalsAndChanges(t *testing.T) {
	client := privateTrayBus(t)
	w := sniTestNewWatcher(t, false)
	actions := make(chan Action, 16)
	initial := Snapshot{State: core.StateIdle}
	h := sniTestStartRun(t, initial, func(a Action) { actions <- a })
	service := w.waitRegistration(t)
	sigs := sniTestWatchSignals(t, client)
	_ = actions
	sniTestCheckSNIProps(t, client, service, initial)

	waiting := Snapshot{State: core.StateWaiting}
	h.send(t, waiting)
	sniTestExpectSNISignals(t, sigs,
		[]string{"NewIcon", "NewAttentionIcon", "NewStatus"},
		sniStatusNeedsAttention,
		map[string]string{"IconPixmap": "a(iiay)", "AttentionIconPixmap": "a(iiay)", "Status": "s"})
	sniTestCheckSNIProps(t, client, service, waiting)
	if got := sniTestGetString(t, client, service, "Status"); got != sniStatusNeedsAttention {
		t.Errorf("Status after waiting = %q, want %q", got, sniStatusNeedsAttention)
	}

	// Re-sending the same snapshot must not emit item signals.
	h.send(t, waiting)
	sniTestExpectNoItemSignals(t, sigs, 200*time.Millisecond)

	// Yolo changes the icon set.
	yolo := Snapshot{State: core.StateWaiting, Yolo: true}
	h.send(t, yolo)
	sniTestExpectSNISignals(t, sigs,
		[]string{"NewIcon", "NewAttentionIcon"},
		"",
		map[string]string{"IconPixmap": "a(iiay)", "AttentionIconPixmap": "a(iiay)"})
	sniTestCheckSNIProps(t, client, service, yolo)

	// Returning to an active state clears the attention icon and status.
	idle := Snapshot{State: core.StateIdle}
	h.send(t, idle)
	sniTestExpectSNISignals(t, sigs,
		[]string{"NewIcon", "NewAttentionIcon", "NewStatus"},
		sniStatusActive,
		map[string]string{"IconPixmap": "a(iiay)", "AttentionIconPixmap": "a(iiay)", "Status": "s"})
	sniTestCheckSNIProps(t, client, service, idle)
	if got := sniTestGetString(t, client, service, "Status"); got != sniStatusActive {
		t.Errorf("Status after idle = %q, want %q", got, sniStatusActive)
	}

	close(h.changes)
	if err := h.wait(t); err != nil {
		t.Fatalf("Run returned %v on closed changes, want nil", err)
	}
	sniTestWaitNameReleased(t, client, service)
}

func TestLiveTraySNILateWatcher(t *testing.T) {
	client := privateTrayBus(t)
	actions := make(chan Action, 16)
	initial := Snapshot{State: core.StateIdle}
	h := sniTestStartRun(t, initial, func(a Action) { actions <- a })
	_ = actions

	// No watcher yet: Run stays alive silently, and still applies changes.
	itemName := sniTestWaitItemName(t, client)
	sigs := sniTestWatchSignals(t, client)
	waiting := Snapshot{State: core.StateWaiting}
	h.send(t, waiting)
	sniTestExpectSNISignals(t, sigs,
		[]string{"NewIcon", "NewAttentionIcon", "NewStatus"},
		sniStatusNeedsAttention,
		map[string]string{"IconPixmap": "a(iiay)", "AttentionIconPixmap": "a(iiay)", "Status": "s"})
	select {
	case <-h.stopped:
		t.Fatal("Run exited with no watcher while changes were open")
	default:
	}

	w := sniTestNewWatcher(t, false)
	service := w.waitRegistration(t)
	if service != itemName {
		t.Errorf("late registration = %q, want %q", service, itemName)
	}
	sniTestCheckSNIProps(t, client, service, waiting)

	if err := h.cancelAndWait(t); err != nil {
		t.Fatalf("Run returned %v on cancel, want nil", err)
	}
	sniTestWaitNameReleased(t, client, service)
}

func TestLiveTraySNIWatcherReplacement(t *testing.T) {
	client := privateTrayBus(t)
	w1 := sniTestNewWatcher(t, false)
	actions := make(chan Action, 16)
	initial := Snapshot{State: core.StateIdle}
	h := sniTestStartRun(t, initial, func(a Action) { actions <- a })
	service := w1.waitStarted(t)
	if registered := w1.waitRegistration(t); registered != service {
		t.Errorf("first registration = %q, want %q", registered, service)
	}
	sniTestCheckSNIProps(t, client, service, initial)
	sigs := sniTestWatchSignals(t, client)

	// Replace the watcher while a state change is in flight.
	w1.stop()
	waiting := Snapshot{State: core.StateWaiting}
	h.send(t, waiting)
	w2 := sniTestNewWatcher(t, false)
	if started := w2.waitStarted(t); started != service {
		t.Errorf("replacement registration started for %q, want %q", started, service)
	}
	if registered := w2.waitRegistration(t); registered != service {
		t.Errorf("replacement registered %q, want %q", registered, service)
	}
	sniTestExpectSNISignals(t, sigs,
		[]string{"NewIcon", "NewAttentionIcon", "NewStatus"},
		sniStatusNeedsAttention,
		map[string]string{"IconPixmap": "a(iiay)", "AttentionIconPixmap": "a(iiay)", "Status": "s"})
	sniTestCheckSNIProps(t, client, service, waiting)

	obj := client.Object(service, sniItemPath)
	sniTestCall(t, obj, sniItemInterface+".Activate", int32(0), int32(0))
	select {
	case got := <-actions:
		if got != Open {
			t.Errorf("action after replacement = %v, want %v", got, Open)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Activate after watcher replacement did not dispatch")
	}

	if err := h.cancelAndWait(t); err != nil {
		t.Fatalf("Run returned %v on cancel, want nil", err)
	}
	sniTestWaitNameReleased(t, client, service)
}

func TestLiveTraySNIUnresponsiveWatcher(t *testing.T) {
	client := privateTrayBus(t)
	w := sniTestNewWatcher(t, true) // RegisterStatusNotifierItem notifies started then stalls
	actions := make(chan Action, 16)
	initial := Snapshot{State: core.StateIdle}
	h := sniTestStartRun(t, initial, func(a Action) { actions <- a })
	service := w.waitStarted(t)
	sigs := sniTestWatchSignals(t, client)

	// Snapshot changes and activation must not wait on the stalled registration.
	waiting := Snapshot{State: core.StateWaiting}
	h.send(t, waiting)
	sniTestExpectSNISignals(t, sigs,
		[]string{"NewIcon", "NewAttentionIcon", "NewStatus"},
		sniStatusNeedsAttention,
		map[string]string{"IconPixmap": "a(iiay)", "AttentionIconPixmap": "a(iiay)", "Status": "s"})
	sniTestCheckSNIProps(t, client, service, waiting)
	obj := client.Object(service, sniItemPath)
	start := time.Now()
	sniTestCall(t, obj, sniItemInterface+".Activate", int32(0), int32(0))
	select {
	case got := <-actions:
		if got != Open {
			t.Errorf("action = %v, want %v", got, Open)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Activate blocked by a stalled watcher registration")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("Activate took %s while the watcher was stalled", d)
	}

	// Cancellation aborts the stalled registration promptly.
	start = time.Now()
	if err := h.cancelAndWait(t); err != nil {
		t.Fatalf("Run returned %v on cancel, want nil", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Run cancel took %s with a stalled watcher", d)
	}
	sniTestWaitNameReleased(t, client, service)
}

func TestLiveTraySNIUniqueNamesAndClosedChanges(t *testing.T) {
	client := privateTrayBus(t)
	w := sniTestNewWatcher(t, false)
	act1 := make(chan Action, 8)
	act2 := make(chan Action, 8)
	h1 := sniTestStartRun(t, Snapshot{State: core.StateIdle}, func(a Action) { act1 <- a })
	name1 := w.waitRegistration(t)
	h2 := sniTestStartRun(t, Snapshot{State: core.StateIdle, Yolo: true}, func(a Action) { act2 <- a })
	name2 := w.waitRegistration(t)
	if name1 == name2 {
		t.Fatalf("two items registered the same bus name %q", name1)
	}

	sniTestCall(t, client.Object(name1, sniItemPath), sniItemInterface+".Activate", int32(0), int32(0))
	select {
	case got := <-act1:
		if got != Open {
			t.Errorf("first item action = %v, want %v", got, Open)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first item Activate not delivered")
	}
	sniTestCall(t, client.Object(name2, sniItemPath), sniItemInterface+".Activate", int32(0), int32(0))
	select {
	case got := <-act2:
		if got != Open {
			t.Errorf("second item action = %v, want %v", got, Open)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second item Activate not delivered")
	}
	select {
	case extra := <-act1:
		t.Errorf("first item received the second item's action %v", extra)
	case <-time.After(100 * time.Millisecond):
	}

	// Closing the first item's changes channel ends it and releases only its own name.
	close(h1.changes)
	if err := h1.wait(t); err != nil {
		t.Errorf("first Run returned %v on closed changes, want nil", err)
	}
	sniTestWaitNameReleased(t, client, name1)
	if !sniTestNameHasOwner(t, client, name2) {
		t.Error("second item's bus name disappeared with the first")
	}

	if err := h2.cancelAndWait(t); err != nil {
		t.Errorf("second Run returned %v on cancel, want nil", err)
	}
	sniTestWaitNameReleased(t, client, name2)
}

func TestLiveTraySNINoHostCancelAndClose(t *testing.T) {
	client := privateTrayBus(t)
	act := func(Action) {}
	// No watcher at all: Run stays alive and exits cleanly on cancel or closed changes.
	h1 := sniTestStartRun(t, Snapshot{State: core.StateIdle}, act)
	name := sniTestWaitItemName(t, client)
	if err := h1.cancelAndWait(t); err != nil {
		t.Fatalf("Run returned %v on cancel with no watcher, want nil", err)
	}
	sniTestWaitNameReleased(t, client, name)

	h2 := sniTestStartRun(t, Snapshot{State: core.StateIdle}, act)
	name2 := sniTestWaitItemName(t, client)
	close(h2.changes)
	if err := h2.wait(t); err != nil {
		t.Fatalf("Run returned %v on closed changes with no watcher, want nil", err)
	}
	sniTestWaitNameReleased(t, client, name2)
}

func TestLiveTraySNINilActionRejected(t *testing.T) {
	conn := privateTrayBus(t)
	snap := Snapshot{State: core.StateIdle}
	if _, err := newSNIItem(conn, snap, func(Action) {}); err != nil {
		t.Fatalf("valid item export on the private bus connection failed: %v", err)
	}
	if _, err := newSNIItem(conn, snap, nil); err == nil || !strings.Contains(err.Error(), "nil action") {
		t.Fatalf("newSNIItem with nil act on a valid connection = %v, want nil action error", err)
	}
}

// TestLiveTraySNIDisconnectWhileIdle drops the bus socket under an idle runner and expects it
// to return promptly with its item name released.
func TestLiveTraySNIDisconnectWhileIdle(t *testing.T) {
	client := privateTrayBus(t)
	w := sniTestNewWatcher(t, false)
	actions := make(chan Action, 8)
	ctx, cancel := context.WithCancel(context.Background())
	bc, err := busDialSession(ctx)
	if err != nil {
		cancel()
		t.Fatalf("dialing private test bus: %v", err)
	}
	changes := make(chan Snapshot)
	done := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		done <- run(ctx, bc, Snapshot{State: core.StateIdle}, changes, func(a Action) { actions <- a })
		close(stopped)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(4 * time.Second):
			t.Errorf("run did not stop after cleanup")
		}
	})
	service := w.waitRegistration(t)
	sniTestCheckSNIProps(t, client, service, Snapshot{State: core.StateIdle})

	// Drop the connection like a vanished session bus while changes stays idle.
	start := time.Now()
	if err := bc.raw.Close(); err != nil {
		t.Fatalf("closing raw bus socket: %v", err)
	}
	select {
	case <-stopped:
		if err := <-done; err != nil {
			t.Fatalf("run returned %v after bus disconnect, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not return after the bus disconnected while idle")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("disconnect shutdown took %s", d)
	}
	sniTestWaitNameReleased(t, client, service)
}

// TestLiveTraySNIBlockedWriteCancelAndCleanup uses an in-memory D-Bus connection with no reader
// so a signal write blocks, then verifies context cancellation and connection cleanup both
// interrupt it promptly. It is gated by the private tray bus like the other live tray tests.
func TestLiveTraySNIBlockedWriteCancelAndCleanup(t *testing.T) {
	_ = privateTrayBus(t)
	t.Run("context cancel interrupts blocked write", func(t *testing.T) {
		bc, conn, started := sniTestPipeConn(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := bc.abortOnCancel(ctx)
		defer stop()
		writeDone := make(chan error, 1)
		go func() {
			writeDone <- conn.Emit(sniItemPath, sniItemInterface+".NewIcon")
		}()
		sniTestWaitWriteStarted(t, started)
		start := time.Now()
		cancel()
		select {
		case err := <-writeDone:
			if err == nil {
				t.Error("blocked write reported success after cancellation")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("context cancellation did not interrupt the blocked write")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("cancelling the blocked write took %s", d)
		}
		wait := make(chan struct{})
		go func() {
			bc.close()
			close(wait)
		}()
		select {
		case <-wait:
		case <-time.After(2 * time.Second):
			t.Fatal("connection cleanup blocked after cancellation")
		}
	})

	t.Run("cleanup interrupts blocked write", func(t *testing.T) {
		bc, conn, started := sniTestPipeConn(t)
		writeDone := make(chan error, 1)
		go func() {
			writeDone <- conn.Emit(sniItemPath, sniItemInterface+".NewIcon")
		}()
		sniTestWaitWriteStarted(t, started)
		start := time.Now()
		wait := make(chan struct{})
		go func() {
			bc.close()
			close(wait)
		}()
		select {
		case <-wait:
		case <-time.After(2 * time.Second):
			t.Fatal("connection cleanup blocked behind a stalled write")
		}
		select {
		case err := <-writeDone:
			if err == nil {
				t.Error("blocked write reported success after cleanup")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("cleanup did not unblock the stalled write")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("cleanup of the blocked write took %s", d)
		}
	})
}

func sniTestWaitWriteStarted(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("signal write never reached the connection")
	}
}

// sniTestWriteSignalConn wraps a net.Conn so tests can wait for a write to actually start before
// interrupting it.
type sniTestWriteSignalConn struct {
	net.Conn
	started chan struct{}
	once    sync.Once
}

func (c *sniTestWriteSignalConn) Write(p []byte) (int, error) {
	c.once.Do(func() { close(c.started) })
	return c.Conn.Write(p)
}

func sniTestPipeConn(t *testing.T) (*busConn, *dbus.Conn, <-chan struct{}) {
	t.Helper()
	local, peer := net.Pipe()
	t.Cleanup(func() {
		_ = peer.Close()
		_ = local.Close()
	})
	signaled := &sniTestWriteSignalConn{Conn: local, started: make(chan struct{})}
	conn, err := dbus.NewConn(signaled)
	if err != nil {
		t.Fatalf("dbus.NewConn on in-memory pipe: %v", err)
	}
	return &busConn{conn: conn, raw: signaled}, conn, signaled.started
}
