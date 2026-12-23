//go:build linux

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// identity is what makes an element "the same one" across reads. It uses the raw values the
// application sent, never the sanitised, truncated ones shown to the model: two widgets whose names
// share a 200-rune prefix, or differ only in whitespace, must not be mistaken for each other.
type identity struct {
	roleNum    int
	nameHash   [sha256.Size]byte // of the raw accessible name
	actionsKey [sha256.Size]byte // of every raw action name, in order
}

func hashString(s string) [sha256.Size]byte { return sha256.Sum256([]byte(s)) }

// hashActions covers the whole advertised list, however long, so it cannot be reordered, extended
// or swapped for a lookalike without changing the key.
func hashActions(names []string) [sha256.Size]byte {
	h := sha256.New()
	for _, n := range names {
		h.Write([]byte(strconv.Itoa(len(n))))
		h.Write([]byte{':'})
		h.Write([]byte(n))
	}
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

const (
	maxActions    = 8
	maxActionName = 64 // bytes; a longer advertised name is not selectable
)

// selectableActions lower-cases the first maxActions action names. A name that is overlong, not
// UTF-8, has leading or trailing space (Do trims the requested name, so it could never be called) or
// contains control characters becomes "" (kept so indexes still line up, never selectable) instead
// of being truncated or altered into a name it is not.
func selectableActions(names []string) []string {
	var out []string
	for i, n := range names {
		if i >= maxActions {
			break
		}
		if len(n) > maxActionName || n == "" || strings.TrimSpace(n) != n || !utf8.ValidString(n) || strings.IndexFunc(n, unicode.IsControl) >= 0 {
			n = ""
		}
		out = append(out, strings.ToLower(n))
	}
	return out
}

// shownActions is what the model sees: only the selectable names.
func shownActions(sel []string) []string {
	var out []string
	for _, a := range sel {
		if a != "" {
			out = append(out, a)
		}
	}
	return out
}

// nodeInfo is everything read about one accessible in a handful of calls.
type nodeInfo struct {
	obj        Object
	app        Object // the application a window belongs to; set for windows only
	id         identity
	role       string
	name       string // sanitised for display
	st         states
	ifaces     map[string]bool
	childCount int
	ext        [4]int // window-relative x, y, w, h
	haveExt    bool
	actions    []string // selectableActions of the advertised list
	value      string
	skip       bool  // gone, defunct, offscreen or unreadable: drop it and its subtree
	err        error // fatal transport error (cancellation, dead bus): abort the walk
}

// target is what Do and SetText need to find an element again and notice that it changed.
type target struct {
	obj       Object
	id        identity
	role      string // display only
	name      string // display only
	editable  bool
	focusable bool
}

var interactiveRoles = setOf("push button", "toggle button", "check box", "radio button",
	"check menu item", "radio menu item", "menu item", "tearoff menu item", "menu", "page tab",
	"link", "combo box", "entry", "password text", "spin button", "slider", "text", "terminal",
	"switch", "push button menu", "date editor", "color chooser", "dial", "tree item", "autocomplete")

var contentRoles = setOf("label", "static", "heading", "paragraph", "caption", "title bar", "dialog",
	"alert", "notification", "info bar", "status bar", "progress bar", "level bar", "tool tip",
	"image", "icon", "list item", "table cell", "table column header", "table row header",
	"column header", "row header", "block quote", "footnote", "accelerator label")

var textValueRoles = setOf("entry", "text", "terminal", "spin button", "combo box", "autocomplete")

var numericValueRoles = setOf("slider", "progress bar", "level bar", "dial", "spin button", "scroll bar")

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func roleName(n int) string {
	if n < 0 || n >= len(roleNames) {
		return "unknown"
	}
	return roleNames[n]
}

// clean makes untrusted text one printable line of at most limit runes.
func clean(s string, limit int) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	return truncate(s, limit)
}

func truncate(s string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return string(r[:limit]) + "…"
}

// walker reads one window's subtree under fixed budgets. Every limit is enforced before the call
// that would exceed it, so a hostile or enormous tree costs bounded time and memory.
type walker struct {
	tr          Transport
	truncated   bool // a limit left something out
	maxNodes    int
	maxDepth    int
	maxChildren int
	maxVisits   int
	valueLimit  int
	filter      string // lower-cased
	wantExt     bool
	origin      desktop.Rect // verified window rectangle; empty when geometry is unknown

	visits  int
	seen    map[Object]bool
	out     []desktop.A11yNode
	targets []target
}

const (
	fetchParallelism = 8
	nameLimit        = 200
)

// fetch reads one accessible. Missing optional data (a toolkit without Action, a call that fails)
// degrades the node; only a dead transport or a cancelled context aborts the walk.
func (w *walker) fetch(ctx context.Context, o Object, isRoot bool) nodeInfo {
	info := nodeInfo{obj: o}
	fatal := func(err error) bool {
		if isFatal(err) {
			info.err = err
			info.skip = true
			return true
		}
		if errors.Is(err, errSlowElement) {
			info.skip = true // every further call would wait as long
			return true
		}
		return false
	}
	drop := func(err error) nodeInfo {
		fatal(err)
		info.skip = true
		return info
	}

	body, err := w.tr.Call(ctx, o, ifAccessible, "GetState")
	if err != nil {
		return drop(err)
	}
	bits, err := decodeStates(body)
	if err != nil {
		return drop(err)
	}
	info.st = states(bits)
	if info.st.has(stDefunct) || info.st.has(stStale) || (!isRoot && !info.st.onScreen()) {
		info.skip = true
		return info
	}

	if body, err = w.tr.Call(ctx, o, ifAccessible, "GetRole"); err != nil {
		return drop(err)
	}
	rn, err := decodeUint(body, "role")
	if err != nil {
		return drop(err)
	}
	info.role = roleName(rn)
	info.id.roleNum = rn
	info.id.actionsKey = hashActions(nil)

	// Without the exact name an element cannot be recognised again, so it is not offered.
	v, err := w.tr.Property(ctx, o, ifAccessible, "Name")
	if err != nil {
		return drop(err)
	}
	rawName, ok := asString(v)
	if !ok {
		return drop(malformed("name"))
	}
	info.id.nameHash = hashString(rawName)
	info.name = clean(rawName, nameLimit)

	info.ifaces = map[string]bool{}
	if body, err = w.tr.Call(ctx, o, ifAccessible, "GetInterfaces"); err != nil {
		if fatal(err) {
			return info
		}
	} else if l, err := decodeStrings(body, "interfaces"); err == nil {
		for _, i := range l {
			info.ifaces[i] = true
		}
	}

	if v, err := w.tr.Property(ctx, o, ifAccessible, "ChildCount"); err != nil {
		if fatal(err) {
			return info
		}
	} else if n, ok := asInt(v); ok && n > 0 {
		info.childCount = n
	}

	if w.wantExt || isRoot {
		if info.ifaces[ifComponent] {
			if body, err = w.tr.Call(ctx, o, ifComponent, "GetExtents", coordWindow); err != nil {
				if fatal(err) {
					return info
				}
			} else if e, err := decodeExtents(body); err == nil {
				info.ext, info.haveExt = e, true
			}
		}
	}

	if info.ifaces[ifAction] {
		if body, err = w.tr.Call(ctx, o, ifAction, "GetActions"); err != nil {
			if fatal(err) {
				return info
			}
			info.id.actionsKey = [sha256.Size]byte{} // unreadable: never matches a re-read
		} else if names, err := decodeActionNames(body); err == nil {
			info.actions = selectableActions(names)
			info.id.actionsKey = hashActions(names)
		} else {
			info.id.actionsKey = [sha256.Size]byte{}
		}
	}

	w.readValue(ctx, &info, fatal)
	return info
}

// readValue fills info.value from Text or Value when the role calls for it. Password fields are
// never read.
func (w *walker) readValue(ctx context.Context, info *nodeInfo, fatal func(error) bool) {
	if info.role == "password text" {
		return
	}
	editable := info.st.has(stEditable)
	switch {
	case info.ifaces[ifText] && w.wantsText(info, editable):
		v, err := w.tr.Property(ctx, info.obj, ifText, "CharacterCount")
		if err != nil {
			fatal(err)
			return
		}
		n, ok := asInt(v)
		if !ok || n <= 0 {
			return
		}
		end := n
		if end > w.valueLimit+1 {
			end = w.valueLimit + 1
		}
		body, err := w.tr.Call(ctx, info.obj, ifText, "GetText", int32(0), int32(end))
		if err != nil {
			fatal(err)
			return
		}
		if s, err := decodeString(body, "text"); err == nil {
			info.value = clean(s, w.valueLimit)
		}
	case info.ifaces[ifValue] && numericValueRoles[info.role]:
		v, err := w.tr.Property(ctx, info.obj, ifValue, "CurrentValue")
		if err != nil {
			fatal(err)
			return
		}
		if f, ok := asFloat(v); ok {
			info.value = strconv.FormatFloat(f, 'g', 6, 64)
		}
	}
}

func (w *walker) wantsText(info *nodeInfo, editable bool) bool {
	if strings.HasPrefix(info.role, "document") {
		return editable
	}
	return editable || textValueRoles[info.role] || (info.name == "" && contentRoles[info.role])
}

func (w *walker) interesting(n *nodeInfo) bool {
	switch {
	case len(n.actions) > 0, n.st.has(stEditable), n.st.has(stSelectable), n.st.has(stFocused):
		return true
	case interactiveRoles[n.role]:
		return true
	case contentRoles[n.role]:
		return n.name != "" || n.value != ""
	}
	return false
}

func (w *walker) matches(n *nodeInfo) bool {
	if w.filter == "" {
		return true
	}
	return strings.Contains(strings.ToLower(n.name), w.filter) ||
		strings.Contains(strings.ToLower(n.role), w.filter) ||
		strings.Contains(strings.ToLower(n.value), w.filter)
}

// bounds converts window-relative extents to desktop logical coordinates, clipped to the window.
// It returns an empty Rect when geometry is unverified or the node is outside the window.
func (w *walker) bounds(n *nodeInfo) desktop.Rect {
	if w.origin.Empty() || !n.haveExt || n.ext[2] <= 0 || n.ext[3] <= 0 {
		return desktop.Rect{}
	}
	x0 := w.origin.X + float64(n.ext[0])
	y0 := w.origin.Y + float64(n.ext[1])
	x1 := x0 + float64(n.ext[2])
	y1 := y0 + float64(n.ext[3])
	x0, y0 = max(x0, w.origin.X), max(y0, w.origin.Y)
	x1, y1 = min(x1, w.origin.X+w.origin.W), min(y1, w.origin.Y+w.origin.H)
	if x1 <= x0 || y1 <= y0 {
		return desktop.Rect{}
	}
	return desktop.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// visit emits n when it is worth showing, then walks its children depth-first. Pruned ancestors
// vanish but their descendants keep Depth and attach to the nearest emitted ancestor.
func (w *walker) visit(ctx context.Context, n *nodeInfo, depth, parent int) error {
	ref := parent
	if depth == 0 || (w.interesting(n) && w.matches(n)) {
		ref = len(w.out)
		value := n.value
		if value == n.name {
			value = ""
		}
		w.out = append(w.out, desktop.A11yNode{
			Ref:     ref,
			Parent:  parent,
			Depth:   depth,
			Role:    n.role,
			Name:    n.name,
			Value:   value,
			States:  n.st.labels(),
			Actions: shownActions(n.actions),
			Bounds:  w.bounds(n),
		})
		w.targets = append(w.targets, target{
			obj:       n.obj,
			id:        n.id,
			role:      n.role,
			name:      n.name,
			editable:  n.ifaces[ifEditable] && n.st.has(stEditable),
			focusable: n.ifaces[ifComponent] && n.st.has(stFocusable),
		})
	}
	if n.childCount <= 0 {
		return nil
	}
	if len(w.out) >= w.maxNodes || depth >= w.maxDepth || w.visits >= w.maxVisits {
		w.truncated = true
		return nil
	}
	if n.childCount > w.maxChildren {
		w.truncated = true
	}

	kids, err := w.children(ctx, n.obj, n.childCount, w.maxChildren, false)
	if err != nil {
		return err
	}
	fresh := kids[:0]
	for _, k := range kids {
		if w.seen[k] {
			continue
		}
		if w.visits+len(fresh) >= w.maxVisits {
			w.truncated = true
			break
		}
		w.seen[k] = true
		fresh = append(fresh, k)
	}
	w.visits += len(fresh)

	infos := make([]nodeInfo, len(fresh))
	sem := make(chan struct{}, fetchParallelism)
	var wg sync.WaitGroup
	for i := range fresh {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			infos[i] = w.fetch(ctx, fresh[i], false)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	for i := range infos {
		if infos[i].err != nil {
			return infos[i].err
		}
	}
	for i := range infos {
		if infos[i].skip {
			continue
		}
		if len(w.out) >= w.maxNodes {
			w.truncated = true
			return nil
		}
		if err := w.visit(ctx, &infos[i], depth+1, ref); err != nil {
			return err
		}
	}
	return nil
}

// children lists o's children, at most limit. count is the child count the object reports; above
// limit the list is read by index so the application never serialises thousands of references for
// us. Strict callers (the registry, applications, windows) get every error; in-tree callers drop
// what cannot be read and keep what can.
func (w *walker) children(ctx context.Context, o Object, count, limit int, strict bool) ([]Object, error) {
	if count > limit {
		kids := make([]Object, 0, limit)
		for i := 0; i < limit; i++ {
			body, err := w.tr.Call(ctx, o, ifAccessible, "GetChildAtIndex", int32(i))
			if err != nil {
				if strict || isFatal(err) {
					return nil, err
				}
				break
			}
			v, err := single(body, "child")
			if err == nil {
				var kid Object
				if kid, err = decodeObject(v); err == nil {
					kids = append(kids, kid)
				}
			}
			if err != nil && strict {
				return nil, err
			}
		}
		return kids, nil
	}
	body, err := w.tr.Call(ctx, o, ifAccessible, "GetChildren")
	if err != nil {
		if strict || isFatal(err) {
			return nil, err
		}
		return nil, nil
	}
	kids, err := decodeObjects(body, strict)
	if err != nil {
		if strict {
			return nil, err
		}
		return nil, nil
	}
	if len(kids) > limit {
		kids = kids[:limit]
	}
	return kids, nil
}
