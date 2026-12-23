//go:build linux

package tray

import (
	"context"
	"encoding/xml"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const trayLiveTimeout = 2 * time.Second

// privateTrayBus is the shared live-tray guard for menu and SNI tests. Do not mark bus
// tests parallel; the centralized helper validates the private bus before any service export.
func privateTrayBus(t *testing.T) *dbus.Conn {
	t.Helper()
	return uitest.RequirePrivateTrayBus(t).Client
}

func TestLiveTrayMenuIntrospectionAndProperties(t *testing.T) {
	conn := privateTrayBus(t)
	if _, err := exportMenu(conn, Snapshot{State: core.StateIdle}, nil); err == nil {
		t.Fatal("exportMenu accepted a nil action callback")
	}
	if _, err := exportMenu(conn, Snapshot{State: core.StateIdle}, func(Action) {}); err != nil {
		t.Fatalf("exportMenu: %v", err)
	}
	obj := trayMenuObject(conn)

	var text string
	if err := trayCall(obj, "org.freedesktop.DBus.Introspectable.Introspect").Store(&text); err != nil {
		t.Fatalf("Introspect: %v", err)
	}
	var node introspect.Node
	if err := xml.Unmarshal([]byte(text), &node); err != nil {
		t.Fatalf("parse introspection: %v", err)
	}
	iface := introspectionInterface(t, &node, menuInterface)
	assertIntrospectionMethods(t, iface)
	assertIntrospectionSignals(t, iface)
	assertIntrospectionProperties(t, iface)

	var props map[string]dbus.Variant
	if err := trayCall(obj, "org.freedesktop.DBus.Properties.GetAll", menuInterface).Store(&props); err != nil {
		t.Fatalf("Properties.GetAll: %v", err)
	}
	assertVariantValue(t, props, "Version", uint32(3))
	assertVariantValue(t, props, "TextDirection", "ltr")
	assertVariantValue(t, props, "Status", "normal")
	assertVariantValue(t, props, "IconThemePath", []string{})

	err := trayCall(obj, "org.freedesktop.DBus.Properties.Set", menuInterface, "Status", dbus.MakeVariant("broken")).Err
	if err == nil {
		t.Fatal("read-only Status property accepted Set")
	}
}

func TestLiveTrayMenuLayoutAndPropertyFilters(t *testing.T) {
	conn := privateTrayBus(t)
	if _, err := exportMenu(conn, Snapshot{State: core.StateIdle, Yolo: true}, func(Action) {}); err != nil {
		t.Fatalf("exportMenu: %v", err)
	}
	obj := trayMenuObject(conn)

	rev, root := callMenuLayout(t, obj, 0, -1, nil)
	if rev != 1 {
		t.Fatalf("initial revision = %d, want 1", rev)
	}
	if root.ID != 0 {
		t.Fatalf("root id = %d, want 0", root.ID)
	}
	assertVariantValue(t, root.Properties, "children-display", "submenu")
	if len(root.Children) != 7 {
		t.Fatalf("root child count = %d, want 7", len(root.Children))
	}
	for i, childVariant := range root.Children {
		child := decodeMenuLayoutNode(t, childVariant)
		wantID := int32(i + 1)
		if child.ID != wantID {
			t.Fatalf("child %d id = %d, want %d", i, child.ID, wantID)
		}
		if len(child.Children) != 0 {
			t.Fatalf("leaf id %d has %d children", child.ID, len(child.Children))
		}
	}
	first := decodeMenuLayoutNode(t, root.Children[0])
	assertVariantValue(t, first.Properties, "label", "Talk")
	if _, ok := first.Properties["enabled"]; ok {
		t.Fatalf("enabled item carries non-canonical enabled default: %#v", first.Properties)
	}
	yolo := decodeMenuLayoutNode(t, root.Children[4])
	assertVariantValue(t, yolo.Properties, "toggle-type", "checkmark")
	assertVariantValue(t, yolo.Properties, "toggle-state", int32(1))
	pause := decodeMenuLayoutNode(t, root.Children[5])
	assertVariantValue(t, pause.Properties, "enabled", false)

	_, filtered := callMenuLayout(t, obj, 0, -1, []string{"label"})
	if len(filtered.Properties) != 0 {
		t.Fatalf("filtered root props = %#v, want none", filtered.Properties)
	}
	filteredFirst := decodeMenuLayoutNode(t, filtered.Children[0])
	if len(filteredFirst.Properties) != 1 || filteredFirst.Properties["label"].Value() != "Talk" {
		t.Fatalf("filtered child props = %#v, want only label Talk", filteredFirst.Properties)
	}
	_, shallow := callMenuLayout(t, obj, 0, 0, nil)
	if len(shallow.Children) != 0 {
		t.Fatalf("depth 0 returned %d children, want none", len(shallow.Children))
	}
	_, leaf := callMenuLayout(t, obj, int32(ToggleYolo), -1, nil)
	if leaf.ID != int32(ToggleYolo) || len(leaf.Children) != 0 {
		t.Fatalf("leaf layout = %#v, want id 5 with no children", leaf)
	}
	if call := trayCall(obj, menuInterface+".GetLayout", int32(99), int32(-1), []string{}); call.Err == nil {
		t.Fatal("GetLayout accepted an unknown parent id")
	}
	if call := trayCall(obj, menuInterface+".GetLayout", int32(0), int32(-2), []string{}); call.Err == nil {
		t.Fatal("GetLayout accepted recursionDepth -2")
	}
}

func TestLiveTrayMenuGroupPropertiesAndErrors(t *testing.T) {
	conn := privateTrayBus(t)
	if _, err := exportMenu(conn, Snapshot{State: core.StateIdle}, func(Action) {}); err != nil {
		t.Fatalf("exportMenu: %v", err)
	}
	obj := trayMenuObject(conn)

	rows := callMenuGroupProperties(t, obj, nil, []string{"label"})
	if len(rows) != 8 {
		t.Fatalf("empty id query returned %d rows, want root plus seven items", len(rows))
	}
	for i, row := range rows {
		if row.ID != int32(i) {
			t.Fatalf("row %d id = %d, want %d", i, row.ID, i)
		}
		if row.ID == 0 && len(row.Properties) != 0 {
			t.Fatalf("filtered root props = %#v, want none", row.Properties)
		}
		if row.ID != 0 && len(row.Properties) != 1 {
			t.Fatalf("filtered item %d props = %#v, want only label", row.ID, row.Properties)
		}
	}

	explicit := callMenuGroupProperties(t, obj, []int32{int32(Quit), 0, 99}, nil)
	if len(explicit) != 2 || explicit[0].ID != int32(Quit) || explicit[1].ID != 0 {
		t.Fatalf("explicit group rows = %#v, want Quit then root with unknown id skipped", explicit)
	}

	value := callMenuProperty(t, obj, int32(ToggleYolo), "toggle-state")
	if value.Value() != int32(0) {
		t.Fatalf("toggle-state = %#v, want int32(0)", value.Value())
	}
	defaults := []struct {
		name string
		want any
	}{
		{name: "type", want: "standard"},
		{name: "enabled", want: true},
		{name: "visible", want: true},
		{name: "icon-name", want: ""},
		{name: "icon-data", want: []byte{}},
		{name: "shortcut", want: [][]string{}},
		{name: "toggle-type", want: ""},
		{name: "toggle-state", want: int32(-1)},
		{name: "children-display", want: ""},
	}
	for _, tt := range defaults {
		if got := callMenuProperty(t, obj, int32(Talk), tt.name).Value(); !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("default %s = %#v, want %#v", tt.name, got, tt.want)
		}
	}
	if got := callMenuProperty(t, obj, 0, "children-display").Value(); got != "submenu" {
		t.Fatalf("root children-display = %#v, want submenu", got)
	}
	assertDBusInvalidArgs(t, trayCall(obj, menuInterface+".GetProperty", int32(99), "label").Err)
	assertDBusInvalidArgs(t, trayCall(obj, menuInterface+".GetProperty", int32(Talk), "missing").Err)
}

func TestLiveTrayMenuEvents(t *testing.T) {
	conn := privateTrayBus(t)
	actions := make(chan Action, 8)
	menu, err := exportMenu(conn, Snapshot{State: core.StateIdle}, func(action Action) {
		actions <- action
	})
	if err != nil {
		t.Fatalf("exportMenu: %v", err)
	}
	obj := trayMenuObject(conn)

	callMenuEvent(t, obj, int32(Talk), "clicked")
	assertMenuAction(t, actions, Talk)
	callMenuEvent(t, obj, int32(TypeRequest), "hovered")
	callMenuEvent(t, obj, int32(PauseResume), "clicked")
	assertNoMenuAction(t, actions)
	assertDBusInvalidArgs(t, trayCall(obj, menuInterface+".Event", int32(99), "clicked", dbus.MakeVariant(""), uint32(1)).Err)

	if err := menu.update(Snapshot{State: core.StateThinking}); err != nil {
		t.Fatalf("update thinking: %v", err)
	}
	events := []menuEvent{
		{ID: int32(NewConversation), EventID: "clicked", Data: dbus.MakeVariant(""), Timestamp: 2},
		{ID: int32(PauseResume), EventID: "clicked", Data: dbus.MakeVariant(""), Timestamp: 3},
		{ID: int32(TypeRequest), EventID: "clicked", Data: dbus.MakeVariant(""), Timestamp: 4},
		{ID: 99, EventID: "clicked", Data: dbus.MakeVariant(""), Timestamp: 5},
	}
	var idErrors []int32
	if err := trayCall(obj, menuInterface+".EventGroup", events).Store(&idErrors); err != nil {
		t.Fatalf("EventGroup: %v", err)
	}
	if !reflect.DeepEqual(idErrors, []int32{99}) {
		t.Fatalf("EventGroup idErrors = %#v, want [99]", idErrors)
	}
	assertMenuAction(t, actions, NewConversation)
	assertMenuAction(t, actions, PauseResume)
	assertNoMenuAction(t, actions)
}

func TestLiveTrayMenuAboutToShow(t *testing.T) {
	conn := privateTrayBus(t)
	if _, err := exportMenu(conn, Snapshot{State: core.StateIdle}, func(Action) {}); err != nil {
		t.Fatalf("exportMenu: %v", err)
	}
	obj := trayMenuObject(conn)

	for _, id := range []int32{0, int32(Talk)} {
		var needUpdate bool
		if err := trayCall(obj, menuInterface+".AboutToShow", id).Store(&needUpdate); err != nil {
			t.Fatalf("AboutToShow(%d): %v", id, err)
		}
		if needUpdate {
			t.Fatalf("AboutToShow(%d) requested an update for an immutable current menu", id)
		}
	}
	assertDBusInvalidArgs(t, trayCall(obj, menuInterface+".AboutToShow", int32(99)).Err)

	var updatesNeeded, idErrors []int32
	err := trayCall(obj, menuInterface+".AboutToShowGroup", []int32{0, int32(Talk), 99}).Store(&updatesNeeded, &idErrors)
	if err != nil {
		t.Fatalf("AboutToShowGroup: %v", err)
	}
	if len(updatesNeeded) != 0 || !reflect.DeepEqual(idErrors, []int32{99}) {
		t.Fatalf("AboutToShowGroup = updates %#v errors %#v, want no updates and [99]", updatesNeeded, idErrors)
	}
}

func TestLiveTrayMenuUpdateSignals(t *testing.T) {
	conn := privateTrayBus(t)
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(menuInterface), dbus.WithMatchObjectPath(menuPath)); err != nil {
		t.Fatalf("AddMatchSignal: %v", err)
	}
	menu, err := exportMenu(conn, Snapshot{State: core.StateIdle}, func(Action) {})
	if err != nil {
		t.Fatalf("exportMenu: %v", err)
	}

	if err := menu.update(Snapshot{State: core.StateIdle}); err != nil {
		t.Fatalf("repeat update: %v", err)
	}
	if err := menu.update(Snapshot{State: core.StateIdle, Yolo: true}); err != nil {
		t.Fatalf("yolo update: %v", err)
	}
	sig := receiveMenuSignal(t, signals)
	if sig.Name != menuInterface+".ItemsPropertiesUpdated" {
		t.Fatalf("signal = %q, want ItemsPropertiesUpdated", sig.Name)
	}
	if len(sig.Body) != 2 {
		t.Fatalf("ItemsPropertiesUpdated body len = %d, want 2", len(sig.Body))
	}
	var updated []menuPropsRow
	var removed []menuRemovedRow
	if err := dbus.Store([]any{sig.Body[0]}, &updated); err != nil {
		t.Fatalf("decode updated rows: %v", err)
	}
	if err := dbus.Store([]any{sig.Body[1]}, &removed); err != nil {
		t.Fatalf("decode removed rows: %v", err)
	}
	wantUpdated := []menuPropsRow{
		{ID: int32(ToggleYolo), Properties: map[string]dbus.Variant{"toggle-state": dbus.MakeVariant(int32(1))}},
	}
	if !reflect.DeepEqual(updated, wantUpdated) || len(removed) != 0 {
		t.Fatalf("toggle signal updated=%#v removed=%#v, want only toggle-state on", updated, removed)
	}
	assertNoMenuSignal(t, signals)

	if err := menu.update(Snapshot{State: core.StateThinking, Yolo: true}); err != nil {
		t.Fatalf("thinking update: %v", err)
	}
	sig = receiveMenuSignal(t, signals)
	if sig.Name != menuInterface+".ItemsPropertiesUpdated" {
		t.Fatalf("state-change signal = %q, want ItemsPropertiesUpdated", sig.Name)
	}
	if err := dbus.Store([]any{sig.Body[0]}, &updated); err != nil {
		t.Fatalf("decode state updated rows: %v", err)
	}
	if err := dbus.Store([]any{sig.Body[1]}, &removed); err != nil {
		t.Fatalf("decode state removed rows: %v", err)
	}
	wantUpdated = []menuPropsRow{
		{ID: int32(Talk), Properties: map[string]dbus.Variant{"enabled": dbus.MakeVariant(false)}},
		{ID: int32(TypeRequest), Properties: map[string]dbus.Variant{"enabled": dbus.MakeVariant(false)}},
	}
	wantRemoved := []menuRemovedRow{{ID: int32(PauseResume), Names: []string{"enabled"}}}
	if !reflect.DeepEqual(updated, wantUpdated) || !reflect.DeepEqual(removed, wantRemoved) {
		t.Fatalf("state signal updated=%#v removed=%#v, want %#v and %#v", updated, removed, wantUpdated, wantRemoved)
	}

	rev, _ := callMenuLayout(t, trayMenuObject(conn), 0, 0, nil)
	if rev != 1 {
		t.Fatalf("layout revision after property-only updates = %d, want unchanged initial revision 1", rev)
	}
	if err := menu.update(Snapshot{State: core.StateThinking, Yolo: true}); err != nil {
		t.Fatalf("repeat thinking update: %v", err)
	}
	assertNoMenuSignal(t, signals)
}

func TestLiveTrayMenuLayoutUpdateSignal(t *testing.T) {
	conn := privateTrayBus(t)
	signals := make(chan *dbus.Signal, 4)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(menuInterface), dbus.WithMatchObjectPath(menuPath)); err != nil {
		t.Fatalf("AddMatchSignal: %v", err)
	}
	menu, err := exportMenu(conn, Snapshot{State: core.StateIdle}, func(Action) {})
	if err != nil {
		t.Fatalf("exportMenu: %v", err)
	}

	reordered := mustMenuEntries(t, []Item{
		{Action: TypeRequest, Label: "Type a request", Enabled: true},
		{Action: Talk, Label: "Talk", Enabled: true},
	})
	if err := menu.updateEntries(reordered); err != nil {
		t.Fatalf("updateEntries: %v", err)
	}
	sig := receiveMenuSignal(t, signals)
	if sig.Name != menuInterface+".LayoutUpdated" {
		t.Fatalf("signal = %q, want LayoutUpdated", sig.Name)
	}
	if len(sig.Body) != 2 || sig.Body[0] != uint32(2) || sig.Body[1] != int32(0) {
		t.Fatalf("LayoutUpdated body = %#v, want revision 2 parent 0", sig.Body)
	}
	_, root := callMenuLayout(t, trayMenuObject(conn), 0, -1, nil)
	if len(root.Children) != 2 {
		t.Fatalf("layout child count = %d, want 2", len(root.Children))
	}
	first := decodeMenuLayoutNode(t, root.Children[0])
	if first.ID != int32(TypeRequest) {
		t.Fatalf("first reordered child id = %d, want TypeRequest", first.ID)
	}
	assertNoMenuSignal(t, signals)
}

func trayMenuObject(conn *dbus.Conn) dbus.BusObject {
	return conn.Object(conn.Names()[0], menuPath)
}

// trayCall bounds every live-bus method call so a broken export cannot hang the test binary.
func trayCall(obj dbus.BusObject, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), trayLiveTimeout)
	defer cancel()
	return obj.CallWithContext(ctx, method, 0, args...)
}

func introspectionInterface(t *testing.T, node *introspect.Node, name string) introspect.Interface {
	t.Helper()
	for _, iface := range node.Interfaces {
		if iface.Name == name {
			return iface
		}
	}
	t.Fatalf("introspection lacks interface %q: %#v", name, node.Interfaces)
	return introspect.Interface{}
}

func assertIntrospectionMethods(t *testing.T, iface introspect.Interface) {
	t.Helper()
	want := map[string][2]string{
		"GetLayout":          {"i,i,as", "u,(ia{sv}av)"},
		"GetGroupProperties": {"ai,as", "a(ia{sv})"},
		"GetProperty":        {"i,s", "v"},
		"Event":              {"i,s,v,u", ""},
		"EventGroup":         {"a(isvu)", "ai"},
		"AboutToShow":        {"i", "b"},
		"AboutToShowGroup":   {"ai", "ai,ai"},
	}
	if len(iface.Methods) != len(want) {
		t.Fatalf("introspection methods = %#v, want %d methods", iface.Methods, len(want))
	}
	for _, method := range iface.Methods {
		wantSig, ok := want[method.Name]
		if !ok {
			t.Fatalf("unexpected introspection method %q", method.Name)
		}
		if got := introspectionArgs(method.Args, "in"); got != wantSig[0] {
			t.Fatalf("%s input args = %q, want %q", method.Name, got, wantSig[0])
		}
		if got := introspectionArgs(method.Args, "out"); got != wantSig[1] {
			t.Fatalf("%s output args = %q, want %q", method.Name, got, wantSig[1])
		}
	}
}

func assertIntrospectionSignals(t *testing.T, iface introspect.Interface) {
	t.Helper()
	want := map[string]string{
		"ItemsPropertiesUpdated":  "a(ia{sv}),a(ias)",
		"LayoutUpdated":           "u,i",
		"ItemActivationRequested": "i,u",
	}
	if len(iface.Signals) != len(want) {
		t.Fatalf("introspection signals = %#v, want %d signals", iface.Signals, len(want))
	}
	for _, signal := range iface.Signals {
		sig, ok := want[signal.Name]
		if !ok {
			t.Fatalf("unexpected introspection signal %q", signal.Name)
		}
		if got := introspectionArgs(signal.Args, "out"); got != sig {
			t.Fatalf("signal %s args = %q, want %q", signal.Name, got, sig)
		}
	}
}

func assertIntrospectionProperties(t *testing.T, iface introspect.Interface) {
	t.Helper()
	want := map[string]string{
		"Version":       "u",
		"TextDirection": "s",
		"Status":        "s",
		"IconThemePath": "as",
	}
	if len(iface.Properties) != len(want) {
		t.Fatalf("introspection properties = %#v, want %d properties", iface.Properties, len(want))
	}
	for _, prop := range iface.Properties {
		sig, ok := want[prop.Name]
		if !ok {
			t.Fatalf("unexpected introspection property %q", prop.Name)
		}
		if prop.Type != sig || prop.Access != "read" {
			t.Fatalf("property %s = type %q access %q, want type %q read", prop.Name, prop.Type, prop.Access, sig)
		}
	}
}

func introspectionArgs(args []introspect.Arg, direction string) string {
	var out []string
	for _, arg := range args {
		if arg.Direction == direction {
			out = append(out, arg.Type)
		}
	}
	return strings.Join(out, ",")
}

func assertVariantValue(t *testing.T, props map[string]dbus.Variant, name string, want any) {
	t.Helper()
	value, ok := props[name]
	if !ok {
		t.Fatalf("property %q missing from %#v", name, props)
	}
	if !reflect.DeepEqual(value.Value(), want) {
		t.Fatalf("property %q = %#v, want %#v", name, value.Value(), want)
	}
}

func callMenuLayout(t *testing.T, obj dbus.BusObject, parent, depth int32, names []string) (uint32, menuLayoutNode) {
	t.Helper()
	var rev uint32
	var layout menuLayoutNode
	if names == nil {
		names = []string{}
	}
	if err := trayCall(obj, menuInterface+".GetLayout", parent, depth, names).Store(&rev, &layout); err != nil {
		t.Fatalf("GetLayout(%d,%d,%q): %v", parent, depth, names, err)
	}
	return rev, layout
}

func decodeMenuLayoutNode(t *testing.T, value dbus.Variant) menuLayoutNode {
	t.Helper()
	var node menuLayoutNode
	if err := dbus.Store([]any{value.Value()}, &node); err != nil {
		t.Fatalf("decode layout child: %v", err)
	}
	return node
}

func callMenuGroupProperties(t *testing.T, obj dbus.BusObject, ids []int32, names []string) []menuPropsRow {
	t.Helper()
	if ids == nil {
		ids = []int32{}
	}
	if names == nil {
		names = []string{}
	}
	var rows []menuPropsRow
	if err := trayCall(obj, menuInterface+".GetGroupProperties", ids, names).Store(&rows); err != nil {
		t.Fatalf("GetGroupProperties(%v,%q): %v", ids, names, err)
	}
	return rows
}

func callMenuProperty(t *testing.T, obj dbus.BusObject, id int32, name string) dbus.Variant {
	t.Helper()
	var value dbus.Variant
	if err := trayCall(obj, menuInterface+".GetProperty", id, name).Store(&value); err != nil {
		t.Fatalf("GetProperty(%d,%q): %v", id, name, err)
	}
	return value
}

func callMenuEvent(t *testing.T, obj dbus.BusObject, id int32, eventID string) {
	t.Helper()
	if err := trayCall(obj, menuInterface+".Event", id, eventID, dbus.MakeVariant(""), uint32(1)).Err; err != nil {
		t.Fatalf("Event(%d,%q): %v", id, eventID, err)
	}
}

func assertDBusInvalidArgs(t *testing.T, err error) {
	t.Helper()
	var dbusErr dbus.Error
	if err == nil {
		t.Fatal("call succeeded, want InvalidArgs")
	}
	if errors.As(err, &dbusErr) && dbusErr.Name == "org.freedesktop.DBus.Error.InvalidArgs" {
		return
	}
	t.Fatalf("call error = %#v, want InvalidArgs", err)
}

func assertMenuAction(t *testing.T, actions <-chan Action, want Action) {
	t.Helper()
	select {
	case got, ok := <-actions:
		if !ok {
			t.Fatal("action channel closed")
		}
		if got != want {
			t.Fatalf("action = %v, want %v", got, want)
		}
	case <-time.After(trayLiveTimeout):
		t.Fatalf("timed out waiting for action %v", want)
	}
}

func assertNoMenuAction(t *testing.T, actions <-chan Action) {
	t.Helper()
	select {
	case got, ok := <-actions:
		if !ok {
			t.Fatal("action channel closed")
		}
		t.Fatalf("unexpected action %v", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func receiveMenuSignal(t *testing.T, signals <-chan *dbus.Signal) *dbus.Signal {
	t.Helper()
	select {
	case sig, ok := <-signals:
		if !ok {
			t.Fatal("signal channel closed")
		}
		return sig
	case <-time.After(trayLiveTimeout):
		t.Fatal("timed out waiting for menu signal")
	}
	return nil
}

func assertNoMenuSignal(t *testing.T, signals <-chan *dbus.Signal) {
	t.Helper()
	select {
	case sig, ok := <-signals:
		if !ok {
			t.Fatal("signal channel closed")
		}
		t.Fatalf("unexpected menu signal %s body %#v", sig.Name, sig.Body)
	case <-time.After(50 * time.Millisecond):
	}
}
