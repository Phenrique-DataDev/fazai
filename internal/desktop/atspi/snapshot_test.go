//go:build linux

package atspi

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

var ctxBG = context.Background()

func find(t *testing.T, s desktop.A11ySnapshot, name string) desktop.A11yNode {
	t.Helper()
	for _, n := range s.Nodes {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("no node named %q in %+v", name, s.Nodes)
	return desktop.A11yNode{}
}

func hasNode(s desktop.A11ySnapshot, name string) bool {
	for _, n := range s.Nodes {
		if n.Name == name {
			return true
		}
	}
	return false
}

// demo builds a small form: window > [panel > OK], Name entry, Hello label. The compositor puts
// the window at 100,200 with the same size as the window's own extents.
func demo() (*fakeBus, *stubWindows, map[string]*fnode) {
	bus := newFakeBus()
	app := bus.app(":1.10", 1001, "demo")
	win := bus.window(app, "/w", "Demo — Form", 800, 600).state(stActive)
	panel := bus.child(win, "/panel", rPanel, "")
	ok := bus.child(panel, "/ok", rButton, "OK").actions("click").extents(10, 20, 80, 30)
	entry := bus.child(win, "/name", rEntry, "Name").editable().extents(100, 50, 200, 24).focusable()
	entry.text = "Ada"
	lbl := bus.child(win, "/lbl", rLabel, "Hello")
	w := &stubWindows{list: []desktop.Window{{
		ID: "niri:1", PID: 1001, Title: "Demo — Form", Focused: true,
		Bounds: desktop.Rect{X: 100, Y: 200, W: 800, H: 600},
	}}}
	w.focused = &w.list[0]
	return bus, w, map[string]*fnode{"app": app, "win": win, "panel": panel, "ok": ok, "entry": entry, "lbl": lbl}
}

func TestSnapshotFocusedWindow(t *testing.T) {
	bus, w, _ := demo()
	b, _ := backendFor(bus, w, nil)

	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if snap.ID == "" || snap.App != "demo" || snap.Window != "Demo — Form" || snap.PID != 1001 {
		t.Fatalf("header = %+v", snap)
	}
	// The unnamed panel is pruned; OK keeps its depth but attaches to the window.
	want := []desktop.A11yNode{
		{Ref: 0, Parent: -1, Depth: 0, Role: "frame", Name: "Demo — Form", States: []string{"active"},
			Bounds: desktop.Rect{X: 100, Y: 200, W: 800, H: 600}},
		{Ref: 1, Parent: 0, Depth: 2, Role: "push button", Name: "OK", Actions: []string{"click"},
			Bounds: desktop.Rect{X: 110, Y: 220, W: 80, H: 30}},
		{Ref: 2, Parent: 0, Depth: 1, Role: "entry", Name: "Name", Value: "Ada", States: []string{"focusable", "editable"},
			Bounds: desktop.Rect{X: 200, Y: 250, W: 200, H: 24}},
		{Ref: 3, Parent: 0, Depth: 1, Role: "label", Name: "Hello"},
	}
	if len(snap.Nodes) != len(want) {
		t.Fatalf("nodes = %+v", snap.Nodes)
	}
	for i := range want {
		g, e := snap.Nodes[i], want[i]
		if g.Ref != e.Ref || g.Parent != e.Parent || g.Depth != e.Depth || g.Role != e.Role ||
			g.Name != e.Name || g.Value != e.Value || g.Bounds != e.Bounds ||
			!slices.Equal(g.States, e.States) || !slices.Equal(g.Actions, e.Actions) {
			t.Errorf("node %d = %+v, want %+v", i, g, e)
		}
	}
}

func TestSnapshotExplicitPIDWithoutWindows(t *testing.T) {
	bus, _, _ := demo()
	other := bus.app(":1.11", 2002, "other")
	win := bus.window(other, "/w", "Other", 300, 200)
	bus.child(win, "/go", rButton, "Go").actions("press").extents(1, 1, 20, 20)
	b, _ := backendFor(bus, nil, nil)

	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{PID: 2002})
	if err != nil {
		t.Fatal(err)
	}
	if snap.App != "other" || snap.Window != "Other" || snap.PID != 2002 || len(snap.Nodes) != 2 {
		t.Fatalf("snapshot = %+v", snap)
	}
	for _, n := range snap.Nodes {
		if !n.Bounds.Empty() {
			t.Errorf("%q has bounds %v without a window source", n.Name, n.Bounds)
		}
	}
}

func TestSnapshotArguments(t *testing.T) {
	bus, w, _ := demo()
	b, dials := backendFor(bus, w, nil)
	for name, q := range map[string]desktop.A11yQuery{
		"negative pid":   {PID: -1},
		"negative nodes": {MaxNodes: -1},
	} {
		if _, err := b.Snapshot(ctxBG, q); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if *dials != 0 {
		t.Errorf("bad arguments dialed the bus %d times", *dials)
	}

	nb, _ := backendFor(bus, nil, nil)
	if _, err := nb.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "pass a pid") {
		t.Errorf("focused without a window source: %v", err)
	}
	w.focused = nil
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "no window has focus") {
		t.Errorf("no focus: %v", err)
	}
	w.focused = &desktop.Window{Title: "x"}
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "process id") {
		t.Errorf("focused window without pid: %v", err)
	}
	w.err = errors.New("niri down")
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "niri down") {
		t.Errorf("window source error: %v", err)
	}
}

func TestSnapshotNoAppForPID(t *testing.T) {
	bus, w, _ := demo()
	bus.pidEr[":1.10"] = errors.New("denied")
	b, _ := backendFor(bus, w, nil)
	_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err == nil || !strings.Contains(err.Error(), "--force-renderer-accessibility") {
		t.Fatalf("err = %v", err)
	}
}

func TestPruneHiddenAndDefunct(t *testing.T) {
	bus, w, n := demo()
	hiddenPanel := bus.child(n["win"], "/hp", rPanel, "").hidden()
	bus.child(hiddenPanel, "/hb", rButton, "Hidden child").actions("click")
	bus.child(n["win"], "/dead", rButton, "Dead").actions("click").state(stDefunct)
	bus.child(n["win"], "/stale", rButton, "Stale").actions("click").state(stStale)
	b, _ := backendFor(bus, w, nil)

	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Hidden child", "Dead", "Stale"} {
		if hasNode(snap, name) {
			t.Errorf("%q should be pruned", name)
		}
	}
	if !hasNode(snap, "OK") {
		t.Error("visible button missing")
	}
}

func TestSnapshotLimits(t *testing.T) {
	build := func() (*fakeBus, *stubWindows, *fnode) {
		bus := newFakeBus()
		app := bus.app(":1.1", 5, "many")
		win := bus.window(app, "/w", "Many", 100, 100).state(stActive)
		for i := 0; i < 10; i++ {
			bus.child(win, "/b"+string(rune('a'+i)), rButton, "B"+string(rune('a'+i))).actions("click")
		}
		return bus, &stubWindows{focused: &desktop.Window{PID: 5, Title: "Many"}}, win
	}

	t.Run("query max nodes", func(t *testing.T) {
		bus, w, _ := build()
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{MaxNodes: 4})
		if err != nil || len(snap.Nodes) != 4 {
			t.Fatalf("err=%v nodes=%d", err, len(snap.Nodes))
		}
	})
	t.Run("config max nodes", func(t *testing.T) {
		bus, w, _ := build()
		b, _ := backendFor(bus, w, func(c *Config) { c.MaxNodes = 3 })
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil || len(snap.Nodes) != 3 {
			t.Fatalf("err=%v nodes=%d", err, len(snap.Nodes))
		}
	})
	t.Run("query cannot exceed hard cap", func(t *testing.T) {
		bus, w, _ := build()
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{MaxNodes: 1 << 30})
		if err != nil || len(snap.Nodes) != 11 {
			t.Fatalf("err=%v nodes=%d", err, len(snap.Nodes))
		}
	})
	t.Run("max children reads by index", func(t *testing.T) {
		bus, w, _ := build()
		b, _ := backendFor(bus, w, func(c *Config) { c.MaxChildren = 2 })
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil || len(snap.Nodes) != 3 {
			t.Fatalf("err=%v nodes=%d", err, len(snap.Nodes))
		}
		if got := bus.calls("/w org.a11y.atspi.Accessible.GetChildAtIndex"); got != 2 {
			t.Errorf("GetChildAtIndex calls = %d, want 2", got)
		}
		if got := bus.calls("/w org.a11y.atspi.Accessible.GetChildren"); got != 0 {
			t.Errorf("GetChildren on the wide node = %d, want 0", got)
		}
	})
	t.Run("max visits", func(t *testing.T) {
		bus, w, _ := build()
		b, _ := backendFor(bus, w, func(c *Config) { c.MaxVisits = 3 })
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil || len(snap.Nodes) != 4 {
			t.Fatalf("err=%v nodes=%d", err, len(snap.Nodes))
		}
		// One GetState for the window listing plus at most three visited children.
		if got := bus.calls("GetState"); got > 4 {
			t.Errorf("GetState calls = %d, want <= 4", got)
		}
	})
	t.Run("max depth", func(t *testing.T) {
		bus, w, win := build()
		deep := win
		for i := 0; i < 5; i++ {
			deep = bus.child(deep, "/d"+string(rune('0'+i)), rPanel, "")
		}
		bus.child(deep, "/deep", rButton, "Deep").actions("click")
		b, _ := backendFor(bus, w, func(c *Config) { c.MaxDepth = 3 })
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{MaxNodes: 100})
		if err != nil {
			t.Fatal(err)
		}
		if hasNode(snap, "Deep") {
			t.Error("node below MaxDepth was read")
		}
		b2, _ := backendFor(bus, w, nil)
		snap, err = b2.Snapshot(ctxBG, desktop.A11yQuery{MaxNodes: 100})
		if err != nil || !hasNode(snap, "Deep") {
			t.Errorf("default depth should reach it: err=%v", err)
		}
	})
}

func TestFilterKeepsParents(t *testing.T) {
	bus, w, _ := demo()
	b, _ := backendFor(bus, w, nil)
	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{Filter: " OK "})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Nodes) != 2 || snap.Nodes[1].Name != "OK" || snap.Nodes[1].Parent != 0 || snap.Nodes[1].Ref != 1 {
		t.Fatalf("filtered = %+v", snap.Nodes)
	}
	snap, err = b.Snapshot(ctxBG, desktop.A11yQuery{Filter: "ENTRY"}) // matches the role
	if err != nil || len(snap.Nodes) != 2 || snap.Nodes[1].Name != "Name" {
		t.Fatalf("role filter = %+v err=%v", snap.Nodes, err)
	}
	snap, err = b.Snapshot(ctxBG, desktop.A11yQuery{Filter: "ada"}) // matches the value
	if err != nil || len(snap.Nodes) != 2 || snap.Nodes[1].Name != "Name" {
		t.Fatalf("value filter = %+v err=%v", snap.Nodes, err)
	}
}

func TestCycleTerminates(t *testing.T) {
	bus, w, n := demo()
	n["panel"].kids = append(n["panel"].kids, n["win"].obj, n["panel"].obj)
	b, _ := backendFor(bus, w, nil)
	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil || len(snap.Nodes) != 4 {
		t.Fatalf("err=%v nodes=%d", err, len(snap.Nodes))
	}
}

func TestWindowSelection(t *testing.T) {
	bus := newFakeBus()
	app := bus.app(":1.1", 9, "multi")
	a := bus.window(app, "/a", "A", 100, 100)
	bus.child(a, "/a1", rButton, "InA").actions("click")
	bb := bus.window(app, "/b", "B", 100, 100).state(stActive)
	bus.child(bb, "/b1", rButton, "InB").actions("click")
	hidden := bus.window(app, "/c", "C", 100, 100).hidden()
	bus.child(hidden, "/c1", rButton, "InC").actions("click")

	b, _ := backendFor(bus, &stubWindows{focused: &desktop.Window{PID: 9, Title: "A"}}, nil)
	if s, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err != nil || s.Window != "A" {
		t.Fatalf("title match: %+v err=%v", s, err)
	}
	b, _ = backendFor(bus, &stubWindows{focused: &desktop.Window{PID: 9, Title: "no such"}}, nil)
	if s, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err != nil || s.Window != "B" {
		t.Fatalf("active fallback: %+v err=%v", s, err)
	}
	b, _ = backendFor(bus, nil, nil)
	if s, err := b.Snapshot(ctxBG, desktop.A11yQuery{PID: 9}); err != nil || s.Window != "B" {
		t.Fatalf("explicit pid picks the active window: %+v err=%v", s, err)
	}
}

func TestGeometry(t *testing.T) {
	bounds := func(t *testing.T, mut func(win *fnode, w *stubWindows)) desktop.Rect {
		t.Helper()
		bus := newFakeBus()
		app := bus.app(":1.1", 7, "app")
		win := bus.window(app, "/w", "T", 800, 600).state(stActive)
		bus.child(win, "/b", rButton, "Go").actions("click").extents(10, 20, 80, 30)
		w := &stubWindows{list: []desktop.Window{{ID: "1", PID: 7, Title: "T",
			Bounds: desktop.Rect{X: 100, Y: 200, W: 800, H: 600}}}}
		w.focused = &w.list[0]
		if mut != nil {
			mut(win, w)
		}
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil {
			t.Fatal(err)
		}
		return find(t, snap, "Go").Bounds
	}

	if got := bounds(t, nil); got != (desktop.Rect{X: 110, Y: 220, W: 80, H: 30}) {
		t.Errorf("verified geometry = %v", got)
	}
	cases := []struct {
		name string
		mut  func(win *fnode, w *stubWindows)
		want desktop.Rect
	}{
		{"within tolerance", func(win *fnode, w *stubWindows) { win.ext[2], win.ext[3] = 810, 590 },
			desktop.Rect{X: 110, Y: 220, W: 80, H: 30}},
		{"two compositor windows with the same title", func(win *fnode, w *stubWindows) {
			w.list = append(w.list, desktop.Window{ID: "2", PID: 7, Title: "T", Bounds: desktop.Rect{X: 0, Y: 0, W: 800, H: 600}})
		}, desktop.Rect{}},
		{"root not at the origin", func(win *fnode, w *stubWindows) { win.ext[0] = 40 }, desktop.Rect{}},
		{"root size differs", func(win *fnode, w *stubWindows) { win.ext[2], win.ext[3] = 400, 300 }, desktop.Rect{}},
		{"window not visible", func(win *fnode, w *stubWindows) { w.list[0].Bounds = desktop.Rect{} }, desktop.Rect{}},
		{"title differs among several windows", func(win *fnode, w *stubWindows) {
			w.list[0].Title = "other"
			w.list = append(w.list, desktop.Window{ID: "2", PID: 7, Title: "another", Bounds: desktop.Rect{W: 800, H: 600}})
		}, desktop.Rect{}},
		{"title differs but the window is the only one", func(win *fnode, w *stubWindows) { w.list[0].Title = "other" },
			desktop.Rect{X: 110, Y: 220, W: 80, H: 30}},
		{"no extents on the window", func(win *fnode, w *stubWindows) {
			win.ifaces = []string{ifAccessible}
		}, desktop.Rect{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := bounds(t, c.mut); got != c.want {
				t.Errorf("bounds = %v, want %v", got, c.want)
			}
		})
	}
}

func TestGeometryClipsAndDropsOffscreen(t *testing.T) {
	bus, w, n := demo()
	bus.child(n["win"], "/edge", rButton, "Edge").actions("click").extents(780, 580, 100, 100)
	bus.child(n["win"], "/out", rButton, "Out").actions("click").extents(900, 0, 50, 50)
	bus.child(n["win"], "/zero", rButton, "Zero").actions("click").extents(5, 5, 0, 0)
	b, _ := backendFor(bus, w, nil)
	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if got := find(t, snap, "Edge").Bounds; got != (desktop.Rect{X: 880, Y: 780, W: 20, H: 20}) {
		t.Errorf("clipped = %v", got)
	}
	if got := find(t, snap, "Out").Bounds; !got.Empty() {
		t.Errorf("offscreen = %v", got)
	}
	if got := find(t, snap, "Zero").Bounds; !got.Empty() {
		t.Errorf("zero size = %v", got)
	}
}

func TestNoContentHints(t *testing.T) {
	for _, c := range []struct {
		toolkit, want string
	}{
		{"Chromium", "--force-renderer-accessibility"},
		{"Electron", "--force-renderer-accessibility"},
		{"gtk", "screenshots"},
	} {
		bus := newFakeBus()
		app := bus.app(":1.1", 3, "app")
		app.toolkit = c.toolkit
		bus.window(app, "/w", "Empty", 100, 100)
		b, _ := backendFor(bus, &stubWindows{focused: &desktop.Window{PID: 3, Title: "Empty"}}, nil)
		_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if !errors.Is(err, ErrNoContent) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("toolkit %s: err = %v", c.toolkit, err)
		}
	}

	bus := newFakeBus()
	bus.app(":1.1", 3, "app").toolkit = "Chromium"
	b, _ := backendFor(bus, &stubWindows{focused: &desktop.Window{PID: 3}}, nil)
	_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if !errors.Is(err, ErrNoContent) || !strings.Contains(err.Error(), "--force-renderer-accessibility") {
		t.Errorf("no windows at all: %v", err)
	}
}

func TestValuesAreBoundedAndPasswordsUnread(t *testing.T) {
	bus, w, n := demo()
	long := bus.child(n["win"], "/long", rEntry, "Long").editable()
	long.text = strings.Repeat("é", 500)
	pw := bus.child(n["win"], "/pw", rPassword, "Secret").editable()
	pw.text = "hunter2"
	sl := bus.child(n["win"], "/sl", rSlider, "Volume")
	sl.addIface(ifValue)
	sl.value = 0.5
	doc := bus.child(n["win"], "/doc", rDocument, "Page").withText(strings.Repeat("x", 100))
	_ = doc
	b, _ := backendFor(bus, w, func(c *Config) { c.ValueLimit = 10 })
	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if v := find(t, snap, "Long").Value; utf8.RuneCountInString(v) != 11 || !strings.HasSuffix(v, "…") {
		t.Errorf("long value = %q", v)
	}
	if v := find(t, snap, "Secret").Value; v != "" {
		t.Errorf("password value = %q", v)
	}
	if got := bus.calls("/pw org.a11y.atspi.Text"); got != 0 {
		t.Errorf("password text was requested %d times", got)
	}
	if v := find(t, snap, "Volume").Value; v != "0.5" {
		t.Errorf("slider value = %q", v)
	}
	if got := bus.calls("/doc org.a11y.atspi.Text"); got != 0 {
		t.Errorf("read-only document text was requested %d times", got)
	}
}

func TestHostileTextIsCleaned(t *testing.T) {
	bus, w, n := demo()
	bus.child(n["win"], "/evil", rButton, "A\nB\x00\x1b[31m\t "+strings.Repeat("x", 1000)+"\xff").actions("click")
	b, _ := backendFor(bus, w, nil)
	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, nd := range snap.Nodes {
		if strings.HasPrefix(nd.Name, "A B") {
			got = nd.Name
		}
	}
	if got == "" || strings.ContainsAny(got, "\n\x00\x1b\t") || !utf8.ValidString(got) || utf8.RuneCountInString(got) > nameLimit+1 {
		t.Errorf("name = %q", got)
	}
}

func TestMalformedReplies(t *testing.T) {
	t.Run("garbage child list", func(t *testing.T) {
		bus, w, n := demo()
		n["win"].rawKids = "garbage"
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil || len(snap.Nodes) != 1 {
			t.Fatalf("err=%v nodes=%+v", err, snap.Nodes)
		}
	})
	t.Run("bad state words skip the node", func(t *testing.T) {
		bus, w, n := demo()
		n["lbl"].rawState = []uint32{1, 2, 3}
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil || hasNode(snap, "Hello") || !hasNode(snap, "OK") {
			t.Fatalf("err=%v nodes=%+v", err, snap.Nodes)
		}
	})
	t.Run("a failing sibling does not hide the others", func(t *testing.T) {
		bus, w, _ := demo()
		bus.errs["/name org.a11y.atspi.Accessible.GetRole"] = errors.New("app bug")
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil || hasNode(snap, "Name") || !hasNode(snap, "Hello") {
			t.Fatalf("err=%v nodes=%+v", err, snap.Nodes)
		}
	})
	t.Run("decoders", func(t *testing.T) {
		if _, err := decodeObjects([]any{[][]any{{"a"}}}, false); err != nil {
			t.Errorf("a bad child must be skipped, not fail the list: %v", err)
		}
		if _, err := decodeObjects([]any{[][]any{{"a"}}}, true); !errors.Is(err, ErrMalformed) {
			t.Errorf("a bad item in a strict list must fail it: %v", err)
		}
		if _, err := decodeObjects(nil, false); !errors.Is(err, ErrMalformed) {
			t.Errorf("empty body: %v", err)
		}
		if _, err := decodeStates([]any{[]uint32{1, 2, 3}}); !errors.Is(err, ErrMalformed) {
			t.Errorf("three state words: %v", err)
		}
		if _, err := decodeExtents([]any{[]any{int32(1), int32(2)}}); !errors.Is(err, ErrMalformed) {
			t.Errorf("short extents: %v", err)
		}
		if _, err := decodeExtents([]any{[]any{int32(1), int32(2), "x", int32(4)}}); !errors.Is(err, ErrMalformed) {
			t.Errorf("non-numeric extents: %v", err)
		}
		if _, err := decodeActionNames([]any{[][]any{{}}}); !errors.Is(err, ErrMalformed) {
			t.Errorf("empty action item: %v", err)
		}
		if _, ok := asInt(int64(1) << 40); ok {
			t.Error("asInt accepted an overflowing int64")
		}
		if _, ok := asFloat(float64(1) / zero()); ok {
			t.Error("asFloat accepted Inf")
		}
	})
}

func zero() float64 { return 0 }

func TestMissingBus(t *testing.T) {
	bus, w, _ := demo()
	calls := 0
	b := New(Config{Windows: w, Dial: func(context.Context) (Transport, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("connection refused")
		}
		return bus, nil
	}})
	_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if !errors.Is(err, ErrNoBus) || !strings.Contains(err.Error(), "at-spi2-core") {
		t.Fatalf("first err = %v", err)
	}
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err != nil {
		t.Fatalf("a bus that appears later must work: %v", err)
	}
	if calls != 2 {
		t.Errorf("dials = %d", calls)
	}
	if err := b.Do(ctxBG, "x", 0, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("Do with a bogus snapshot: %v", err)
	}
}

func TestDialErrorsKeepContext(t *testing.T) {
	b := New(Config{Windows: &stubWindows{focused: &desktop.Window{PID: 1}}, Dial: func(ctx context.Context) (Transport, error) {
		return nil, context.Canceled
	}})
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); errors.Is(err, context.Canceled) {
		t.Errorf("a dial failure alone must not look like caller cancellation: %v", err)
	}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if _, err := b.Snapshot(ctx, desktop.A11yQuery{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: %v", err)
	}
}

func TestCancellationAndTimeout(t *testing.T) {
	bus, w, _ := demo()
	b, dials := backendFor(bus, w, nil)
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if _, err := b.Snapshot(ctx, desktop.A11yQuery{}); !errors.Is(err, context.Canceled) || *dials != 0 {
		t.Fatalf("pre-cancelled: err=%v dials=%d", err, *dials)
	}

	bus.hang = true
	ctx, cancel = context.WithCancel(ctxBG)
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	if _, err := b.Snapshot(ctx, desktop.A11yQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled mid-read: %v", err)
	}

	tb, _ := backendFor(bus, w, func(c *Config) { c.Timeout = 30 * time.Millisecond })
	_, err := tb.Snapshot(ctxBG, desktop.A11yQuery{})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("hung app: %v", err)
	}
}

func TestDeadBusIsRedialed(t *testing.T) {
	bus, w, _ := demo()
	b, dials := backendFor(bus, w, nil)
	bus.errs[ifAccessible+".GetChildren"] = ErrClosed
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
	delete(bus.errs, ifAccessible+".GetChildren")
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err != nil {
		t.Fatal(err)
	}
	if *dials != 2 {
		t.Errorf("dials = %d, want 2", *dials)
	}
}

func TestSnapshotIDsAreUnique(t *testing.T) {
	bus, w, _ := demo()
	b, _ := backendFor(bus, w, nil)
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		s, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if err != nil {
			t.Fatal(err)
		}
		if seen[s.ID] {
			t.Fatalf("duplicate snapshot id %q", s.ID)
		}
		seen[s.ID] = true
	}
}

func TestConcurrentUse(t *testing.T) {
	bus, w, _ := demo()
	b, _ := backendFor(bus, w, nil)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				s, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
				if err != nil {
					t.Error(err)
					return
				}
				err = b.Do(ctxBG, s.ID, 1, "click")
				if err != nil && !errors.Is(err, desktop.ErrStaleSnapshot) {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
}

func TestRoleAndStateNames(t *testing.T) {
	for n, want := range map[int]string{0: "invalid", 23: "frame", 43: "push button", 79: "entry", 88: "link", 130: "switch", 999: "unknown", -1: "unknown"} {
		if got := roleName(n); got != want {
			t.Errorf("roleName(%d) = %q, want %q", n, got, want)
		}
	}
	if len(roleNames) != 131 {
		t.Errorf("roleNames has %d entries", len(roleNames))
	}
	s := states(1<<stFocused | 1<<stChecked | 1<<stEditable | 1<<stEnabled)
	if got := s.labels(); !slices.Equal(got, []string{"focused", "checked", "editable"}) {
		t.Errorf("labels = %v", got)
	}
	if got := states(0).labels(); !slices.Equal(got, []string{"disabled"}) {
		t.Errorf("zero state = %v", got)
	}
	if got := decodeStatesForTest(t, stPressed, stSelected, stShowing, stReadOnly); !got.has(stReadOnly) || !got.has(stPressed) {
		t.Error("state words lost bits above 31")
	}
}

func decodeStatesForTest(t *testing.T, bits ...uint) states {
	t.Helper()
	v, err := decodeStates([]any{words(bits)})
	if err != nil {
		t.Fatal(err)
	}
	return states(v)
}

// One element that never answers costs itself, not the snapshot.
func TestStuckElementIsLeftOut(t *testing.T) {
	bus, w, _ := demo()
	bus.stuck = "/name"
	b, _ := backendFor(bus, w, func(c *Config) { c.ElementTimeout = 30 * time.Millisecond })
	snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range snap.Nodes {
		names = append(names, n.Name)
	}
	if got := strings.Join(names, ","); got != "Demo — Form,OK,Hello" || !snap.Truncated {
		t.Fatalf("nodes %q truncated %v, want everything but the stuck entry, marked truncated", got, snap.Truncated)
	}
}

func TestSnapshotSaysWhenALimitLeftSomethingOut(t *testing.T) {
	for limit, want := range map[int]bool{2: true, 100: false} {
		bus, w, _ := demo()
		b, _ := backendFor(bus, w, nil)
		snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{MaxNodes: limit})
		if err != nil || snap.Truncated != want {
			t.Errorf("max %d: truncated %v err %v, want %v", limit, snap.Truncated, err, want)
		}
	}
}
