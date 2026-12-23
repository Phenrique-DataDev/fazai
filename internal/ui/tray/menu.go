//go:build linux

package tray

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
)

const (
	menuPath      dbus.ObjectPath = "/Menu"
	menuInterface                 = "com.canonical.dbusmenu"
)

// menuLayoutNode is one DBusMenu layout node, wire type (ia{sv}av). Children are variants
// containing the same node type; fazai's menu is flat, so leaf children are always empty.
type menuLayoutNode struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

// menuPropsRow is one updated or queried property set, wire type (ia{sv}).
type menuPropsRow struct {
	ID         int32
	Properties map[string]dbus.Variant
}

// menuRemovedRow is one removed-property set, wire type (ias).
type menuRemovedRow struct {
	ID    int32
	Names []string
}

// menuEvent is one EventGroup entry, wire type (isvu).
type menuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

// menuEntry is the immutable transport form of one item. props follows the DBusMenu default
// property rules, so enabled=true and type=standard are absent rather than explicit.
type menuEntry struct {
	id      int32
	enabled bool
	props   map[string]dbus.Variant
}

// menu is the com.canonical.dbusmenu object at menuPath. Every update replaces the whole
// entry slice; entries and property maps are never mutated in place, so method handlers only
// need the lock to select the current immutable generation.
type menu struct {
	conn *dbus.Conn
	act  func(Action)

	mu       sync.RWMutex
	revision uint32
	entries  []menuEntry

	emitMu sync.Mutex
}

// exportMenu exports initial as a flat DBusMenu. act receives clicked, enabled actions.
func exportMenu(conn *dbus.Conn, initial Snapshot, act func(Action)) (*menu, error) {
	if conn == nil {
		return nil, errors.New("nil bus connection")
	}
	if act == nil {
		return nil, errors.New("nil tray menu action callback")
	}
	entries, err := menuEntries(initial.Items())
	if err != nil {
		return nil, err
	}
	m := &menu{conn: conn, act: act, revision: 1, entries: entries}
	if err := conn.Export(m, menuPath, menuInterface); err != nil {
		return nil, fmt.Errorf("exporting %s: %w", menuInterface, err)
	}
	if err := conn.Export(&menuProperties{}, menuPath, "org.freedesktop.DBus.Properties"); err != nil {
		_ = conn.Export(nil, menuPath, menuInterface)
		return nil, fmt.Errorf("exporting menu properties: %w", err)
	}
	node := &introspect.Node{Interfaces: []introspect.Interface{prop.IntrospectData, menuIntrospectInterface()}}
	if err := conn.Export(introspect.NewIntrospectable(node), menuPath, "org.freedesktop.DBus.Introspectable"); err != nil {
		_ = conn.Export(nil, menuPath, menuInterface)
		_ = conn.Export(nil, menuPath, "org.freedesktop.DBus.Properties")
		return nil, fmt.Errorf("exporting menu introspection: %w", err)
	}
	return m, nil
}

// menuEntries validates and freezes action items. Action values are the wire ids; unknown or
// duplicate actions would make later events ambiguous, so they are invalid transport input.
func menuEntries(items []Item) ([]menuEntry, error) {
	entries := make([]menuEntry, 0, len(items))
	seen := make(map[Action]bool, len(items))
	for _, item := range items {
		if item.Action < Talk || item.Action > Quit {
			return nil, fmt.Errorf("unknown tray menu action %d", item.Action)
		}
		if seen[item.Action] {
			return nil, fmt.Errorf("duplicate tray menu action %d", item.Action)
		}
		seen[item.Action] = true
		entries = append(entries, menuEntry{
			id:      int32(item.Action),
			enabled: item.Enabled,
			props:   menuItemProps(item),
		})
	}
	return entries, nil
}

// menuItemProps emits only properties whose values differ from the DBusMenu defaults. In
// particular, visible=true, type=standard and enabled=true are defaults and stay absent.
func menuItemProps(item Item) map[string]dbus.Variant {
	props := make(map[string]dbus.Variant, 4)
	if item.Label != "" {
		props["label"] = dbus.MakeVariant(item.Label)
	}
	if !item.Enabled {
		props["enabled"] = dbus.MakeVariant(false)
	}
	if item.Action == ToggleYolo {
		state := int32(0)
		if item.Checked {
			state = 1
		}
		props["toggle-type"] = dbus.MakeVariant("checkmark")
		props["toggle-state"] = dbus.MakeVariant(state)
	}
	return props
}

func menuRootProps() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"children-display": dbus.MakeVariant("submenu"),
	}
}

func menuLayoutChanged(prev, next []menuEntry) bool {
	if len(prev) != len(next) {
		return true
	}
	for i := range prev {
		if prev[i].id != next[i].id {
			return true
		}
	}
	return false
}

// menuPropDiff compares one generation with the next while their layout is unchanged. The
// updated array contains only changed or new properties; properties absent from the next
// generation are listed as removed so hosts restore their protocol defaults.
func menuPropDiff(prev, next []menuEntry) ([]menuPropsRow, []menuRemovedRow) {
	updated := []menuPropsRow{}
	removed := []menuRemovedRow{}
	for i := range next {
		changedProps := make(map[string]dbus.Variant)
		for name, nextValue := range next[i].props {
			prevValue, ok := prev[i].props[name]
			if !ok || !menuVariantEqual(prevValue, nextValue) {
				changedProps[name] = nextValue
			}
		}
		var removedNames []string
		for name := range prev[i].props {
			if _, ok := next[i].props[name]; !ok {
				removedNames = append(removedNames, name)
			}
		}
		slices.Sort(removedNames)
		if len(changedProps) != 0 {
			updated = append(updated, menuPropsRow{ID: next[i].id, Properties: changedProps})
		}
		if len(removedNames) != 0 {
			removed = append(removed, menuRemovedRow{ID: next[i].id, Names: removedNames})
		}
	}
	return updated, removed
}

func menuVariantEqual(a, b dbus.Variant) bool {
	return a.Signature().String() == b.Signature().String() && reflect.DeepEqual(a.Value(), b.Value())
}

func filterMenuProps(props map[string]dbus.Variant, names []string) map[string]dbus.Variant {
	out := make(map[string]dbus.Variant)
	if len(names) == 0 {
		for name, value := range props {
			out[name] = value
		}
		return out
	}
	for _, name := range names {
		if value, ok := props[name]; ok {
			out[name] = value
		}
	}
	return out
}

func menuInvalidArgs(format string, args ...any) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", []any{fmt.Sprintf(format, args...)})
}

// GetLayout implements com.canonical.dbusmenu.GetLayout. Depth -1 is unlimited, depth 0 is
// the parent alone, and positive depths are child levels; the flat menu has no deeper levels.
func (m *menu) GetLayout(parentID int32, recursionDepth int32, propertyNames []string) (uint32, menuLayoutNode, *dbus.Error) {
	if recursionDepth < -1 {
		return 0, menuLayoutNode{}, menuInvalidArgs("invalid recursion depth %d", recursionDepth)
	}
	m.mu.RLock()
	node, ok := m.layoutLocked(parentID, recursionDepth, propertyNames)
	revision := m.revision
	m.mu.RUnlock()
	if !ok {
		return 0, menuLayoutNode{}, menuInvalidArgs("unknown menu item id %d", parentID)
	}
	return revision, node, nil
}

func (m *menu) layoutLocked(parentID, depth int32, names []string) (menuLayoutNode, bool) {
	if parentID == 0 {
		children := []dbus.Variant{}
		if depth != 0 {
			for _, entry := range m.entries {
				children = append(children, dbus.MakeVariant(menuLayoutNode{
					ID:         entry.id,
					Properties: filterMenuProps(entry.props, names),
					Children:   []dbus.Variant{},
				}))
			}
		}
		return menuLayoutNode{
			ID:         0,
			Properties: filterMenuProps(menuRootProps(), names),
			Children:   children,
		}, true
	}
	for _, entry := range m.entries {
		if entry.id == parentID {
			return menuLayoutNode{
				ID:         entry.id,
				Properties: filterMenuProps(entry.props, names),
				Children:   []dbus.Variant{},
			}, true
		}
	}
	return menuLayoutNode{}, false
}

// GetGroupProperties implements the grouped property query. An empty id list means the root
// followed by every item in display order; unknown explicit ids are skipped because the wire
// method has no error-id result.
func (m *menu) GetGroupProperties(ids []int32, propertyNames []string) ([]menuPropsRow, *dbus.Error) {
	m.mu.RLock()
	rows := []menuPropsRow{}
	appendRow := func(id int32, props map[string]dbus.Variant) {
		rows = append(rows, menuPropsRow{ID: id, Properties: filterMenuProps(props, propertyNames)})
	}
	if len(ids) == 0 {
		appendRow(0, menuRootProps())
		for _, entry := range m.entries {
			appendRow(entry.id, entry.props)
		}
	} else {
		for _, id := range ids {
			if id == 0 {
				appendRow(0, menuRootProps())
				continue
			}
			for _, entry := range m.entries {
				if entry.id == id {
					appendRow(id, entry.props)
					break
				}
			}
		}
	}
	m.mu.RUnlock()
	return rows, nil
}

// GetProperty returns one root or item property. Unknown ids and property names are invalid.
func (m *menu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	m.mu.RLock()
	props, ok := m.propsLocked(id)
	var value dbus.Variant
	found := false
	if ok {
		value, found = props[name]
	}
	m.mu.RUnlock()
	if !ok {
		return dbus.Variant{}, menuInvalidArgs("unknown menu item id %d", id)
	}
	if !found {
		value, found = menuDefaultProperty(name)
	}
	if !found {
		return dbus.Variant{}, menuInvalidArgs("menu item %d has no property %q", id, name)
	}
	return value, nil
}

// menuDefaultProperty supplies the protocol defaults omitted from property maps. Hosts treat
// absent properties as these values; GetProperty still answers them explicitly.
func menuDefaultProperty(name string) (dbus.Variant, bool) {
	switch name {
	case "type":
		return dbus.MakeVariant("standard"), true
	case "label":
		return dbus.MakeVariant(""), true
	case "enabled", "visible":
		return dbus.MakeVariant(true), true
	case "icon-name":
		return dbus.MakeVariant(""), true
	case "icon-data":
		return dbus.MakeVariant([]byte{}), true
	case "shortcut":
		return dbus.MakeVariant([][]string{}), true
	case "toggle-type":
		return dbus.MakeVariant(""), true
	case "toggle-state":
		return dbus.MakeVariant(int32(-1)), true
	case "children-display":
		return dbus.MakeVariant(""), true
	}
	return dbus.Variant{}, false
}

func (m *menu) propsLocked(id int32) (map[string]dbus.Variant, bool) {
	if id == 0 {
		return menuRootProps(), true
	}
	for _, entry := range m.entries {
		if entry.id == id {
			return entry.props, true
		}
	}
	return nil, false
}

// Event implements one host event. Only clicked can dispatch; hovered and vendor events are
// valid no-ops. Disabled entries never dispatch. The callback runs after the state lock has
// been released.
func (m *menu) Event(id int32, eventID string, data dbus.Variant, timestamp uint32) *dbus.Error {
	m.mu.RLock()
	action, known, dispatch := m.eventActionLocked(id, eventID)
	m.mu.RUnlock()
	if !known {
		return menuInvalidArgs("unknown menu item id %d", id)
	}
	if dispatch {
		m.act(action)
	}
	return nil
}

// EventGroup implements the batched event form. Valid events dispatch in input order after
// validation, while unknown ids are reported in idErrors.
func (m *menu) EventGroup(events []menuEvent) ([]int32, *dbus.Error) {
	m.mu.RLock()
	actions := []Action{}
	idErrors := []int32{}
	for _, event := range events {
		action, known, dispatch := m.eventActionLocked(event.ID, event.EventID)
		if !known {
			idErrors = append(idErrors, event.ID)
			continue
		}
		if dispatch {
			actions = append(actions, action)
		}
	}
	m.mu.RUnlock()
	for _, action := range actions {
		m.act(action)
	}
	return idErrors, nil
}

func (m *menu) eventActionLocked(id int32, eventID string) (Action, bool, bool) {
	if id == 0 {
		return 0, true, false
	}
	for _, entry := range m.entries {
		if entry.id == id {
			return Action(id), true, eventID == "clicked" && entry.enabled
		}
	}
	return 0, false, false
}

// AboutToShow never asks for a re-read: update emits every change as it happens, so the
// current generation is already complete before the menu is shown.
func (m *menu) AboutToShow(id int32) (bool, *dbus.Error) {
	m.mu.RLock()
	_, known := m.propsLocked(id)
	m.mu.RUnlock()
	if !known {
		return false, menuInvalidArgs("unknown menu item id %d", id)
	}
	return false, nil
}

func (m *menu) AboutToShowGroup(ids []int32) ([]int32, []int32, *dbus.Error) {
	m.mu.RLock()
	idErrors := []int32{}
	for _, id := range ids {
		if _, known := m.propsLocked(id); !known {
			idErrors = append(idErrors, id)
		}
	}
	m.mu.RUnlock()
	return []int32{}, idErrors, nil
}

// update installs the transport generation for next and emits the protocol signal matching
// the actual difference. Property-only changes never advance the layout revision.
func (m *menu) update(next Snapshot) error {
	entries, err := menuEntries(next.Items())
	if err != nil {
		return err
	}
	return m.updateEntries(entries)
}

// updateEntries is the testable generation transition behind update. entries must already
// have come from menuEntries and remains immutable after the call.
func (m *menu) updateEntries(entries []menuEntry) error {
	m.emitMu.Lock()
	defer m.emitMu.Unlock()

	m.mu.Lock()
	layoutChanged := menuLayoutChanged(m.entries, entries)
	var updated []menuPropsRow
	var removed []menuRemovedRow
	if !layoutChanged {
		updated, removed = menuPropDiff(m.entries, entries)
	}
	if !layoutChanged && len(updated) == 0 && len(removed) == 0 {
		m.mu.Unlock()
		return nil
	}
	m.entries = entries
	if layoutChanged {
		m.revision++
	}
	revision := m.revision
	m.mu.Unlock()

	if layoutChanged {
		if err := m.conn.Emit(menuPath, menuInterface+".LayoutUpdated", revision, int32(0)); err != nil {
			return fmt.Errorf("emitting LayoutUpdated: %w", err)
		}
		return nil
	}
	if err := m.conn.Emit(menuPath, menuInterface+".ItemsPropertiesUpdated", updated, removed); err != nil {
		return fmt.Errorf("emitting ItemsPropertiesUpdated: %w", err)
	}
	return nil
}

// menuProperties implements the read-only object properties without prop.Setters; menu state
// changes are item properties, not properties of the com.canonical.dbusmenu interface itself.
type menuProperties struct{}

func menuPropertyValues() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Version":       dbus.MakeVariant(uint32(3)),
		"TextDirection": dbus.MakeVariant("ltr"),
		"Status":        dbus.MakeVariant("normal"),
		"IconThemePath": dbus.MakeVariant([]string{}),
	}
}

func (p *menuProperties) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	if iface != menuInterface {
		return dbus.Variant{}, prop.ErrIfaceNotFound
	}
	value, ok := menuPropertyValues()[name]
	if !ok {
		return dbus.Variant{}, prop.ErrPropNotFound
	}
	return value, nil
}

func (p *menuProperties) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	if iface != menuInterface {
		return nil, prop.ErrIfaceNotFound
	}
	return menuPropertyValues(), nil
}

func (p *menuProperties) Set(iface, name string, value dbus.Variant) *dbus.Error {
	if iface != menuInterface {
		return prop.ErrIfaceNotFound
	}
	if _, ok := menuPropertyValues()[name]; !ok {
		return prop.ErrPropNotFound
	}
	return prop.ErrReadOnly
}
