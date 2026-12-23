//go:build linux

package tray

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/nathabonfim59/fazai/internal/core"
)

func TestMenuWireSignatures(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "layout node", got: dbus.SignatureOf(menuLayoutNode{}).String(), want: "(ia{sv}av)"},
		{name: "properties rows", got: dbus.SignatureOf([]menuPropsRow{}).String(), want: "a(ia{sv})"},
		{name: "removed rows", got: dbus.SignatureOf([]menuRemovedRow{}).String(), want: "a(ias)"},
		{name: "events", got: dbus.SignatureOf([]menuEvent{}).String(), want: "a(isvu)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("signature = %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestMenuEntriesRejectUnknownActions(t *testing.T) {
	for _, action := range []Action{0, -1, 8, 99} {
		t.Run(strconv.Itoa(int(action)), func(t *testing.T) {
			if _, err := menuEntries([]Item{{Action: action, Label: "bad", Enabled: true}}); err == nil {
				t.Fatalf("menuEntries accepted action %d", action)
			}
		})
	}
}

func TestMenuEntriesRejectDuplicateActions(t *testing.T) {
	items := []Item{
		{Action: Talk, Label: "Talk", Enabled: true},
		{Action: Talk, Label: "Talk again", Enabled: true},
	}
	if _, err := menuEntries(items); err == nil {
		t.Fatal("menuEntries accepted a duplicate action")
	}
}

func TestMenuItemPropertiesUseCanonicalDefaults(t *testing.T) {
	entries := mustMenuEntries(t, []Item{
		{Action: Talk, Label: "Talk", Enabled: true},
		{Action: PauseResume, Label: "Pause", Enabled: false},
		{Action: ToggleYolo, Label: "Yolo mode", Enabled: true},
	})

	talk := entryFor(t, entries, Talk).props
	wantTalk := map[string]dbus.Variant{
		"label": dbus.MakeVariant("Talk"),
	}
	if !reflect.DeepEqual(talk, wantTalk) {
		t.Fatalf("enabled item props = %#v, want %#v", talk, wantTalk)
	}

	pause := entryFor(t, entries, PauseResume).props
	wantPause := map[string]dbus.Variant{
		"label":   dbus.MakeVariant("Pause"),
		"enabled": dbus.MakeVariant(false),
	}
	if !reflect.DeepEqual(pause, wantPause) {
		t.Fatalf("disabled item props = %#v, want %#v", pause, wantPause)
	}

	yolo := entryFor(t, entries, ToggleYolo).props
	wantYolo := map[string]dbus.Variant{
		"label":        dbus.MakeVariant("Yolo mode"),
		"toggle-type":  dbus.MakeVariant("checkmark"),
		"toggle-state": dbus.MakeVariant(int32(0)),
	}
	if !reflect.DeepEqual(yolo, wantYolo) {
		t.Fatalf("unchecked toggle props = %#v, want %#v", yolo, wantYolo)
	}

	checked := menuItemProps(Item{Action: ToggleYolo, Label: "Yolo mode", Enabled: true, Checked: true})
	if got := checked["toggle-state"].Value(); got != int32(1) {
		t.Fatalf("checked toggle-state = %#v, want int32(1)", got)
	}
	notToggle := menuItemProps(Item{Action: PauseResume, Label: "Pause", Enabled: true, Checked: true})
	if _, ok := notToggle["toggle-type"]; ok {
		t.Fatalf("non-toggle item gained toggle props: %#v", notToggle)
	}
}

func TestMenuPropDiffGroupsOnlyRealChanges(t *testing.T) {
	before := mustMenuEntries(t, []Item{
		{Action: Talk, Label: "Talk", Enabled: true},
		{Action: TypeRequest, Label: "Type a request", Enabled: true},
		{Action: ToggleYolo, Label: "Yolo mode", Enabled: true},
		{Action: PauseResume, Label: "Pause", Enabled: false},
	})
	after := mustMenuEntries(t, []Item{
		{Action: Talk, Label: "Talk", Enabled: false},
		{Action: TypeRequest, Label: "Type a request", Enabled: true},
		{Action: ToggleYolo, Label: "Yolo mode", Enabled: true, Checked: true},
		{Action: PauseResume, Label: "Pause", Enabled: true},
	})

	updated, removed := menuPropDiff(before, after)
	wantUpdated := []menuPropsRow{
		{ID: int32(Talk), Properties: map[string]dbus.Variant{"enabled": dbus.MakeVariant(false)}},
		{ID: int32(ToggleYolo), Properties: map[string]dbus.Variant{"toggle-state": dbus.MakeVariant(int32(1))}},
	}
	if !reflect.DeepEqual(updated, wantUpdated) {
		t.Fatalf("updated rows = %#v, want %#v", updated, wantUpdated)
	}
	wantRemoved := []menuRemovedRow{{ID: int32(PauseResume), Names: []string{"enabled"}}}
	if !reflect.DeepEqual(removed, wantRemoved) {
		t.Fatalf("removed rows = %#v, want %#v", removed, wantRemoved)
	}

	updated, removed = menuPropDiff(after, after)
	if len(updated) != 0 || len(removed) != 0 {
		t.Fatalf("unchanged entries produced diff updated=%#v removed=%#v", updated, removed)
	}
}

func TestMenuLayoutChangedOnlyForIDsAndOrder(t *testing.T) {
	base := mustMenuEntries(t, []Item{
		{Action: Talk, Label: "Talk", Enabled: true},
		{Action: TypeRequest, Label: "Type a request", Enabled: true},
	})
	propsOnly := mustMenuEntries(t, []Item{
		{Action: Talk, Label: "Talk", Enabled: false},
		{Action: TypeRequest, Label: "Type a request", Enabled: true},
	})
	reordered := mustMenuEntries(t, []Item{
		{Action: TypeRequest, Label: "Type a request", Enabled: true},
		{Action: Talk, Label: "Talk", Enabled: true},
	})
	missing := mustMenuEntries(t, []Item{{Action: Talk, Label: "Talk", Enabled: true}})

	if menuLayoutChanged(base, propsOnly) {
		t.Fatal("property-only change marked as a layout change")
	}
	if !menuLayoutChanged(base, reordered) {
		t.Fatal("reordered actions were not marked as a layout change")
	}
	if !menuLayoutChanged(base, missing) {
		t.Fatal("removed action was not marked as a layout change")
	}
	if menuLayoutChanged(base, base) {
		t.Fatal("unchanged entries marked as a layout change")
	}
}

func TestMenuEntriesAcceptModelSnapshot(t *testing.T) {
	if _, err := menuEntries((Snapshot{State: core.StateIdle}).Items()); err != nil {
		t.Fatalf("model snapshot entries rejected: %v", err)
	}
}

func mustMenuEntries(t *testing.T, items []Item) []menuEntry {
	t.Helper()
	entries, err := menuEntries(items)
	if err != nil {
		t.Fatalf("menuEntries: %v", err)
	}
	return entries
}

func entryFor(t *testing.T, entries []menuEntry, action Action) menuEntry {
	t.Helper()
	for _, entry := range entries {
		if entry.id == int32(action) {
			return entry
		}
	}
	t.Fatalf("action %d missing from %#v", action, entries)
	return menuEntry{}
}
