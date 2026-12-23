//go:build linux

package ui

// Live proof of the tray as the desktop's StatusNotifierHost sees it: the real App exports the
// item on a private session bus while a test-only watcher and host client use the public SNI and
// com.canonical.dbusmenu wire. The controller is fake, so Open, yolo, listening and Quit exercise
// the real host logic without an agent, audio, accessibility or any action on a real desktop.
// The nested niri output is scale 2 on purpose: the captures below prove the full-size path the
// compositor actually presents.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	trayBusTimeout  = 2 * time.Second
	trayLiveWait    = 4 * time.Second
	trayLivePoll    = 50 * time.Millisecond
	traySettleWait  = 150 * time.Millisecond
	trayCaptureWait = 8 * time.Second

	traySNIInterface     = "org.kde.StatusNotifierItem"
	trayWatcherInterface = "org.kde.StatusNotifierWatcher"
	trayMenuInterface    = "com.canonical.dbusmenu"
	trayPropsInterface   = "org.freedesktop.DBus.Properties"
	trayDBusInterface    = "org.freedesktop.DBus"
	trayDBusService      = "org.freedesktop.DBus"

	traySNIPath dbus.ObjectPath = "/StatusNotifierItem"
	// The watcher object path is /StatusNotifierWatcher (as Waybar's watcher.cpp uses),
	// independent of production so a production path mistake is caught here.
	trayWatcherPath dbus.ObjectPath = "/StatusNotifierWatcher"
	trayMenuPath    dbus.ObjectPath = "/Menu"
	trayDBusPath    dbus.ObjectPath = "/org/freedesktop/DBus"

	trayActionTalk  int32 = 1
	trayActionOpen  int32 = 4
	trayActionYolo  int32 = 5
	trayActionPause int32 = 6
	trayActionQuit  int32 = 7
)

// The test's independent view of the wire types. It deliberately shares neither the production
// SNI structs nor the menu model: a production type mistake cannot hide by being reused here.
type trayWirePixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type trayWireLayoutNode struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

type trayLiveWatcher struct {
	conn     *dbus.Conn
	regs     chan string
	overflow atomic.Bool
	stopOnce sync.Once
	stopErr  error
}

func TestLiveNiriTray(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireNiriOutputs(t)
	if len(env.Layout) != 1 {
		t.Fatalf("tray layout has %d outputs, want exactly one", len(env.Layout))
	}
	output := env.Layout[env.Focus]
	if output.Scale != 2 {
		t.Fatalf("tray output %s scale is %v, want exactly 2", env.Focus, output.Scale)
	}
	bus := uitest.RequirePrivateTrayBus(t)

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	screen := &wayland.Screen{}
	outs, err := screen.Outputs(ctx)
	if err != nil {
		t.Fatalf("read live outputs: %v", err)
	}
	if err := env.CheckOutputs(outs, []string{env.Focus}); err != nil {
		t.Fatal(err)
	}

	seed := core.DefaultSettings()
	seed.Agent = core.AgentCodex
	seed.Model = "tray-live-model"
	seed.Effort = "high"
	seed.Language = "en"
	seed.ContinueWithin = 7 * time.Minute
	seed.SpeakReplies = true

	ctl := fake.New()
	ctl.Speed = 0
	if err := ctl.UpdateSettings(seed); err != nil {
		t.Fatalf("seed fake settings: %v", err)
	}
	if got := ctl.Settings(); got != seed {
		t.Fatalf("seeded settings %+v, want %+v", got, seed)
	}

	watcher1 := newTrayLiveWatcher(t, bus)
	app := NewApp()
	run := startTrayLiveApp(t, app, ctl)
	service := watcher1.waitRegistration(t)

	client := bus.Client
	initialIcon := checkTraySNI(t, client, service)
	checkTrayMenu(t, client, service)

	waitTrayWindows(t, ctx, 0)
	hidden := trayStableCapture(t, ctx, screen, env, "tray-hidden")

	trayClick(t, client, service, trayActionOpen)
	waitTrayWindows(t, ctx, 1)
	open := trayStableCapture(t, ctx, screen, env, "tray-open")
	changed, err := uitest.DiffPixels(open.Image, hidden.Image, open.Image.Bounds(), 0)
	if err != nil {
		t.Fatalf("compare hidden and open frames: %v", err)
	}
	if changed == 0 {
		t.Fatal("Open mapped a window but the captured frame did not change")
	}

	if err := watcher1.stop(); err != nil {
		t.Fatalf("stop first watcher: %v", err)
	}
	watcher2 := newTrayLiveWatcher(t, bus)
	if again := watcher2.waitRegistration(t); again != service {
		t.Fatalf("item re-registered as %q after watcher replacement, want %q", again, service)
	}

	trayClick(t, client, service, trayActionYolo)
	wantYolo := seed
	wantYolo.Approvals = core.ApproveYolo
	waitTraySettings(t, ctl, wantYolo)
	waitTrayMenuProperty(t, client, service, trayActionYolo, "toggle-state", int32(1))
	initialMuted := trayCountColor(initialIcon, style.HUDMuted)
	waitTrayIcon(t, client, service, "yolo marker", func(pix []trayWirePixmap) bool {
		return !trayPixmapsEqual(pix, initialIcon) &&
			trayCountColor(pix, style.HUDMuted) > initialMuted
	})

	if state := ctl.Status().State; state != core.StateIdle {
		t.Fatalf("state before external settings change is %s, want idle", state)
	}
	external := ctl.Settings()
	external.Approvals = core.ApproveConsequential
	external.Model = "tray-external-model"
	if err := ctl.UpdateSettings(external); err != nil {
		t.Fatalf("make external settings change: %v", err)
	}
	waitTrayMenuProperty(t, client, service, trayActionYolo, "toggle-state", int32(0))
	waitTrayIcon(t, client, service, "external yolo rollback", func(pix []trayWirePixmap) bool {
		return trayPixmapsEqual(pix, initialIcon)
	})
	if got := ctl.Settings(); got != external {
		t.Fatalf("external settings changed to %+v, want %+v", got, external)
	}

	trayClick(t, client, service, trayActionTalk)
	waitTrayState(t, ctl, core.StateListening)
	waitTrayMenuProperty(t, client, service, trayActionTalk, "label", "Stop listening")
	accent, ok := style.Accent(core.StateListening)
	if !ok {
		t.Fatal("style has no listening accent")
	}
	waitTrayIcon(t, client, service, "listening accent", func(pix []trayWirePixmap) bool {
		return trayCountColor(pix, accent.Dot) > 0
	})

	trayClick(t, client, service, trayActionQuit)
	if err := run.wait(t); err != nil {
		t.Fatalf("App.Run after Quit: %v", err)
	}
	waitTrayNameGone(t, client, service)
}

// newTrayLiveWatcher exports the smallest watcher that can own the standard name. Registration
// is deliberately only a service string: no second transport or production watcher type is
// involved in the test.
func newTrayLiveWatcher(t *testing.T, bus *uitest.PrivateTrayBus) *trayLiveWatcher {
	t.Helper()
	conn := bus.Dial(t)
	w := &trayLiveWatcher{conn: conn, regs: make(chan string, 4)}
	if err := conn.Export(w, trayWatcherPath, trayWatcherInterface); err != nil {
		t.Fatalf("export test watcher: %v", err)
	}
	trayRequestName(t, conn, trayWatcherInterface)
	t.Cleanup(func() {
		if w.overflow.Load() {
			t.Errorf("test watcher registration buffer overflowed")
		}
		if err := w.stop(); err != nil {
			t.Errorf("stop test watcher: %v", err)
		}
	})
	return w
}

// RegisterStatusNotifierItem is the watcher method the item calls.
func (w *trayLiveWatcher) RegisterStatusNotifierItem(service string) *dbus.Error {
	select {
	case w.regs <- service:
	default:
		w.overflow.Store(true)
	}
	return nil
}

func (w *trayLiveWatcher) waitRegistration(t *testing.T) string {
	t.Helper()
	select {
	case service := <-w.regs:
		if w.overflow.Load() {
			t.Fatal("test watcher registration buffer overflowed")
		}
		prefix := fmt.Sprintf("org.kde.StatusNotifierItem-%d-", os.Getpid())
		if !strings.HasPrefix(service, prefix) {
			t.Fatalf("registered service %q, want unique item name with prefix %q", service, prefix)
		}
		return service
	case <-time.After(trayLiveWait):
		t.Fatal("timed out waiting for the item's watcher registration")
		return ""
	}
}

func (w *trayLiveWatcher) stop() error {
	w.stopOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), trayBusTimeout)
		releaseErr := w.conn.Object(trayDBusService, trayDBusPath).CallWithContext(ctx,
			trayDBusInterface+".ReleaseName", dbus.FlagNoAutoStart, trayWatcherInterface).Err
		cancel()
		w.stopErr = errors.Join(releaseErr, w.conn.Close())
	})
	return w.stopErr
}

func trayRequestName(t *testing.T, conn *dbus.Conn, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), trayBusTimeout)
	defer cancel()
	var reply uint32
	if err := conn.Object(trayDBusService, trayDBusPath).CallWithContext(ctx,
		trayDBusInterface+".RequestName", dbus.FlagNoAutoStart, name, uint32(dbus.NameFlagDoNotQueue)).Store(&reply); err != nil {
		t.Fatalf("request %s: %v", name, err)
	}
	if reply != uint32(dbus.RequestNameReplyPrimaryOwner) {
		t.Fatalf("request %s reply %d, want primary owner", name, reply)
	}
}

type trayLiveAppRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func startTrayLiveApp(t *testing.T, app *App, ctl core.Controller) *trayLiveAppRun {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r := &trayLiveAppRun{cancel: cancel, done: make(chan struct{})}
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		r.err = app.Run(ctx, ctl)
		close(r.done)
	}()
	t.Cleanup(func() {
		r.cancel()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Errorf("App.Run did not stop within 10s of cancellation")
		}
	})
	return r
}

func (r *trayLiveAppRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for App.Run after Quit")
		return nil
	}
}

func trayLiveCall(obj dbus.BusObject, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), trayBusTimeout)
	defer cancel()
	return obj.CallWithContext(ctx, method, dbus.FlagNoAutoStart, args...)
}

func trayClick(t *testing.T, conn *dbus.Conn, service string, id int32) {
	t.Helper()
	obj := conn.Object(service, trayMenuPath)
	call := trayLiveCall(obj, trayMenuInterface+".Event", id, "clicked", dbus.MakeVariant(""), uint32(0))
	if call.Err != nil {
		t.Fatalf("click menu item %d: %v", id, call.Err)
	}
}

func checkTraySNI(t *testing.T, conn *dbus.Conn, service string) []trayWirePixmap {
	t.Helper()
	obj := conn.Object(service, traySNIPath)
	call := trayLiveCall(obj, trayPropsInterface+".GetAll", traySNIInterface)
	if call.Err != nil {
		t.Fatalf("GetAll StatusNotifierItem: %v", call.Err)
	}
	var all map[string]dbus.Variant
	if err := call.Store(&all); err != nil {
		t.Fatalf("decode StatusNotifierItem properties: %v", err)
	}
	for name, want := range map[string]string{
		"Title":  "fazai",
		"Status": "Active",
	} {
		v, ok := all[name]
		if !ok {
			t.Fatalf("StatusNotifierItem property %s missing", name)
		}
		if got := v.Value(); got != want {
			t.Fatalf("StatusNotifierItem %s = %#v, want %q", name, got, want)
		}
	}
	menuValue, ok := all["Menu"]
	if !ok {
		t.Fatal("StatusNotifierItem property Menu missing")
	}
	var menuPath dbus.ObjectPath
	if err := menuValue.Store(&menuPath); err != nil {
		t.Fatalf("decode Menu property: %v", err)
	}
	if menuPath != trayMenuPath {
		t.Fatalf("StatusNotifierItem Menu = %q, want %q", menuPath, trayMenuPath)
	}
	icon, ok := all["IconPixmap"]
	if !ok {
		t.Fatal("StatusNotifierItem property IconPixmap missing")
	}
	var pixmaps []trayWirePixmap
	if err := icon.Store(&pixmaps); err != nil {
		t.Fatalf("decode IconPixmap: %v", err)
	}
	validateTrayPixmaps(t, pixmaps)
	if trayCountColor(pixmaps, style.HUDFocus) == 0 {
		t.Fatal("idle IconPixmap has no HUDFocus pixel")
	}
	return pixmaps
}

func checkTrayMenu(t *testing.T, conn *dbus.Conn, service string) {
	t.Helper()
	obj := conn.Object(service, trayMenuPath)
	call := trayLiveCall(obj, trayMenuInterface+".GetLayout", int32(0), int32(-1), []string{})
	if call.Err != nil {
		t.Fatalf("GetLayout: %v", call.Err)
	}
	var revision uint32
	var root trayWireLayoutNode
	if err := call.Store(&revision, &root); err != nil {
		t.Fatalf("decode GetLayout: %v", err)
	}
	if revision != 1 || root.ID != 0 {
		t.Fatalf("initial layout revision %d root id %d, want revision 1 root 0", revision, root.ID)
	}
	wantLabels := []string{
		"Talk",
		"Type a request",
		"New conversation",
		"Open fazai",
		"Yolo mode",
		"Pause",
		"Quit",
	}
	if len(root.Children) != len(wantLabels) {
		t.Fatalf("root has %d menu children, want %d", len(root.Children), len(wantLabels))
	}
	for i, childValue := range root.Children {
		child := decodeTrayLayoutNode(t, childValue)
		if int64(child.ID) != int64(i+1) {
			t.Fatalf("menu child %d id %d, want %d", i, child.ID, i+1)
		}
		requireTrayMenuProp(t, child.Properties, "label", wantLabels[i])
		switch child.ID {
		case trayActionYolo:
			requireTrayMenuProp(t, child.Properties, "toggle-type", "checkmark")
			requireTrayMenuProp(t, child.Properties, "toggle-state", int32(0))
		case trayActionPause:
			requireTrayMenuProp(t, child.Properties, "enabled", false)
		}
	}
}

func decodeTrayLayoutNode(t *testing.T, value dbus.Variant) trayWireLayoutNode {
	t.Helper()
	var node trayWireLayoutNode
	if err := dbus.Store([]any{value.Value()}, &node); err != nil {
		t.Fatalf("decode layout node: %v", err)
	}
	return node
}

func requireTrayMenuProp(t *testing.T, props map[string]dbus.Variant, name string, want any) {
	t.Helper()
	v, ok := props[name]
	if !ok {
		t.Fatalf("menu property %s missing from %v", name, props)
	}
	if got := v.Value(); !reflect.DeepEqual(got, want) {
		t.Fatalf("menu property %s = %#v, want %#v", name, got, want)
	}
}

func trayMenuProperty(t *testing.T, conn *dbus.Conn, service string, id int32, name string) dbus.Variant {
	t.Helper()
	obj := conn.Object(service, trayMenuPath)
	call := trayLiveCall(obj, trayMenuInterface+".GetProperty", id, name)
	if call.Err != nil {
		t.Fatalf("GetProperty(%d, %s): %v", id, name, call.Err)
	}
	var value dbus.Variant
	if err := call.Store(&value); err != nil {
		t.Fatalf("decode GetProperty(%d, %s): %v", id, name, err)
	}
	return value
}

func waitTrayMenuProperty(t *testing.T, conn *dbus.Conn, service string, id int32, name string, want any) {
	t.Helper()
	deadline := time.Now().Add(trayLiveWait)
	var last any
	for {
		last = trayMenuProperty(t, conn, service, id, name).Value()
		if reflect.DeepEqual(last, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("menu item %d %s stayed %#v, want %#v", id, name, last, want)
		}
		time.Sleep(trayLivePoll)
	}
}

func trayIconPixmaps(t *testing.T, conn *dbus.Conn, service string) []trayWirePixmap {
	t.Helper()
	obj := conn.Object(service, traySNIPath)
	call := trayLiveCall(obj, trayPropsInterface+".Get", traySNIInterface, "IconPixmap")
	if call.Err != nil {
		t.Fatalf("get IconPixmap: %v", call.Err)
	}
	var value dbus.Variant
	if err := call.Store(&value); err != nil {
		t.Fatalf("decode IconPixmap property: %v", err)
	}
	var pixmaps []trayWirePixmap
	if err := value.Store(&pixmaps); err != nil {
		t.Fatalf("decode IconPixmap payload: %v", err)
	}
	validateTrayPixmaps(t, pixmaps)
	return pixmaps
}

func waitTrayIcon(t *testing.T, conn *dbus.Conn, service, what string, ready func([]trayWirePixmap) bool) []trayWirePixmap {
	t.Helper()
	deadline := time.Now().Add(trayLiveWait)
	for {
		pixmaps := trayIconPixmaps(t, conn, service)
		if ready(pixmaps) {
			return pixmaps
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s in IconPixmap", what)
		}
		time.Sleep(trayLivePoll)
	}
}

func validateTrayPixmaps(t *testing.T, pixmaps []trayWirePixmap) {
	t.Helper()
	wantSizes := []int32{16, 22, 32, 44, 64}
	if len(pixmaps) != len(wantSizes) {
		t.Fatalf("IconPixmap has %d entries, want sizes %v", len(pixmaps), wantSizes)
	}
	for i, p := range pixmaps {
		if p.Width != wantSizes[i] || p.Height != wantSizes[i] {
			t.Fatalf("IconPixmap[%d] is %dx%d, want %dx%d", i, p.Width, p.Height, wantSizes[i], wantSizes[i])
		}
		if want := int(p.Width) * int(p.Height) * 4; len(p.Data) != want {
			t.Fatalf("IconPixmap[%d] has %d bytes, want %d", i, len(p.Data), want)
		}
		w, h := int(p.Width), int(p.Height)
		for _, off := range []int{0, (w - 1) * 4, (h - 1) * w * 4, ((h-1)*w + w - 1) * 4} {
			if p.Data[off] != 0 {
				t.Fatalf("IconPixmap[%d] corner pixel at byte %d has alpha %d, want transparent", i, off, p.Data[off])
			}
		}
	}
}

// trayCountColor counts exact ARGB pixels of color in the largest pixmap.
func trayCountColor(pixmaps []trayWirePixmap, color style.RGB) int {
	if len(pixmaps) == 0 {
		return 0
	}
	data := pixmaps[len(pixmaps)-1].Data
	n := 0
	for off := 0; off+3 < len(data); off += 4 {
		if data[off] == 0xff && data[off+1] == color.R && data[off+2] == color.G && data[off+3] == color.B {
			n++
		}
	}
	return n
}

func trayPixmapsEqual(a, b []trayWirePixmap) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Width != b[i].Width || a[i].Height != b[i].Height || !bytes.Equal(a[i].Data, b[i].Data) {
			return false
		}
	}
	return true
}

func waitTraySettings(t *testing.T, ctl *fake.Controller, want core.Settings) {
	t.Helper()
	deadline := time.Now().Add(trayLiveWait)
	for {
		got := ctl.Settings()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("controller settings %+v, want %+v", got, want)
		}
		time.Sleep(trayLivePoll)
	}
}

func waitTrayState(t *testing.T, ctl *fake.Controller, want core.State) {
	t.Helper()
	deadline := time.Now().Add(trayLiveWait)
	for {
		got := ctl.Status().State
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("controller state %s, want %s", got, want)
		}
		time.Sleep(trayLivePoll)
	}
}

func trayFazaiWindows(ctx context.Context) ([]winInfo, []byte, error) {
	windows, raw, err := winNiri{}.windows(ctx)
	if err != nil {
		return nil, raw, err
	}
	var mine []winInfo
	for _, window := range windows {
		if window.pid == os.Getpid() && window.title == "fazai" {
			mine = append(mine, window)
		}
	}
	return mine, raw, nil
}

func waitTrayWindows(t *testing.T, ctx context.Context, want int) []winInfo {
	t.Helper()
	deadline := time.Now().Add(trayLiveWait)
	var last []winInfo
	var raw []byte
	var lastErr error
	for {
		last, raw, lastErr = trayFazaiWindows(ctx)
		if lastErr == nil && len(last) == want {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("niri reports %d fazai windows %v, want %d (err %v; windows: %s)",
				len(last), last, want, lastErr, winClip(raw))
		}
		time.Sleep(trayLivePoll)
	}
}

func trayStableCapture(t *testing.T, ctx context.Context, screen *wayland.Screen, env uitest.OutputEnv, scene string) desktop.Capture {
	t.Helper()
	var previous desktop.Capture
	deadline := time.Now().Add(trayCaptureWait)
	for {
		capture, err := screen.Capture(ctx, env.Focus)
		if err != nil {
			t.Fatalf("capture %s: %v", scene, err)
		}
		if err := uitest.CheckFullSize(capture); err != nil {
			t.Fatalf("capture %s: %v", scene, err)
		}
		if previous.Image != nil {
			diff, err := uitest.DiffPixels(capture.Image, previous.Image, capture.Image.Bounds(), 0)
			if err != nil {
				t.Fatalf("compare %s frames: %v", scene, err)
			}
			if diff == 0 {
				if err := uitest.WriteCapture(env.Dir, scene, capture); err != nil {
					t.Fatalf("write capture %s: %v", scene, err)
				}
				return capture
			}
		}
		previous = capture
		if time.Now().After(deadline) {
			t.Fatalf("capture %s did not settle", scene)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("capture %s: %v", scene, ctx.Err())
		case <-time.After(traySettleWait):
		}
	}
}

func waitTrayNameGone(t *testing.T, conn *dbus.Conn, service string) {
	t.Helper()
	deadline := time.Now().Add(trayLiveWait)
	for {
		obj := conn.Object(trayDBusService, trayDBusPath)
		call := trayLiveCall(obj, trayDBusInterface+".NameHasOwner", service)
		if call.Err != nil {
			t.Fatalf("NameHasOwner(%s): %v", service, call.Err)
		}
		var owned bool
		if err := call.Store(&owned); err != nil {
			t.Fatalf("decode NameHasOwner: %v", err)
		}
		if !owned {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s still has a bus owner after Quit", service)
		}
		time.Sleep(trayLivePoll)
	}
}
