// Package ax implements desktop.A11y on macOS with the Accessibility API (AXUIElement).
//
// The tree walk, the pruning, the window matching and the request engine are platform independent
// and tested against fakes, like the UI Automation backend they follow; the API calls live in the
// _darwin files. It is a package of its own and not a third client of internal/desktop/uia: macOS
// has other roles and actions, hands out children as arrays, and its actions can end without an
// answer, which the UI Automation engine has no result for.
package ax

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Limits, with the same defaults and ceilings as the AT-SPI and UI Automation backends.
const (
	defaultMaxNodes = 150
	hardMaxNodes    = 1000
	defaultMaxDepth = 30
	defaultVisits   = 1500
	maxChildren     = 100
	maxWindows      = 64
	valueLimit      = 200
	nameLimit       = 200
	// textUnits is how many UTF-16 units of a text are read: kTextUnits in ax_darwin.m.
	textUnits = 1024
)

var (
	// ErrActionUnconfirmed means an action was sent but its outcome is unknown: the application did
	// not answer in time, went away, or the caller left meanwhile. Repeating it could do it twice.
	ErrActionUnconfirmed = errors.New("ax: the action may have been performed; take a new snapshot and inspect the result before retrying")
	// ErrPermission means macOS has not given fazai the Accessibility permission.
	ErrPermission = errors.New("ax: macOS hasn't allowed fazai to use Accessibility (System Settings, Privacy & Security, Accessibility)")

	// errGone means the element or its application went away.
	errGone = errors.New("the element is no longer available")
	// errBusy means the application did not answer within the messaging timeout.
	errBusy = errors.New("the application did not answer")
	// errUnsupported means the element has no such attribute or action: nothing was done.
	errUnsupported = errors.New("the element does not support this")
	// errRefused means the API rejected the call before sending it anywhere.
	errRefused = errors.New("macOS refused the call")
	// errProtected means the element holds protected text (a password) that is never read.
	errProtected = errors.New("the element holds protected text")
)

// tri is a boolean attribute an element may not have.
type tri int8

const (
	absent tri = iota
	no
	yes
)

// attrs is what one batched read tells about an element. It never includes the value.
type attrs struct {
	role, subrole, roleDesc        string
	title, desc, help, placeholder string

	// secureKnown is false when the element failed to say whether it is protected.
	secureKnown bool
	protected   bool // it says it contains protected content

	enabled, focused, selected, minimized tri
	disclosing, expanded                  tri
	bounds                                desktop.Rect // empty when unknown
}

// secure reports whether the element's text must never be read or shown. A text control that
// failed to answer counts as protected.
func (a attrs) secure() bool {
	return a.protected || a.subrole == roleSecure || a.role == roleSecure || (!a.secureKnown && textRoles[a.role])
}

// value is an element's AXValue: text or a number.
type value struct {
	text   string
	number float64
	isNum  bool
}

// info is what fazai keeps about an element: its attributes plus what it can do.
type info struct {
	attrs
	name    string // raw accessible name
	value   string // raw text; always empty for protected elements
	number  float64
	isNum   bool
	raw     []string // the AX actions it offers, in its order
	canType bool     // AXValue is settable on a text control
	canSel  bool     // AXSelected is settable
	canKey  bool     // AXFocused is settable
	// expandAttr is the settable attribute that opens or closes the element, "" for none.
	expandAttr string
}

// actionNames maps the AX actions fazai offers to the names the model uses, in the order
// click_element prefers. Others (raising windows, scrolling, an app's custom ones) are left out.
var actionNames = []struct{ ax, name string }{
	{"AXPress", "click"},
	{"AXPick", "pick"},
	{"AXOpen", "open"},
	{"AXConfirm", "confirm"},
	{"AXCancel", "cancel"},
	{"AXIncrement", "increment"},
	{"AXDecrement", "decrement"},
	{"AXShowMenu", "show menu"},
}

// actions are the action names Do accepts for the element.
func (n *info) actions() []string {
	var out []string
	for _, a := range actionNames {
		if slices.Contains(n.raw, a.ax) {
			out = append(out, a.name)
		}
	}
	if n.canSel {
		out = append(out, "select")
	}
	if n.expandAttr != "" {
		if n.opened() {
			out = append(out, "collapse")
		} else {
			out = append(out, "expand")
		}
	}
	return out
}

func (n *info) opened() bool {
	if n.expandAttr == attrDisclosing {
		return n.disclosing == yes
	}
	return n.expanded == yes
}

// disabled follows the element: one that does not say is enabled.
func (n *info) disabled() bool { return n.enabled == no }

// states returns the contract's state names in the AT-SPI backend's order.
func (n *info) states() []string {
	var out []string
	add := func(ok bool, s string) {
		if ok {
			out = append(out, s)
		}
	}
	add(n.focused == yes, "focused")
	add(n.canKey, "focusable")
	check := checkable(n.role, n.subrole) && n.isNum
	add(check && n.number == 1, "checked")
	add(check && n.number != 0 && n.number != 1, "indeterminate")
	add(n.canSel, "selectable")
	add(n.selected == yes, "selected")
	add(n.expandAttr != "" && n.opened(), "expanded")
	add(n.expandAttr != "" && !n.opened(), "collapsed")
	add(textRoles[n.role], "editable")
	add(textRoles[n.role] && !n.canType, "read-only")
	add(n.disabled(), "disabled")
	return out
}

// shownValue is the value the model may see: never a password, never the name repeated, and no
// number that a state already tells.
func (n *info) shownValue() string {
	if n.secure() || checkable(n.role, n.subrole) {
		return ""
	}
	v := clean(n.value, valueLimit)
	if v == clean(n.name, nameLimit) {
		return ""
	}
	return v
}

// interesting mirrors the AT-SPI rule: actionable, editable, focused or selected elements, and
// content that says something. Groups and layout vanish; their children stay. "show menu" alone
// does not count: AppKit and WebKit offer it on almost everything.
func (n *info) interesting() bool {
	if n.role == "AXMenuItem" && n.name == "" {
		return false // a separator
	}
	if interactiveRoles[n.role] || n.focused == yes || n.canSel || n.expandAttr != "" {
		return true
	}
	if contentRoles[n.role] {
		return n.name != "" || n.shownValue() != ""
	}
	for _, a := range n.actions() {
		if a != "show menu" {
			return true
		}
	}
	return false
}

// clean makes accessible text safe to show: control characters become spaces, runs of space
// collapse, and the result is cut to limit runes with "…".
func clean(s string, limit int) string {
	if limit < 1 {
		return ""
	}
	var b strings.Builder
	space, count := false, 0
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
			count++
		}
		b.WriteRune(r)
		if count++; count > limit {
			break
		}
	}
	out := b.String()
	if utf8.RuneCountInString(out) > limit {
		out = string([]rune(out)[:limit-1]) + "…"
	}
	return out
}
