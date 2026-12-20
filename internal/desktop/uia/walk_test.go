package uia

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// fakeTree is a tree of numbered elements; it counts live handles so leaks show.
type fakeTree struct {
	infos    map[int]info
	kids     map[int][]int
	parent   map[int]int
	live     map[int]int
	badInfo  map[int]bool
	released []int
}

func newFake() *fakeTree {
	return &fakeTree{infos: map[int]info{}, kids: map[int][]int{}, parent: map[int]int{}, live: map[int]int{}, badInfo: map[int]bool{}}
}

func (f *fakeTree) add(parent, id int, n info) {
	f.infos[id] = n
	f.kids[parent] = append(f.kids[parent], id)
	f.parent[id] = parent
}

func (f *fakeTree) info(e int) (info, error) {
	if f.badInfo[e] {
		return info{}, errors.New("gone")
	}
	return f.infos[e], nil
}

func (f *fakeTree) firstChild(e int) (int, bool, error) {
	if k := f.kids[e]; len(k) > 0 {
		f.live[k[0]]++
		return k[0], true, nil
	}
	return 0, false, nil
}

func (f *fakeTree) nextSibling(e int) (int, bool, error) {
	sib := f.kids[f.parent[e]]
	i := slices.Index(sib, e)
	if i < 0 || i+1 >= len(sib) {
		return 0, false, nil
	}
	f.live[sib[i+1]]++
	return sib[i+1], true, nil
}

func (f *fakeTree) release(e int) {
	f.live[e]--
	f.released = append(f.released, e)
}

func button(name string) info {
	return info{ctype: ctButton, name: name, enabled: true, focusable: true, invoke: true, toggleState: noState, expandState: noState}
}

func walk(f *fakeTree, root int, maxNodes int, filter string) *walker[int] {
	w := &walker[int]{t: f, maxNodes: maxNodes, maxDepth: defaultMaxDepth, maxVisits: defaultVisits, filter: filter, stop: func() error { return nil }}
	f.live[root]++
	if err := w.visit(root, f.infos[root], 0, -1); err != nil {
		panic(err)
	}
	return w
}

// leaks reports handles neither released nor kept.
func leaks(f *fakeTree, w *walker[int]) []int {
	kept := map[int]bool{}
	for _, t := range w.targets {
		kept[t.el] = true
	}
	var out []int
	for e, n := range f.live {
		if (kept[e] && n != 1) || (!kept[e] && n != 0) {
			out = append(out, e)
		}
	}
	return out
}

func TestWalkPrunesLayoutAndKeepsDepth(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "Editor", enabled: true}
	f.add(1, 2, info{ctype: ctPane, enabled: true}) // layout: pruned
	f.add(2, 3, button("Save"))
	f.add(2, 4, info{ctype: ctEdit, name: "Body", enabled: true, valuePattern: true, value: "hello", focused: true, focusable: true})
	f.add(1, 5, info{ctype: ctText, enabled: true})                     // empty label: pruned
	f.add(1, 6, info{ctype: ctButton, name: "Hidden", offscreen: true}) // offscreen: dropped
	f.add(6, 7, button("Inside hidden"))
	w := walk(f, 1, 100, "")

	var got []string
	for _, n := range w.out {
		got = append(got, strings.Repeat(" ", n.Depth)+n.Role+":"+n.Name+"="+n.Value+" "+strings.Join(n.States, ",")+" ["+strings.Join(n.Actions, ",")+"]")
	}
	want := []string{
		"frame:Editor=  []",
		"  push button:Save= focusable [click]",
		"  entry:Body=hello focused,focusable,editable []",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("nodes\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if w.out[1].Parent != 0 || w.out[2].Parent != 0 {
		t.Errorf("parents %d %d, want 0 0 (the pruned pane vanishes)", w.out[1].Parent, w.out[2].Parent)
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked or over-released: %v", l)
	}
}

func TestWalkLimitsFilterAndErrors(t *testing.T) {
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "List", enabled: true}
	for i := 2; i < 400; i++ {
		f.add(1, i, button("item"))
	}
	f.badInfo[3] = true
	w := walk(f, 1, 50, "")
	if len(w.out) != 50 {
		t.Errorf("%d nodes, want the limit 50", len(w.out))
	}
	if l := leaks(f, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}

	f2 := newFake()
	f2.infos[1] = info{ctype: ctWindow, name: "Dialog", enabled: true}
	f2.add(1, 2, button("OK"))
	f2.add(1, 3, button("Cancel"))
	w = walk(f2, 1, 100, "canc")
	if len(w.out) != 2 || w.out[1].Name != "Cancel" {
		t.Errorf("filter kept %+v", w.out)
	}
	if l := leaks(f2, w); len(l) > 0 {
		t.Errorf("handles leaked: %v", l)
	}
}

func TestStatesActionsAndSecrets(t *testing.T) {
	n := info{ctype: ctCheckBox, name: "Wrap", enabled: true, toggle: true, toggleState: toggleOn, expandState: noState}
	if s := n.states(); !slices.Equal(s, []string{"checked"}) || !slices.Equal(n.actions(), []string{"toggle"}) {
		t.Errorf("check box states %v actions %v", s, n.actions())
	}
	n = info{ctype: ctTreeItem, name: "src", enabled: true, expand: true, expandState: expandCollapsed, selectItem: true, toggleState: noState}
	if !slices.Equal(n.actions(), []string{"select", "expand"}) || !slices.Contains(n.states(), "collapsed") {
		t.Errorf("tree item states %v actions %v", n.states(), n.actions())
	}
	n = info{ctype: ctEdit, name: "Password", enabled: true, password: true, valuePattern: true, value: "hunter2"}
	if n.shownValue() != "" {
		t.Error("a password value was shown")
	}
	n = info{ctype: ctEdit, name: "Log", enabled: false, valuePattern: true, readOnly: true, value: "x"}
	if s := n.states(); !slices.Equal(s, []string{"editable", "read-only", "disabled"}) || n.editable() {
		t.Errorf("locked entry states %v editable %v", s, n.editable())
	}
	if got := clean("a\x00b\n\tc\u200bd", 10); got != "a b cd" {
		t.Errorf("clean = %q", got)
	}
	if got := clean(strings.Repeat("x", 10), 5); got != "xxxx…" {
		t.Errorf("clean cut = %q", got)
	}
}

func TestBoundsClipToWindow(t *testing.T) {
	w := &walker[int]{clip: desktop.Rect{X: 0, Y: 0, W: 100, H: 100}}
	if r := w.bounds(desktop.Rect{X: 90, Y: 90, W: 20, H: 20}); r != (desktop.Rect{X: 90, Y: 90, W: 10, H: 10}) {
		t.Errorf("clipped %+v", r)
	}
	if r := w.bounds(desktop.Rect{X: 200, Y: 0, W: 5, H: 5}); !r.Empty() {
		t.Errorf("outside the window %+v", r)
	}
}
