//go:build linux

package tray

import (
	"bytes"
	"encoding/xml"
	"reflect"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
	"github.com/nathabonfim59/fazai/internal/core"
)

func TestSNIStatusMapping(t *testing.T) {
	cases := []struct {
		state core.State
		want  string
	}{
		{core.StateIdle, sniStatusActive},
		{core.StateListening, sniStatusActive},
		{core.StateTranscribing, sniStatusActive},
		{core.StateThinking, sniStatusActive},
		{core.StateActing, sniStatusActive},
		{core.StateWaiting, sniStatusNeedsAttention},
		{core.StatePaused, sniStatusNeedsAttention},
		{core.StateDone, sniStatusActive},
		{core.StateError, sniStatusNeedsAttention},
		{core.State("unknown"), sniStatusActive},
	}
	for _, c := range cases {
		if got := sniStatusFor(c.state); got != c.want {
			t.Errorf("sniStatusFor(%q) = %q, want %q", c.state, got, c.want)
		}
		if got, want := sniNeedsAttention(c.state), c.want == sniStatusNeedsAttention; got != want {
			t.Errorf("sniNeedsAttention(%q) = %v, want %v", c.state, got, want)
		}
	}
}

func sniTestPixmapsEqual(t *testing.T, got []Pixmap, want []Pixmap) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("pixmap count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Width != want[i].Width || got[i].Height != want[i].Height {
			t.Errorf("pixmap %d size = %dx%d, want %dx%d", i, got[i].Width, got[i].Height, want[i].Width, want[i].Height)
		}
		if !bytes.Equal(got[i].Data, want[i].Data) {
			t.Errorf("pixmap %d pixels differ", i)
		}
	}
}

func TestSNIViewOf(t *testing.T) {
	idle := Snapshot{State: core.StateIdle}
	view := sniViewOf(idle)
	if view.title != idle.Title() || view.toolTip.Title != idle.Title() || view.toolTip.Description != "" {
		t.Errorf("title/tooltip = %q / %+v, want title %q and empty description", view.title, view.toolTip, idle.Title())
	}
	if view.status != sniStatusActive {
		t.Errorf("idle status = %q, want Active", view.status)
	}
	sniTestPixmapsEqual(t, view.icon, idle.Pixmaps())
	if len(view.attention) != 0 {
		t.Errorf("idle attention pixmaps = %d, want empty", len(view.attention))
	}
	if view.toolTip.IconName != "" || len(view.toolTip.IconPixmap) != 0 {
		t.Errorf("tooltip icon = %q / %d pixmaps, want empty", view.toolTip.IconName, len(view.toolTip.IconPixmap))
	}

	waiting := Snapshot{State: core.StateWaiting}
	wview := sniViewOf(waiting)
	if wview.status != sniStatusNeedsAttention {
		t.Errorf("waiting status = %q, want NeedsAttention", wview.status)
	}
	sniTestPixmapsEqual(t, wview.icon, waiting.Pixmaps())
	sniTestPixmapsEqual(t, wview.attention, waiting.Pixmaps())
	if sniPixmapsEqual(view.icon, wview.icon) {
		t.Error("idle and waiting icons are identical; expected distinct state icons")
	}

	yolo := Snapshot{State: core.StateIdle, Yolo: true}
	yview := sniViewOf(yolo)
	sniTestPixmapsEqual(t, yview.icon, yolo.Pixmaps())
	if sniPixmapsEqual(view.icon, yview.icon) {
		t.Error("Yolo marker did not change the idle icon pixels")
	}
}

func TestSNIViewDiff(t *testing.T) {
	base := sniView{
		title:     "fazai",
		status:    sniStatusActive,
		icon:      []Pixmap{{Width: 16, Height: 16, Data: []byte{1, 2, 3, 4}}},
		attention: []Pixmap{},
		toolTip: sniToolTip{
			IconPixmap: []Pixmap{},
			Title:      "fazai",
		},
	}
	pix := func(b byte) []Pixmap {
		return []Pixmap{{Width: 16, Height: 16, Data: []byte{b}}}
	}

	if changed, emissions := sniViewDiff(base, base); len(changed) != 0 || len(emissions) != 0 {
		t.Errorf("identical views: changed=%v emissions=%+v", changed, emissions)
	}

	other := base
	other.icon = pix(9)
	changed, emissions := sniViewDiff(base, other)
	if len(changed) != 1 || changed["IconPixmap"].Signature().String() != "a(iiay)" {
		t.Errorf("icon diff changed = %v", changed)
	}
	if len(emissions) != 1 || emissions[0] != (sniEmission{member: "NewIcon"}) {
		t.Errorf("icon diff emissions = %+v", emissions)
	}

	retitled := base
	retitled.title = "fazai — busy"
	retitled.toolTip.Title = "fazai — busy"
	changed, emissions = sniViewDiff(base, retitled)
	if _, ok := changed["Title"]; !ok {
		t.Error("title diff missing Title property")
	}
	if _, ok := changed["ToolTip"]; !ok {
		t.Error("title diff missing ToolTip property")
	}
	if len(emissions) != 2 || emissions[0].member != "NewTitle" || emissions[1].member != "NewToolTip" {
		t.Errorf("title diff emissions = %+v", emissions)
	}

	att := base
	att.status = sniStatusNeedsAttention
	att.icon = pix(5)
	att.attention = pix(5)
	changed, emissions = sniViewDiff(base, att)
	if changed["Status"].Signature().String() != "s" || changed["Status"].Value() != sniStatusNeedsAttention {
		t.Errorf("attention Status = %v (%s)", changed["Status"].Value(), changed["Status"].Signature())
	}
	if changed["AttentionIconPixmap"].Signature().String() != "a(iiay)" {
		t.Errorf("attention pixmap signature = %s", changed["AttentionIconPixmap"].Signature())
	}
	wantMembers := []string{"NewIcon", "NewAttentionIcon", "NewStatus"}
	if len(emissions) != len(wantMembers) {
		t.Fatalf("attention emissions = %+v, want %v", emissions, wantMembers)
	}
	for i, want := range wantMembers {
		if emissions[i].member != want {
			t.Errorf("emission %d = %q, want %q", i, emissions[i].member, want)
		}
	}
	if emissions[2].status != sniStatusNeedsAttention {
		t.Errorf("NewStatus arg = %q, want %q", emissions[2].status, sniStatusNeedsAttention)
	}

	attOnly := base
	attOnly.status = sniStatusNeedsAttention
	attOnly.attention = pix(5)
	_, emissions = sniViewDiff(base, attOnly)
	if len(emissions) != 2 || emissions[0].member != "NewAttentionIcon" || emissions[1].member != "NewStatus" {
		t.Errorf("status-only emissions = %+v", emissions)
	}
}

func TestSNIPropertySignaturesAndValues(t *testing.T) {
	snap := Snapshot{State: core.StateWaiting}
	view := sniViewOf(snap)
	it := &sniItem{view: view, props: sniPropertiesMap(view)}
	props := it.currentProps()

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
	if len(props) != len(wantSig) {
		t.Errorf("property count = %d, want %d", len(props), len(wantSig))
	}
	for name, sig := range wantSig {
		v, ok := props[name]
		if !ok {
			t.Errorf("missing property %s", name)
			continue
		}
		if got := v.Signature().String(); got != sig {
			t.Errorf("property %s signature = %q, want %q", name, got, sig)
		}
	}
	if props["Category"].Value() != sniItemCategory || props["Id"].Value() != sniItemID {
		t.Errorf("Category/Id = %v/%v", props["Category"].Value(), props["Id"].Value())
	}
	if props["Title"].Value() != snap.Title() || props["Status"].Value() != sniStatusNeedsAttention {
		t.Errorf("Title/Status = %v/%v", props["Title"].Value(), props["Status"].Value())
	}
	if props["WindowId"].Value() != int32(0) || props["ItemIsMenu"].Value() != false {
		t.Errorf("WindowId/ItemIsMenu = %v/%v", props["WindowId"].Value(), props["ItemIsMenu"].Value())
	}
	if props["Menu"].Value() != menuPath || props["Menu"].Value() != dbus.ObjectPath("/Menu") {
		t.Errorf("Menu = %v, want %v", props["Menu"].Value(), menuPath)
	}
	var att []Pixmap
	if err := props["AttentionIconPixmap"].Store(&att); err != nil {
		t.Fatalf("storing AttentionIconPixmap: %v", err)
	}
	sniTestPixmapsEqual(t, att, snap.Pixmaps())
	var icon []Pixmap
	if err := props["IconPixmap"].Store(&icon); err != nil {
		t.Fatalf("storing IconPixmap: %v", err)
	}
	sniTestPixmapsEqual(t, icon, snap.Pixmaps())
	var tip sniToolTip
	if err := props["ToolTip"].Store(&tip); err != nil {
		t.Fatalf("storing ToolTip: %v", err)
	}
	if tip.Title != snap.Title() || tip.Description != "" || tip.IconName != "" {
		t.Errorf("ToolTip = %+v, want title %q and empty description", tip, snap.Title())
	}
	var overlay []Pixmap
	if err := props["OverlayIconPixmap"].Store(&overlay); err != nil || len(overlay) != 0 {
		t.Errorf("OverlayIconPixmap = %v, %v; want empty", overlay, err)
	}

	idleProps := sniPropertiesMap(sniViewOf(Snapshot{State: core.StateIdle}))
	var idleAtt []Pixmap
	if err := idleProps["AttentionIconPixmap"].Store(&idleAtt); err != nil || len(idleAtt) != 0 {
		t.Errorf("idle AttentionIconPixmap = %v, %v; want empty", idleAtt, err)
	}
}

func TestSNIPropertiesErrors(t *testing.T) {
	view := sniViewOf(Snapshot{State: core.StateIdle})
	p := &sniProperties{item: &sniItem{view: view, props: sniPropertiesMap(view)}}
	if _, err := p.Get("org.example.Other", "Title"); err != prop.ErrIfaceNotFound {
		t.Errorf("Get other iface error = %v", err)
	}
	if _, err := p.Get(sniItemInterface, "Nope"); err != prop.ErrPropNotFound {
		t.Errorf("Get unknown prop error = %v", err)
	}
	if _, err := p.GetAll("org.example.Other"); err != prop.ErrIfaceNotFound {
		t.Errorf("GetAll other iface error = %v", err)
	}
	if all, err := p.GetAll(sniItemInterface); err != nil || len(all) != 16 {
		t.Errorf("GetAll = %d props, %v; want 16, nil", len(all), err)
	}
	if err := p.Set("org.example.Other", "Title", dbus.MakeVariant("x")); err != prop.ErrIfaceNotFound {
		t.Errorf("Set other iface error = %v", err)
	}
	if err := p.Set(sniItemInterface, "Nope", dbus.MakeVariant("x")); err != prop.ErrPropNotFound {
		t.Errorf("Set unknown prop error = %v", err)
	}
	if err := p.Set(sniItemInterface, "Title", dbus.MakeVariant("x")); err != prop.ErrReadOnly {
		t.Errorf("Set read-only error = %v", err)
	}
}

func TestSNIActivateMapsOpen(t *testing.T) {
	var got []Action
	it := &sniItem{act: func(a Action) { got = append(got, a) }}
	if err := it.Activate(10, 20); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if len(got) != 1 || got[0] != Open {
		t.Fatalf("Activate actions = %v, want [%v]", got, Open)
	}
	if err := it.SecondaryActivate(1, 2); err != nil {
		t.Errorf("SecondaryActivate: %v", err)
	}
	if err := it.ContextMenu(1, 2); err != nil {
		t.Errorf("ContextMenu: %v", err)
	}
	if err := it.Scroll(1, "vertical"); err != nil {
		t.Errorf("Scroll: %v", err)
	}
	if len(got) != 1 {
		t.Errorf("non-primary activation dispatched actions: %v", got)
	}
}

func TestSNIIntrospection(t *testing.T) {
	node := &introspect.Node{Interfaces: []introspect.Interface{prop.IntrospectData, sniIntrospectInterface()}}
	raw := string(introspect.NewIntrospectable(node))
	start := strings.Index(raw, "<node")
	if start < 0 {
		t.Fatalf("introspection has no node: %q", raw)
	}
	var parsed introspect.Node
	if err := xml.Unmarshal([]byte(raw[start:]), &parsed); err != nil {
		t.Fatalf("parsing introspection XML: %v", err)
	}
	byName := map[string]introspect.Interface{}
	for _, iface := range parsed.Interfaces {
		byName[iface.Name] = iface
	}
	for _, want := range []string{sniItemInterface, "org.freedesktop.DBus.Properties", "org.freedesktop.DBus.Introspectable", "org.freedesktop.DBus.Peer"} {
		if _, ok := byName[want]; !ok {
			t.Errorf("introspection missing interface %s", want)
		}
	}
	sni := byName[sniItemInterface]

	wantProps := map[string]string{
		"Category": "s", "Id": "s", "Title": "s", "Status": "s", "WindowId": "i",
		"IconThemePath": "s", "Menu": "o", "ItemIsMenu": "b", "IconName": "s",
		"IconPixmap": "a(iiay)", "OverlayIconName": "s", "OverlayIconPixmap": "a(iiay)",
		"AttentionIconName": "s", "AttentionIconPixmap": "a(iiay)", "AttentionMovieName": "s",
		"ToolTip": "(sa(iiay)ss)",
	}
	if len(sni.Properties) != len(wantProps) {
		t.Errorf("introspected property count = %d, want %d", len(sni.Properties), len(wantProps))
	}
	for _, p := range sni.Properties {
		want, ok := wantProps[p.Name]
		if !ok {
			t.Errorf("unexpected property %s", p.Name)
			continue
		}
		if p.Type != want {
			t.Errorf("property %s type = %q, want %q", p.Name, p.Type, want)
		}
		if p.Access != "read" {
			t.Errorf("property %s access = %q, want read", p.Name, p.Access)
		}
	}

	wantMethods := map[string][]string{
		"Activate":          {"i", "i"},
		"SecondaryActivate": {"i", "i"},
		"ContextMenu":       {"i", "i"},
		"Scroll":            {"i", "s"},
	}
	if len(sni.Methods) != len(wantMethods) {
		t.Errorf("introspected method count = %d, want %d", len(sni.Methods), len(wantMethods))
	}
	for _, m := range sni.Methods {
		want, ok := wantMethods[m.Name]
		if !ok {
			t.Errorf("unexpected method %s", m.Name)
			continue
		}
		var got []string
		for _, a := range m.Args {
			got = append(got, a.Type)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("method %s args = %v, want %v", m.Name, got, want)
		}
	}

	wantSignals := map[string][]string{
		"NewTitle":         {},
		"NewIcon":          {},
		"NewAttentionIcon": {},
		"NewOverlayIcon":   {},
		"NewStatus":        {"s"},
		"NewToolTip":       {},
		"NewMenu":          {},
	}
	if len(sni.Signals) != len(wantSignals) {
		t.Errorf("introspected signal count = %d, want %d", len(sni.Signals), len(wantSignals))
	}
	for _, s := range sni.Signals {
		want, ok := wantSignals[s.Name]
		if !ok {
			t.Errorf("unexpected signal %s", s.Name)
			continue
		}
		got := []string{}
		for _, a := range s.Args {
			got = append(got, a.Type)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("signal %s args = %v, want %v", s.Name, got, want)
		}
	}
}
