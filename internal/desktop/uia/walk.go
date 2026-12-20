// Package uia implements desktop.A11y on Windows with UI Automation, the accessibility API every
// Windows UI framework (Win32, WinForms, WPF, UWP/WinUI, Chromium, Firefox) provides. It talks to
// UIAutomationCore through COM vtables, without cgo.
//
// The tree walk and pruning in this file are platform independent and tested against a fake
// tree; the COM side lives in the _windows.go files.
package uia

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Limits, with the same defaults and ceilings as the AT-SPI backend.
const (
	defaultMaxNodes = 150
	hardMaxNodes    = 1000
	defaultMaxDepth = 30
	defaultVisits   = 1500
	maxChildren     = 100
	valueLimit      = 200
	nameLimit       = 200
)

// Toggle and expand states as UI Automation reports them. noState marks an absent pattern.
const (
	noState = -1

	toggleOff           = 0
	toggleOn            = 1
	toggleIndeterminate = 2

	expandCollapsed = 0
	expandExpanded  = 1
	expandPartially = 2
	expandLeaf      = 3
)

// info is everything one cached fetch tells about an element.
type info struct {
	ctype     int32
	localized string // the control type in the user's language, a fallback role
	name      string // raw accessible name
	value     string // raw Value pattern value
	focused   bool
	focusable bool
	enabled   bool
	offscreen bool
	password  bool
	bounds    desktop.Rect

	invoke, valuePattern, toggle, selectItem, expand bool
	readOnly                                         bool
	toggleState                                      int32
	selected                                         bool
	expandState                                      int32
}

// actions are the action names Do accepts for the element, in the order click_element prefers.
func (n *info) actions() []string {
	var out []string
	if n.invoke {
		out = append(out, "click")
	}
	if n.toggle {
		out = append(out, "toggle")
	}
	if n.selectItem {
		out = append(out, "select")
	}
	if n.expand {
		switch n.expandState {
		case expandCollapsed:
			out = append(out, "expand")
		case expandExpanded, expandPartially:
			out = append(out, "collapse")
		}
	}
	return out
}

// editable means set_text can replace the value: a writable Value pattern on a control that holds
// typed text. Other controls (title bars, links) expose Value for reading, not typing.
func (n *info) editable() bool {
	return n.valuePattern && !n.readOnly && (textControls[n.ctype] || n.ctype == ctCustom)
}

// states returns the contract's state names in the AT-SPI backend's order.
func (n *info) states() []string {
	var out []string
	add := func(ok bool, s string) {
		if ok {
			out = append(out, s)
		}
	}
	add(n.focused, "focused")
	add(n.focusable, "focusable")
	add(n.toggle && n.toggleState == toggleOn, "checked")
	add(n.toggle && n.toggleState == toggleIndeterminate, "indeterminate")
	add(n.selectItem, "selectable")
	add(n.selectItem && n.selected, "selected")
	add(n.expand && (n.expandState == expandExpanded || n.expandState == expandPartially), "expanded")
	add(n.expand && n.expandState == expandCollapsed, "collapsed")
	add(n.editable() || (n.valuePattern && textControls[n.ctype]), "editable")
	add(n.valuePattern && n.readOnly && textControls[n.ctype], "read-only")
	add(!n.enabled, "disabled")
	return out
}

// shownValue is the value the model may see: never a password, never the name repeated.
func (n *info) shownValue() string {
	if n.password || !n.valuePattern {
		return ""
	}
	v := clean(n.value, valueLimit)
	if v == clean(n.name, nameLimit) {
		return ""
	}
	return v
}

func (n *info) role() string {
	if r, ok := roles[n.ctype]; ok {
		return r
	}
	if l := strings.ToLower(clean(n.localized, 40)); l != "" {
		return l
	}
	return "unknown"
}

// interesting mirrors the AT-SPI rule: actionable, editable, focused or selectable elements, and
// content elements that say something. Layout panes and groups vanish; their children stay.
func (n *info) interesting() bool {
	switch {
	case len(n.actions()) > 0, n.editable(), n.focused, n.selectItem:
		return true
	case interactiveControls[n.ctype]:
		return true
	case contentControls[n.ctype]:
		return n.name != "" || n.shownValue() != ""
	}
	return false
}

// clean makes accessible text safe to show: control characters become spaces, runs of space
// collapse, and the result is cut to limit runes with "…".
func clean(s string, limit int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			continue // zero-width and direction marks: invisible, and a way to disguise text
		}
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.IsSpace(r) {
			space = b.Len() > 0
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	out := b.String()
	if utf8.RuneCountInString(out) > limit {
		rs := []rune(out)
		out = string(rs[:limit-1]) + "…"
	}
	return out
}

// tree is the walker's view of UI Automation: cached reads and control-view navigation. The
// walker owns every handle it receives and gives it back through release or keep.
type tree[E comparable] interface {
	info(e E) (info, error)
	firstChild(e E) (E, bool, error)
	nextSibling(e E) (E, bool, error)
	release(e E)
}

// target is what Do and SetText need about an emitted element.
type target[E comparable] struct {
	el   E
	info info
}

type walker[E comparable] struct {
	t         tree[E]
	maxNodes  int
	maxDepth  int
	maxVisits int
	filter    string
	clip      desktop.Rect
	stop      func() error // non-nil once the snapshot must end (deadline)

	visits  int
	out     []desktop.A11yNode
	targets []target[E]
}

func (w *walker[E]) matches(n *info) bool {
	if w.filter == "" {
		return true
	}
	return strings.Contains(strings.ToLower(n.name), w.filter) ||
		strings.Contains(strings.ToLower(n.role()), w.filter) ||
		strings.Contains(strings.ToLower(n.shownValue()), w.filter)
}

// bounds clips an element's rectangle to the window, like the AT-SPI backend.
func (w *walker[E]) bounds(r desktop.Rect) desktop.Rect {
	if r.Empty() {
		return desktop.Rect{}
	}
	if w.clip.Empty() {
		return r
	}
	x0, y0 := max(r.X, w.clip.X), max(r.Y, w.clip.Y)
	x1, y1 := min(r.X+r.W, w.clip.X+w.clip.W), min(r.Y+r.H, w.clip.Y+w.clip.H)
	if x1 <= x0 || y1 <= y0 {
		return desktop.Rect{}
	}
	return desktop.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// visit emits e when it is worth showing (the root always), then walks its children depth-first.
// Pruned ancestors vanish and their descendants attach to the nearest emitted one. Offscreen
// elements are dropped with their subtree. visit owns e: it either keeps it as a target or
// releases it before returning.
func (w *walker[E]) visit(e E, n info, depth, parent int) error {
	ref := parent
	kept := false
	if depth == 0 || (n.interesting() && w.matches(&n)) {
		ref = len(w.out)
		w.out = append(w.out, desktop.A11yNode{
			Ref:     ref,
			Parent:  parent,
			Depth:   depth,
			Role:    n.role(),
			Name:    clean(n.name, nameLimit),
			Value:   n.shownValue(),
			States:  n.states(),
			Actions: n.actions(),
			Bounds:  w.bounds(n.bounds),
		})
		w.targets = append(w.targets, target[E]{el: e, info: n})
		kept = true
	}
	defer func() {
		if !kept {
			w.t.release(e)
		}
	}()
	if len(w.out) >= w.maxNodes || depth >= w.maxDepth || w.visits >= w.maxVisits {
		return nil
	}
	child, ok, err := w.t.firstChild(e)
	if err != nil {
		return nil // children that cannot be listed are left out; the rest of the tree stays
	}
	for i := 0; ok; i++ {
		if err := w.stop(); err != nil {
			w.t.release(child)
			return err
		}
		if i >= maxChildren || len(w.out) >= w.maxNodes || w.visits >= w.maxVisits {
			w.t.release(child)
			return nil
		}
		w.visits++
		ci, ierr := w.t.info(child)
		next, nok, nerr := w.t.nextSibling(child)
		if nerr != nil {
			nok = false
		}
		if ierr != nil || ci.offscreen {
			// Gone between the listing and the read, or scrolled away: skip the subtree.
			w.t.release(child)
		} else if err := w.visit(child, ci, depth+1, ref); err != nil {
			if nok {
				w.t.release(next)
			}
			return err
		}
		child, ok = next, nok
	}
	return nil
}
