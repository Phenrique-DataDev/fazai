package ax

import (
	"errors"
	"strconv"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// reader reads elements of other applications. Every method is one bounded exchange with the
// application. Whoever receives an element owns it and gives it back through release.
type reader[E comparable] interface {
	attrs(e E) (attrs, error)
	// titleElement returns the element that labels e, if it names one.
	titleElement(e E) (E, bool, error)
	actions(e E) ([]string, error)
	settable(e E, attr string) (bool, error)
	// value reads the value. It checks first, and again after, that the element is not protected,
	// and returns errProtected and no text when it is.
	value(e E) (value, error)
	children(e E, attr string, limit int) ([]E, error)
	release(e E)
}

// target is what Do and SetText need about an emitted element.
type target[E comparable] struct {
	el   E
	info info
	free bool // part of a menu, which may reach outside the window
}

type walker[E comparable] struct {
	r         reader[E]
	maxNodes  int
	maxDepth  int
	maxVisits int
	filter    string
	stop      func() error // non-nil once the snapshot must end (deadline, cancellation)

	visits  int
	busy    int
	out     []desktop.A11yNode
	targets []target[E]
}

// maxBusy is how many unanswered reads end a walk: each costs a messaging timeout, and an
// application that misses several is stuck.
const maxBusy = 2

// tolerate turns the failure of one optional read into nil, except when it shows that the element
// is gone or the application is stuck.
func (w *walker[E]) tolerate(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errGone), errors.Is(err, ErrPermission):
		return err
	case errors.Is(err, errBusy):
		if w.busy++; w.busy >= maxBusy {
			return err
		}
	}
	return nil
}

// stuck reports whether the walk must give up on the application.
func (w *walker[E]) stuck() bool { return w.busy >= maxBusy }

// load reads what fazai shows of an element and what the element can do. withValue also reads its
// value, unless it is protected.
func (w *walker[E]) load(e E, withValue bool) (info, error) {
	a, err := w.r.attrs(e)
	if err != nil {
		if errors.Is(err, errBusy) {
			w.busy++
		}
		return info{}, err
	}
	n := info{attrs: a}
	if !inertRoles[n.role] {
		if n.raw, err = w.r.actions(e); w.tolerate(err) != nil {
			return info{}, err
		}
	}
	can := func(roles map[string]bool, attr string, dst *bool) error {
		if !roles[n.role] {
			return nil
		}
		ok, err := w.r.settable(e, attr)
		if err := w.tolerate(err); err != nil {
			return err
		}
		*dst = ok && err == nil // a failed answer never grants anything
		return nil
	}
	if err := can(textRoles, attrValue, &n.canType); err != nil {
		return info{}, err
	}
	if err := can(focusRoles, attrFocused, &n.canKey); err != nil {
		return info{}, err
	}
	if err := can(selectRoles, attrSelected, &n.canSel); err != nil {
		return info{}, err
	}
	var opens bool
	switch {
	case n.role == roleRow && n.disclosing != absent:
		if err := can(set(roleRow), attrDisclosing, &opens); err != nil {
			return info{}, err
		}
		if opens {
			n.expandAttr = attrDisclosing
		}
	case n.expanded != absent:
		if err := can(expandRoles, attrExpanded, &opens); err != nil {
			return info{}, err
		}
		if opens {
			n.expandAttr = attrExpanded
		}
	}
	if withValue || n.role == roleStaticText {
		if err := w.readValue(e, &n); err != nil {
			return info{}, err
		}
	}
	if err := w.readName(e, &n); err != nil {
		return info{}, err
	}
	return n, nil
}

func (w *walker[E]) readValue(e E, n *info) error {
	if !valueRoles[n.role] && !checkable(n.role, n.subrole) || n.secure() {
		return nil
	}
	v, err := w.r.value(e)
	if errors.Is(err, errProtected) {
		n.protected = true
		return nil
	}
	if err != nil {
		return w.tolerate(err)
	}
	n.value, n.number, n.isNum = v.text, v.number, v.isNum
	if v.isNum && v.text == "" {
		n.value = strconv.FormatFloat(v.number, 'g', 6, 64)
	}
	return nil
}

// readName picks the element's name: its title or description, the text itself for plain text, the
// element labelling it, and at last what a tooltip or the system's own word for it says.
func (w *walker[E]) readName(e E, n *info) error {
	first := func(ss ...string) string {
		for _, s := range ss {
			if strings.TrimSpace(s) != "" {
				return s
			}
		}
		return ""
	}
	if n.name = first(n.title, n.desc); n.name != "" {
		return nil
	}
	if n.role == roleStaticText {
		n.name = n.value
		return nil
	}
	if interactiveRoles[n.role] {
		label, err := w.labelOf(e)
		if err != nil {
			return err
		}
		n.name = label
	}
	if n.name == "" {
		n.name = first(n.placeholder, n.help)
	}
	if n.name == "" && n.role == "AXButton" && n.subrole != "" {
		n.name = n.roleDesc // "close button"
	}
	return nil
}

func (w *walker[E]) labelOf(e E) (string, error) {
	t, ok, err := w.r.titleElement(e)
	if err != nil || !ok {
		return "", w.tolerate(err)
	}
	defer w.r.release(t)
	a, err := w.r.attrs(t)
	if err != nil {
		// The label is another element: its going away says nothing about this one.
		if errors.Is(err, errBusy) {
			return "", w.tolerate(err)
		}
		return "", nil
	}
	if a.title != "" || a.role != roleStaticText || a.secure() {
		return a.title, nil
	}
	v, err := w.r.value(t)
	if err != nil {
		if errors.Is(err, errBusy) {
			return "", w.tolerate(err)
		}
		return "", nil
	}
	return v.text, nil
}

func (w *walker[E]) matches(n *info) bool {
	if w.filter == "" {
		return true
	}
	return strings.Contains(strings.ToLower(n.name), w.filter) ||
		strings.Contains(n.roleName(), w.filter) ||
		strings.Contains(strings.ToLower(n.shownValue()), w.filter)
}

// intersect returns the common part of a and b, empty when there is none.
func intersect(a, b desktop.Rect) desktop.Rect {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.X+a.W, b.X+b.W), min(a.Y+a.H, b.Y+b.H)
	if x1 <= x0 || y1 <= y0 {
		return desktop.Rect{}
	}
	return desktop.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

func releaseAll[E comparable](r reader[E], ts []target[E]) {
	for _, t := range ts {
		r.release(t.el)
	}
}

// visit emits e when it is worth showing (a root always), then walks its children depth-first.
// Pruned ancestors vanish and their descendants attach to the nearest emitted one. visit owns e: it
// either keeps it as a target or releases it before returning. On error the targets kept so far
// stay in w.targets for the caller to release.
//
// clip is the visible area e's parents leave it; free is set inside a menu, which has none.
func (w *walker[E]) visit(e E, n info, depth, parent int, clip desktop.Rect, free bool) error {
	ref := parent
	kept := false
	if depth == 0 || (n.interesting() && w.matches(&n)) {
		ref = len(w.out)
		b := n.bounds
		if !free && !clip.Empty() {
			b = intersect(b, clip)
		}
		w.out = append(w.out, desktop.A11yNode{
			Ref:     ref,
			Parent:  parent,
			Depth:   depth,
			Role:    n.roleName(),
			Name:    clean(n.name, nameLimit),
			Value:   n.shownValue(),
			States:  n.states(),
			Actions: n.actions(),
			Bounds:  b,
		})
		w.targets = append(w.targets, target[E]{el: e, info: n, free: free})
		kept = true
	}
	defer func() {
		if !kept {
			w.r.release(e)
		}
	}()
	// A protected field's children would be its text.
	if n.secure() || len(w.out) >= w.maxNodes || depth >= w.maxDepth || w.visits >= w.maxVisits {
		return nil
	}
	if n.role == roleMenuBarItem && n.selected != yes {
		return nil // a closed menu
	}
	if err := w.stop(); err != nil {
		return err
	}
	kids, err := w.list(e, n.role)
	if err != nil {
		return err
	}
	next := 0
	defer func() {
		for _, k := range kids[next:] {
			w.r.release(k)
		}
	}()
	if n.role == roleScrollArea && !free && !n.bounds.Empty() {
		clip = intersect(clip, n.bounds)
	}
	for _, k := range kids {
		if err := w.stop(); err != nil {
			return err
		}
		if len(w.out) >= w.maxNodes || w.visits >= w.maxVisits {
			return nil
		}
		w.visits++
		next++
		ki, err := w.load(k, true)
		if err != nil {
			w.r.release(k)
			if w.stuck() || errors.Is(err, ErrPermission) {
				return err
			}
			continue // gone between the listing and the read
		}
		kfree := free || ki.role == roleMenu
		if w.hidden(&ki, clip, kfree) {
			w.r.release(k)
			continue
		}
		if err := w.visit(k, ki, depth+1, ref, clip, kfree); err != nil {
			return err
		}
	}
	return nil
}

// hidden reports whether an element and its subtree are out of sight: scrolled out of its area, or
// a menu that is not open. An element without a rectangle is kept: web containers have none and
// still hold visible children.
func (w *walker[E]) hidden(n *info, clip desktop.Rect, free bool) bool {
	if n.role == roleMenu {
		return n.bounds.Empty()
	}
	return !free && !n.bounds.Empty() && intersect(n.bounds, clip).Empty()
}

// list returns e's children. Children that cannot be listed are left out; the rest of the tree
// stays.
func (w *walker[E]) list(e E, role string) ([]E, error) {
	for _, attr := range childAttrs(role) {
		kids, err := w.r.children(e, attr, maxChildren)
		if err != nil {
			if w.tolerate(err); w.stuck() || errors.Is(err, ErrPermission) {
				return nil, err
			}
			continue
		}
		if len(kids) > 0 {
			return kids, nil
		}
	}
	return nil, nil
}
