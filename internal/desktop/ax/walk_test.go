package ax

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestSnapshotForm(t *testing.T) {
	f := form()
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	if s.App != "com.example.mail" || s.Window != "Form" || s.PID != appPID || s.ID == "" {
		t.Fatalf("%+v", s)
	}
	if r := s.Nodes[0]; r.Role != "frame" || r.Parent != -1 || r.Bounds != winRect {
		t.Fatalf("root %+v", r)
	}
	b := find(t, s, "Send")
	if b.Role != "push button" || !slices.Equal(b.Actions, []string{"click", "show menu"}) || b.Parent != 0 || b.Depth != 1 {
		t.Fatalf("%+v", b)
	}
	if e := find(t, s, "To"); e.Role != "entry" || e.Value != "ana@example.com" || !slices.Equal(e.States, []string{"focusable", "editable"}) {
		t.Fatalf("%+v", e)
	}
	if l := find(t, s, "Status"); l.Role != "label" || l.Value != "" {
		t.Fatalf("%+v", l)
	}
	if c := find(t, s, "Copy me"); c.Role != "check box" || !slices.Equal(c.States, []string{"checked"}) || c.Value != "" {
		t.Fatalf("%+v", c)
	}
}

// A password is not read, not shown and not walked into, however the element says it is one.
func TestProtectedTextIsNeverRead(t *testing.T) {
	for name, mark := range map[string]func(n *node){
		"subrole":            func(n *node) { n.subrole = roleSecure },
		"role":               func(n *node) { n.subrole, n.role = "", roleSecure },
		"protected content":  func(n *node) { n.subrole, n.protected = "", true },
		"no answer about it": func(n *node) { n.subrole, n.secureKnown = "", false },
	} {
		t.Run(name, func(t *testing.T) {
			f := form()
			mark(f.nodes[6])
			s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
			if slices.Contains(f.valued, 6) || slices.Contains(f.valued, 7) {
				t.Fatalf("the value of a protected field was read: %v", f.valued)
			}
			p := find(t, s, "Password")
			if p.Value != "" {
				t.Fatalf("%+v", p)
			}
			for _, n := range s.Nodes {
				if strings.Contains(n.Name+n.Value, "hunter2") {
					t.Fatalf("leaked: %+v", n)
				}
			}
		})
	}
}

// A field that turns into a password field between the two reads shows nothing.
func TestFieldBecomesProtected(t *testing.T) {
	f := form()
	f.nodes[3].err = map[string]error{"value": errProtected}
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	if e := find(t, s, "To"); e.Value != "" {
		t.Fatalf("%+v", e)
	}
}

func TestScrolledAwayIsPruned(t *testing.T) {
	f := form()
	area := desktop.Rect{X: 100, Y: 300, W: 800, H: 100}
	f.add(1, 20, node{attrs: attrs{role: roleScrollArea, bounds: area}})
	f.add(20, 21, button("Visible", at(110, 310)))
	f.add(20, 22, button("Below", at(110, 500))) // inside the window, outside the scroll area
	f.add(20, 23, node{attrs: attrs{role: "AXGroup"}})
	f.add(23, 24, button("In a group without a size", at(110, 340)))
	f.add(20, 25, button("Cut", desktop.Rect{X: 110, Y: 390, W: 80, H: 40}))
	f.add(1, 26, button("Outside", at(2000, 2000)))
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	if !has(s, "Visible") || !has(s, "In a group without a size") || has(s, "Below") || has(s, "Outside") {
		t.Fatalf("%+v", s.Nodes)
	}
	if b := find(t, s, "Cut").Bounds; b != (desktop.Rect{X: 110, Y: 390, W: 80, H: 10}) {
		t.Fatalf("not clipped: %+v", b)
	}
}

func TestTableListsVisibleRows(t *testing.T) {
	f := form()
	f.add(1, 20, node{attrs: attrs{role: "AXTable", bounds: winRect}})
	row := node{attrs: attrs{role: roleRow, bounds: at(110, 200), selected: yes, disclosing: no},
		settable: map[string]bool{attrSelected: true, attrDisclosing: true}}
	f.add(0, 21, row)
	f.add(21, 22, node{attrs: attrs{role: "AXStaticText", bounds: at(110, 200)}, val: value{text: "Row 900"}, hasVal: true})
	f.add(20, 23, button("Row 1", at(110, 200)))
	f.nodes[20].kids[attrVisibleRows] = []int{21}
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	if !has(s, "Row 900") || has(s, "Row 1") {
		t.Fatalf("%+v", s.Nodes)
	}
	r := s.Nodes[find(t, s, "Row 900").Parent]
	if r.Role != "table row" || !slices.Equal(r.Actions, []string{"select", "expand"}) ||
		!slices.Equal(r.States, []string{"selectable", "selected", "collapsed"}) {
		t.Fatalf("%+v", r)
	}
}

// A closed menu stays out; an open one is shown although it reaches outside the window.
func TestMenuBar(t *testing.T) {
	mk := func() *fakeAX {
		f := form()
		f.add(0, 30, node{attrs: attrs{role: "AXMenuBar", bounds: desktop.Rect{W: 1440, H: 24}}})
		f.add(30, 31, node{attrs: attrs{role: roleMenuBarItem, title: "File", bounds: at(20, 0)}, acts: []string{"AXPress"}})
		f.add(31, 32, node{attrs: attrs{role: roleMenu}})
		f.add(32, 33, node{attrs: attrs{role: "AXMenuItem", title: "Open…"}, acts: []string{"AXPress"}})
		f.add(32, 34, node{attrs: attrs{role: "AXMenuItem", enabled: no}}) // a separator
		f.bar = 30
		return f
	}
	f := mk()
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	if !has(s, "File") || has(s, "Open…") || !has(s, "Send") {
		t.Fatalf("closed: %+v", s.Nodes)
	}
	f = mk()
	f.nodes[31].selected = yes
	f.nodes[32].bounds = desktop.Rect{X: 20, Y: 24, W: 200, H: 300}
	f.nodes[33].bounds = at(20, 30)
	g := start(t, f, Config{})
	s = snap(t, g, desktop.A11yQuery{})
	it := find(t, s, "Open…")
	if it.Role != "menu item" || it.Bounds != at(20, 30) {
		t.Fatalf("open: %+v", s.Nodes)
	}
	for _, n := range s.Nodes {
		if n.Role == "menu item" && n.Name == "" {
			t.Fatalf("separator shown: %+v", n)
		}
	}
	if err := g.Do(ctxBG, s.ID, it.Ref, "click"); err != nil {
		t.Fatal(err)
	}
	// Room is kept for an open menu when the window alone would fill the snapshot.
	for i := 100; i < 190; i++ {
		f.add(1, i, button("Filler", at(110, 60)))
	}
	if s = snap(t, g, desktop.A11yQuery{MaxNodes: 20}); !has(s, "Open…") || len(s.Nodes) > 20 {
		t.Fatalf("%d nodes, menu item shown: %v", len(s.Nodes), has(s, "Open…"))
	}
}

func TestLimits(t *testing.T) {
	f := form()
	for i := 100; i < 400; i++ {
		f.add(1, i, button("Filler", at(110, 60)))
	}
	g := start(t, f, Config{})
	if s := snap(t, g, desktop.A11yQuery{MaxNodes: 10}); len(s.Nodes) != 10 {
		t.Fatalf("%d nodes", len(s.Nodes))
	}
	if s := snap(t, g, desktop.A11yQuery{}); len(s.Nodes) > maxChildren+1 {
		t.Fatalf("%d nodes from %d children", len(s.Nodes), maxChildren)
	}
	// A chain deeper than the limit ends; a cycle does too.
	f.nodes[2].kids = map[string][]int{attrChildren: {1}}
	if s := snap(t, g, desktop.A11yQuery{MaxNodes: hardMaxNodes * 10}); len(s.Nodes) > hardMaxNodes {
		t.Fatalf("%d nodes", len(s.Nodes))
	}
}

func TestFilter(t *testing.T) {
	g := start(t, form(), Config{})
	for q, want := range map[string]string{"sEnd": "Send", "ana@": "To", "check": "Copy me"} {
		s := snap(t, g, desktop.A11yQuery{Filter: q})
		if len(s.Nodes) != 2 || s.Nodes[1].Name != want {
			t.Errorf("%q: %+v", q, s.Nodes)
		}
	}
	if s := snap(t, g, desktop.A11yQuery{Filter: "hunter2"}); len(s.Nodes) != 1 {
		t.Fatalf("the filter tells what a password is: %+v", s.Nodes)
	}
}

func TestNames(t *testing.T) {
	f := form()
	f.add(0, 50, node{attrs: attrs{role: "AXStaticText"}, val: value{text: "Subject:"}, hasVal: true})
	n := field("", "", at(110, 210))
	n.placeholder, n.label = "Placeholder", 50
	f.add(1, 20, n)
	n = field("", "", at(110, 230))
	n.placeholder = "Search"
	f.add(1, 21, n)
	n = button("", at(110, 250))
	n.subrole, n.roleDesc = "AXCloseButton", "close button"
	f.add(1, 22, n)
	// A label that is itself protected gives no name away.
	f.add(0, 51, node{attrs: attrs{role: "AXStaticText", protected: true}, val: value{text: "secret label"}, hasVal: true})
	n = button("", at(110, 270))
	n.help, n.label = "Tooltip", 51
	f.add(1, 23, n)
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	for _, want := range []string{"Subject:", "Search", "close button", "Tooltip"} {
		if !has(s, want) {
			t.Errorf("no %q in %+v", want, s.Nodes)
		}
	}
}

// Optional reads that fail grant nothing and lose only what they were about.
func TestFailedReadsGrantNothing(t *testing.T) {
	f := form()
	f.nodes[3].err = map[string]error{"settable": errBoom}
	f.nodes[2].err = map[string]error{"actions": errBoom}
	f.nodes[5].err = map[string]error{"attrs": errGone}
	s := snap(t, start(t, f, Config{}), desktop.A11yQuery{})
	if e := find(t, s, "To"); !slices.Equal(e.States, []string{"editable", "read-only"}) {
		t.Fatalf("%+v", e)
	}
	if b := find(t, s, "Send"); len(b.Actions) != 0 {
		t.Fatalf("%+v", b)
	}
	if has(s, "Copy me") {
		t.Fatal("a vanished element is listed")
	}
}

// One missed answer is forgiven; an application that keeps missing them ends the walk instead of
// costing a timeout per element.
func TestStuckApplicationEndsTheWalk(t *testing.T) {
	f := form()
	f.nodes[2].err = map[string]error{"attrs": errBusy}
	g := start(t, f, Config{})
	if s := snap(t, g, desktop.A11yQuery{}); !has(s, "To") {
		t.Fatalf("%+v", s.Nodes)
	}
	for i := 3; i <= 6; i++ {
		f.nodes[i].err = map[string]error{"attrs": errBusy}
	}
	reads := 0
	f.onRead = func(int) { reads++ }
	if _, err := g.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, errBusy) {
		t.Fatalf("%v", err)
	}
	if reads > 4 {
		t.Fatalf("%d reads of a stuck application", reads)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"  a\n\tb  ": "a b", "a\u200bb\u202ec": "abc", "abcdefgh": "abcd…", "ab cdef": "ab c…", "abcde": "abcde",
	} {
		if got := clean(in, 5); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	if clean("x", 0) != "" {
		t.Error("limit 0")
	}
	if got := clean(strings.Repeat("é", 5000), nameLimit); utf8.RuneCountInString(got) != nameLimit {
		t.Errorf("%d runes", utf8.RuneCountInString(got))
	}
}
