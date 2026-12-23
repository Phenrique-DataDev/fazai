//go:build linux

package tray

import (
	"bytes"
	"errors"
	"fmt"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	sniItemPath      dbus.ObjectPath = "/StatusNotifierItem"
	sniItemInterface                 = "org.kde.StatusNotifierItem"
	sniItemCategory                  = "ApplicationStatus"
	sniItemID                        = "fazai"

	sniStatusActive         = "Active"
	sniStatusNeedsAttention = "NeedsAttention"
)

// sniToolTip is the SNI ToolTip property, signature (sa(iiay)ss). Its Title is the copybook tray
// title and Description stays empty so the tooltip does not repeat the same word.
type sniToolTip struct {
	IconName    string
	IconPixmap  []Pixmap
	Title       string
	Description string
}

// sniView is everything on the SNI item that can change with the snapshot. Pixmaps alias the
// immutable icon cache and are shared directly.
type sniView struct {
	title     string
	status    string
	icon      []Pixmap
	attention []Pixmap
	toolTip   sniToolTip
}

// sniEmission is one signal update() must emit; only NewStatus carries an argument.
type sniEmission struct {
	member string
	status string
}

// sniNeedsAttention reports states where the tray should ask for the user's attention.
func sniNeedsAttention(state core.State) bool {
	switch state {
	case core.StateWaiting, core.StatePaused, core.StateError:
		return true
	}
	return false
}

func sniStatusFor(state core.State) string {
	if sniNeedsAttention(state) {
		return sniStatusNeedsAttention
	}
	return sniStatusActive
}

func sniViewOf(snap Snapshot) sniView {
	title := snap.Title()
	status := sniStatusFor(snap.State)
	icon := snap.Pixmaps()
	// Hosts read AttentionIconPixmap only while Status is NeedsAttention. Snapshot exposes the
	// current state's icons, so the attention pixmaps are the attention state's icon set.
	attention := []Pixmap{}
	if status == sniStatusNeedsAttention {
		attention = icon
	}
	return sniView{
		title:     title,
		status:    status,
		icon:      icon,
		attention: attention,
		toolTip: sniToolTip{
			IconPixmap: []Pixmap{},
			Title:      title,
		},
	}
}

func sniPixmapsEqual(a, b []Pixmap) bool {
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

func sniToolTipEqual(a, b sniToolTip) bool {
	return a.IconName == b.IconName && a.Title == b.Title &&
		a.Description == b.Description && sniPixmapsEqual(a.IconPixmap, b.IconPixmap)
}

// sniViewDiff returns the PropertiesChanged entries and the SNI change signals for a view
// transition, in emission order. Unchanged values produce nothing.
func sniViewDiff(prev, next sniView) (map[string]dbus.Variant, []sniEmission) {
	changed := make(map[string]dbus.Variant)
	var emissions []sniEmission
	if prev.title != next.title {
		changed["Title"] = dbus.MakeVariant(next.title)
		emissions = append(emissions, sniEmission{member: "NewTitle"})
	}
	if !sniPixmapsEqual(prev.icon, next.icon) {
		changed["IconPixmap"] = dbus.MakeVariant(next.icon)
		emissions = append(emissions, sniEmission{member: "NewIcon"})
	}
	if !sniPixmapsEqual(prev.attention, next.attention) {
		changed["AttentionIconPixmap"] = dbus.MakeVariant(next.attention)
		emissions = append(emissions, sniEmission{member: "NewAttentionIcon"})
	}
	if prev.status != next.status {
		changed["Status"] = dbus.MakeVariant(next.status)
		emissions = append(emissions, sniEmission{member: "NewStatus", status: next.status})
	}
	if !sniToolTipEqual(prev.toolTip, next.toolTip) {
		changed["ToolTip"] = dbus.MakeVariant(next.toolTip)
		emissions = append(emissions, sniEmission{member: "NewToolTip"})
	}
	return changed, emissions
}

// sniItem implements org.kde.StatusNotifierItem at /StatusNotifierItem. Its cached view and
// immutable property map are read by D-Bus method handlers on godbus goroutines and replaced
// together only by update on the Run goroutine.
type sniItem struct {
	conn *dbus.Conn
	act  func(Action)

	mu    sync.RWMutex
	view  sniView
	props map[string]dbus.Variant
}

// newSNIItem exports the item, its properties and its introspection at sniItemPath.
func newSNIItem(conn *dbus.Conn, initial Snapshot, act func(Action)) (*sniItem, error) {
	if act == nil {
		return nil, errors.New("nil action callback")
	}
	if conn == nil {
		return nil, errors.New("nil bus connection")
	}
	view := sniViewOf(initial)
	it := &sniItem{conn: conn, act: act, view: view, props: sniPropertiesMap(view)}
	if err := conn.Export(it, sniItemPath, sniItemInterface); err != nil {
		return nil, fmt.Errorf("exporting %s: %w", sniItemInterface, err)
	}
	if err := conn.Export(&sniProperties{item: it}, sniItemPath, "org.freedesktop.DBus.Properties"); err != nil {
		return nil, fmt.Errorf("exporting item properties: %w", err)
	}
	node := &introspect.Node{Interfaces: []introspect.Interface{prop.IntrospectData, sniIntrospectInterface()}}
	if err := conn.Export(introspect.NewIntrospectable(node), sniItemPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		return nil, fmt.Errorf("exporting item introspection: %w", err)
	}
	return it, nil
}

// Activate maps the host's primary activation to the Open action.
func (it *sniItem) Activate(x, y int32) *dbus.Error {
	it.act(Open)
	return nil
}

// SecondaryActivate is middle-click activation; fazai has no secondary action.
func (it *sniItem) SecondaryActivate(x, y int32) *dbus.Error { return nil }

// ContextMenu requests a menu popup; hosts use the exported dbusmenu instead.
func (it *sniItem) ContextMenu(x, y int32) *dbus.Error { return nil }

// Scroll is a wheel event over the icon; fazai has no scroll action.
func (it *sniItem) Scroll(delta int32, orientation string) *dbus.Error { return nil }

func (it *sniItem) currentProps() map[string]dbus.Variant {
	it.mu.RLock()
	props := it.props
	it.mu.RUnlock()
	return props
}

// sniPropertiesMap builds the canonical wire property set for a view; update caches it per
// change so Get and Set use one immutable source of property names without regenerating icons.
func sniPropertiesMap(v sniView) map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Category":            dbus.MakeVariant(sniItemCategory),
		"Id":                  dbus.MakeVariant(sniItemID),
		"Title":               dbus.MakeVariant(v.title),
		"Status":              dbus.MakeVariant(v.status),
		"WindowId":            dbus.MakeVariant(int32(0)),
		"IconThemePath":       dbus.MakeVariant(""),
		"Menu":                dbus.MakeVariant(menuPath),
		"ItemIsMenu":          dbus.MakeVariant(false),
		"IconName":            dbus.MakeVariant(""),
		"IconPixmap":          dbus.MakeVariant(v.icon),
		"OverlayIconName":     dbus.MakeVariant(""),
		"OverlayIconPixmap":   dbus.MakeVariant([]Pixmap{}),
		"AttentionIconName":   dbus.MakeVariant(""),
		"AttentionIconPixmap": dbus.MakeVariant(v.attention),
		"AttentionMovieName":  dbus.MakeVariant(""),
		"ToolTip":             dbus.MakeVariant(v.toolTip),
	}
}

// update installs next's cached view and property map and emits only the change signals and
// PropertiesChanged entries for values that actually changed. It runs on the Run goroutine.
func (it *sniItem) update(next Snapshot) error {
	nextView := sniViewOf(next)
	nextProps := sniPropertiesMap(nextView)
	it.mu.Lock()
	prevView := it.view
	it.view = nextView
	it.props = nextProps
	it.mu.Unlock()

	changed, emissions := sniViewDiff(prevView, nextView)
	for _, em := range emissions {
		var err error
		if em.member == "NewStatus" {
			err = it.conn.Emit(sniItemPath, sniItemInterface+"."+em.member, em.status)
		} else {
			err = it.conn.Emit(sniItemPath, sniItemInterface+"."+em.member)
		}
		if err != nil {
			return fmt.Errorf("emitting %s: %w", em.member, err)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	if err := it.conn.Emit(sniItemPath, "org.freedesktop.DBus.Properties.PropertiesChanged",
		sniItemInterface, changed, []string{}); err != nil {
		return fmt.Errorf("emitting PropertiesChanged: %w", err)
	}
	return nil
}

// sniProperties implements org.freedesktop.DBus.Properties for the read-only item properties.
type sniProperties struct {
	item *sniItem
}

func (p *sniProperties) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	if iface != sniItemInterface {
		return dbus.Variant{}, prop.ErrIfaceNotFound
	}
	v, ok := p.item.currentProps()[name]
	if !ok {
		return dbus.Variant{}, prop.ErrPropNotFound
	}
	return v, nil
}

func (p *sniProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != sniItemInterface {
		return nil, prop.ErrIfaceNotFound
	}
	return p.item.currentProps(), nil
}

func (p *sniProperties) Set(iface, name string, _ dbus.Variant) *dbus.Error {
	if iface != sniItemInterface {
		return prop.ErrIfaceNotFound
	}
	if _, ok := p.item.currentProps()[name]; !ok {
		return prop.ErrPropNotFound
	}
	return prop.ErrReadOnly
}
