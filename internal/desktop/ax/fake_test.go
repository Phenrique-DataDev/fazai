package ax

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
)

// node is one element of the fake application.
type node struct {
	attrs
	val      value
	hasVal   bool
	acts     []string
	settable map[string]bool
	kids     map[string][]int
	label    int // titleElement, 0 for none
	err      map[string]error
}

const (
	appPID  = 4242
	selfPID = 77
)

// fakeAX is an application with one tree of elements. It counts references, and records and can
// stall what fazai does to it.
type fakeAX struct {
	reading func(attr string) // called before an application flag is read
	mu      sync.Mutex
	nodes   map[int]*node
	wins    []axWindow[int]
	winErr  error
	bar     int
	flags   map[string]bool
	flagErr map[string]error
	denied  bool

	live    map[int]int // references handed out and not given back
	valued  []int       // elements whose value was read
	effects []string
	onRead  func(e int)
	entered chan string                // an effect reports that it started, when non-nil
	stall   chan struct{}              // an effect waits for it, when non-nil
	effErr  error                      // what effects return
	after   func(f *fakeAX, op string) // runs with the lock held after an effect
}

func newFake() *fakeAX {
	return &fakeAX{nodes: map[int]*node{}, flags: map[string]bool{}, flagErr: map[string]error{}, live: map[int]int{}}
}

// add puts a child under parent (0 for a root) and returns it.
func (f *fakeAX) add(parent, id int, n node) *node {
	n.secureKnown = n.secureKnown || n.err["secure"] == nil
	f.nodes[id] = &n
	if parent != 0 {
		p := f.nodes[parent]
		if p.kids == nil {
			p.kids = map[string][]int{}
		}
		p.kids[attrChildren] = append(p.kids[attrChildren], id)
	}
	return &n
}

func (f *fakeAX) get(e int, what string) (*node, error) {
	if f.live[e] <= 0 {
		panic(fmt.Sprintf("%s of element %d, which is not held", what, e))
	}
	n := f.nodes[e]
	if n == nil {
		return nil, errGone
	}
	return n, n.err[what]
}

func (f *fakeAX) trusted() bool { return !f.denied }

func (f *fakeAX) attrs(e int) (attrs, error) {
	if f.onRead != nil {
		f.onRead(e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.get(e, "attrs")
	if err != nil {
		return attrs{}, err
	}
	return n.attrs, nil
}

func (f *fakeAX) titleElement(e int) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.get(e, "label")
	if err != nil || n.label == 0 {
		return 0, false, err
	}
	f.live[n.label]++
	return n.label, true, nil
}

func (f *fakeAX) actions(e int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.get(e, "actions")
	if err != nil {
		return nil, err
	}
	return slices.Clone(n.acts), nil
}

func (f *fakeAX) settable(e int, attr string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.get(e, "settable")
	if err != nil {
		return true, err // a failed read must grant nothing whatever it carries
	}
	return n.settable[attr], nil
}

func (f *fakeAX) value(e int) (value, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valued = append(f.valued, e)
	n, err := f.get(e, "value")
	if err != nil {
		return value{}, err
	}
	if n.secure() {
		return value{}, errProtected
	}
	if !n.hasVal {
		return value{}, errUnsupported
	}
	return n.val, nil
}

func (f *fakeAX) children(e int, attr string, limit int) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, err := f.get(e, "children")
	if err != nil {
		return nil, err
	}
	ks := n.kids[attr]
	ks = slices.Clone(ks[:min(len(ks), limit)])
	for _, k := range ks {
		f.live[k]++
	}
	return ks, nil
}

func (f *fakeAX) release(e int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live[e]--; f.live[e] < 0 {
		panic(fmt.Sprintf("element %d released twice", e))
	}
}

func (f *fakeAX) windows(pid int) ([]axWindow[int], error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pid != appPID || f.winErr != nil {
		return nil, f.winErr
	}
	for _, w := range f.wins {
		f.live[w.el]++
	}
	return slices.Clone(f.wins), nil
}

func (f *fakeAX) menuBar(int) (int, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bar == 0 {
		return 0, false, nil
	}
	f.live[f.bar]++
	return f.bar, true, nil
}

func (f *fakeAX) appFlag(_ int, attr string) (bool, error) {
	if f.reading != nil {
		f.reading(attr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flags[attr], f.flagErr[attr]
}

func (f *fakeAX) effect(op string) error {
	if f.entered != nil {
		f.entered <- op
	}
	if f.stall != nil {
		<-f.stall
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.effects = append(f.effects, op)
	if f.after != nil {
		f.after(f, op)
	}
	return f.effErr
}

func (f *fakeAX) perform(e int, action string) error {
	return f.effect(fmt.Sprintf("%s %d", action, e))
}

func (f *fakeAX) setBool(e int, attr string, v bool) error {
	return f.effect(fmt.Sprintf("%s=%v %d", attr, v, e))
}

func (f *fakeAX) setText(e int, text string) error {
	return f.effect(fmt.Sprintf("text %d %q", e, text))
}

func (f *fakeAX) setAppFlag(_ int, attr string, v bool) error {
	return f.effect(fmt.Sprintf("app %s=%v", attr, v))
}

func (f *fakeAX) activate(int) error { return f.effect("activate") }

func (f *fakeAX) done() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.effects)
}

// held is how many element references fazai still owns.
func (f *fakeAX) held() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.live {
		n += c
	}
	return n
}

func (f *fakeAX) edit(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

var winRect = desktop.Rect{X: 100, Y: 50, W: 800, H: 600}

func at(x, y float64) desktop.Rect { return desktop.Rect{X: x, Y: y, W: 80, H: 20} }

func button(name string, r desktop.Rect) node {
	return node{attrs: attrs{role: "AXButton", title: name, bounds: r}, acts: []string{"AXPress", "AXShowMenu"}}
}

func field(name, text string, r desktop.Rect) node {
	return node{attrs: attrs{role: "AXTextField", desc: name, bounds: r}, val: value{text: text}, hasVal: true,
		settable: map[string]bool{attrValue: true, attrFocused: true}}
}

// form is a mail form in the focused window: 2 Send, 3 To, 4 label "Status", 5 check box, 6 a
// password field with a child holding its text.
func form() *fakeAX {
	f := newFake()
	f.add(0, 1, node{attrs: attrs{role: "AXWindow", subrole: "AXStandardWindow", title: "Form", bounds: winRect}})
	f.add(1, 2, button("Send", at(110, 60)))
	f.add(1, 3, field("To", "ana@example.com", at(110, 90)))
	f.add(1, 4, node{attrs: attrs{role: "AXStaticText", bounds: at(110, 120)}, val: value{text: "Status"}, hasVal: true})
	f.add(1, 5, node{attrs: attrs{role: "AXCheckBox", title: "Copy me", bounds: at(110, 150)}, acts: []string{"AXPress"},
		val: value{number: 1, isNum: true}, hasVal: true})
	pw := field("Password", "hunter2", at(110, 180))
	pw.subrole = roleSecure
	f.add(1, 6, pw)
	f.add(6, 7, node{attrs: attrs{role: "AXStaticText", bounds: at(110, 180)}, val: value{text: "hunter2"}, hasVal: true})
	f.wins = []axWindow[int]{{el: 1, title: "Form", bounds: winRect, focused: true, main: true}}
	return f
}

func listed() []desktop.Window {
	return []desktop.Window{{ID: "mac:1", AppID: "com.example.mail", Title: "Form", PID: appPID, Focused: true, Bounds: winRect}}
}

func start(t *testing.T, f *fakeAX, cfg Config) *engine[int] {
	t.Helper()
	if cfg.Windows == nil {
		cfg.Windows = &fake.Windows{Items: listed()}
	}
	g := newEngine[int](f, cfg, selfPID)
	t.Cleanup(func() {
		if err := g.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
		if n := f.held(); n != 0 {
			t.Errorf("%d element references leaked: %v", n, f.live)
		}
	})
	return g
}

func snap(t *testing.T, g *engine[int], q desktop.A11yQuery) desktop.A11ySnapshot {
	t.Helper()
	s, err := g.Snapshot(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func find(t *testing.T, s desktop.A11ySnapshot, name string) desktop.A11yNode {
	t.Helper()
	for _, n := range s.Nodes {
		if n.Name == name {
			return n
		}
	}
	t.Fatalf("no %q in %+v", name, s.Nodes)
	return desktop.A11yNode{}
}

func has(s desktop.A11ySnapshot, name string) bool {
	return slices.ContainsFunc(s.Nodes, func(n desktop.A11yNode) bool { return n.Name == name })
}

// waitIdle waits until the request in progress is over.
func waitIdle(t *testing.T, g *engine[int]) {
	t.Helper()
	select {
	case g.gate <- struct{}{}:
		<-g.gate
	case <-time.After(5 * time.Second):
		t.Fatal("the request never ended")
	}
}

var errBoom = errors.New("boom")
