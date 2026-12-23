//go:build linux

package atspi

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// AT-SPI role numbers used by the fixtures.
const (
	rApp      = 75
	rFrame    = 23
	rPanel    = 39
	rButton   = 43
	rEntry    = 79
	rLabel    = 29
	rCheck    = 7
	rPassword = 40
	rSlider   = 51
	rDocument = 95
)

// fnode is one accessible of the fake bus.
type fnode struct {
	obj      Object
	role     uint32
	name     string
	st       []uint
	ifaces   []string
	kids     []Object
	rawKids  any // when set, GetChildren returns exactly this body value
	rawState any // when set, GetState returns exactly this body value
	ext      [4]int32
	acts     []string
	text     string
	value    float64
	toolkit  string
	onDo     func(ctx context.Context) error // runs inside DoAction; an error aborts it
	onActs   func()                          // runs inside GetActions
	badCount *int32                          // ChildCount property override
	rawDo    any                             // DoAction body value
	rawActs  any                             // GetActions body value
	doResult *bool                           // DoAction result; nil means true
	setOK    *bool
	setTo    *string
	didAct   []int32
	focused  bool
}

func (n *fnode) has(i string) bool {
	for _, x := range n.ifaces {
		if x == i {
			return true
		}
	}
	return false
}

func (n *fnode) addIface(i string) {
	if !n.has(i) {
		n.ifaces = append(n.ifaces, i)
	}
}

func (n *fnode) actions(names ...string) *fnode {
	n.addIface(ifAction)
	n.acts = names
	return n
}

func (n *fnode) extents(x, y, w, h int32) *fnode {
	n.addIface(ifComponent)
	n.ext = [4]int32{x, y, w, h}
	return n
}

func (n *fnode) withText(s string) *fnode {
	n.addIface(ifText)
	n.text = s
	return n
}

func (n *fnode) editable() *fnode {
	n.addIface(ifEditable)
	n.addIface(ifText)
	n.st = append(n.st, stEditable)
	return n
}

func (n *fnode) hidden() *fnode {
	var out []uint
	for _, s := range n.st {
		if s != stShowing {
			out = append(out, s)
		}
	}
	n.st = out
	return n
}

func (n *fnode) state(bits ...uint) *fnode {
	n.st = append(n.st, bits...)
	return n
}

// fakeBus is an in-memory accessibility bus.
type fakeBus struct {
	mu    sync.Mutex
	nodes map[Object]*fnode
	apps  []Object
	pids  map[string]int
	log   []string
	errs  map[string]error // "<path> <iface>.<method>" or "<iface>.<method>" -> error
	pidEr map[string]error
	hang  bool   // every call waits for its context
	stuck string // path of one object whose calls wait for their context
}

func newFakeBus() *fakeBus {
	f := &fakeBus{
		nodes: map[Object]*fnode{},
		pids:  map[string]int{},
		errs:  map[string]error{},
		pidEr: map[string]error{},
	}
	f.nodes[registryRoot] = &fnode{obj: registryRoot, role: 14, name: "main", st: []uint{stShowing}}
	return f
}

var defaultStates = []uint{stShowing, stVisible, stEnabled, stSensitive}

func (f *fakeBus) add(parent *fnode, dest, path string, role uint32, name string) *fnode {
	n := &fnode{
		obj:    Object{Dest: dest, Path: path},
		role:   role,
		name:   name,
		st:     append([]uint(nil), defaultStates...),
		ifaces: []string{ifAccessible},
	}
	f.nodes[n.obj] = n
	if parent != nil {
		parent.kids = append(parent.kids, n.obj)
	}
	return n
}

// app registers an application owned by pid and returns its root.
func (f *fakeBus) app(dest string, pid int, name string) *fnode {
	root := f.add(nil, dest, "/org/a11y/atspi/accessible/root", rApp, name)
	f.pids[dest] = pid
	f.apps = append(f.apps, root.obj)
	f.nodes[registryRoot].kids = f.apps
	return root
}

// window adds a frame under app with window-relative extents 0,0,w,h.
func (f *fakeBus) window(app *fnode, path, title string, w, h int32) *fnode {
	n := f.add(app, app.obj.Dest, path, rFrame, title)
	n.extents(0, 0, w, h)
	return n
}

func (f *fakeBus) child(parent *fnode, path string, role uint32, name string) *fnode {
	return f.add(parent, parent.obj.Dest, path, role, name)
}

func (f *fakeBus) calls(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, l := range f.log {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

func objBody(o Object) []any { return []any{o.Dest, dbus.ObjectPath(o.Path)} }

func words(bits []uint) []uint32 {
	w := make([]uint32, 2)
	for _, b := range bits {
		w[b/32] |= 1 << (b % 32)
	}
	return w
}

func (f *fakeBus) Call(ctx context.Context, o Object, iface, method string, args ...any) ([]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := iface + "." + method
	f.mu.Lock()
	f.log = append(f.log, o.Path+" "+key)
	hang := f.hang || (f.stuck != "" && f.stuck == o.Path)
	if e, ok := f.errs[o.Path+" "+key]; ok {
		f.mu.Unlock()
		return nil, e
	}
	if e, ok := f.errs[key]; ok {
		f.mu.Unlock()
		return nil, e
	}
	n := f.nodes[o]
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if n == nil {
		return nil, fmt.Errorf("%w: %v", ErrGone, o)
	}
	switch key {
	case ifAccessible + ".GetChildren":
		if n.rawKids != nil {
			return []any{n.rawKids}, nil
		}
		out := make([][]any, 0, len(n.kids))
		for _, k := range n.kids {
			out = append(out, objBody(k))
		}
		return []any{out}, nil
	case ifAccessible + ".GetChildAtIndex":
		i := int(args[0].(int32))
		if i < 0 || i >= len(n.kids) {
			return nil, fmt.Errorf("index %d out of range", i)
		}
		return []any{objBody(n.kids[i])}, nil
	case ifAccessible + ".GetState":
		if n.rawState != nil {
			return []any{n.rawState}, nil
		}
		return []any{words(n.st)}, nil
	case ifAccessible + ".GetRole":
		return []any{n.role}, nil
	case ifAccessible + ".GetInterfaces":
		return []any{append([]string(nil), n.ifaces...)}, nil
	case ifComponent + ".GetExtents":
		if len(args) != 1 || args[0] != coordWindow {
			return nil, fmt.Errorf("fake only serves window-relative extents, got %v", args)
		}
		return []any{[]any{n.ext[0], n.ext[1], n.ext[2], n.ext[3]}}, nil
	case ifComponent + ".GrabFocus":
		f.mu.Lock()
		n.focused = true
		f.mu.Unlock()
		return []any{true}, nil
	case ifAction + ".GetActions":
		if n.onActs != nil {
			n.onActs()
		}
		if n.rawActs != nil {
			return []any{n.rawActs}, nil
		}
		out := make([][]any, 0, len(n.acts))
		for _, a := range n.acts {
			out = append(out, []any{a, "", ""})
		}
		return []any{out}, nil
	case ifAction + ".DoAction":
		if n.onDo != nil {
			if err := n.onDo(ctx); err != nil {
				return nil, err
			}
		}
		f.mu.Lock()
		n.didAct = append(n.didAct, args[0].(int32))
		f.mu.Unlock()
		if n.rawDo != nil {
			return []any{n.rawDo}, nil
		}
		if n.doResult != nil {
			return []any{*n.doResult}, nil
		}
		return []any{true}, nil
	case ifText + ".GetText":
		r := []rune(n.text)
		a, b := int(args[0].(int32)), int(args[1].(int32))
		if a < 0 || b > len(r) || a > b {
			return nil, fmt.Errorf("bad range %d..%d", a, b)
		}
		return []any{string(r[a:b])}, nil
	case ifEditable + ".SetTextContents":
		if n.setOK != nil && !*n.setOK {
			return []any{false}, nil
		}
		s := args[0].(string)
		f.mu.Lock()
		n.setTo = &s
		n.text = s
		f.mu.Unlock()
		return []any{true}, nil
	}
	return nil, fmt.Errorf("fake: unexpected call %s", key)
}

func (f *fakeBus) Property(ctx context.Context, o Object, iface, name string) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := iface + "." + name
	f.mu.Lock()
	f.log = append(f.log, o.Path+" "+key)
	hang := f.hang || (f.stuck != "" && f.stuck == o.Path)
	if e, ok := f.errs[o.Path+" "+key]; ok {
		f.mu.Unlock()
		return nil, e
	}
	n := f.nodes[o]
	f.mu.Unlock()
	if hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if n == nil {
		return nil, ErrGone
	}
	switch key {
	case ifAccessible + ".Name":
		return n.name, nil
	case ifAccessible + ".ChildCount":
		if n.badCount != nil {
			return *n.badCount, nil
		}
		if n.rawKids != nil {
			return int32(1), nil
		}
		return int32(len(n.kids)), nil
	case ifText + ".CharacterCount":
		return int32(len([]rune(n.text))), nil
	case ifValue + ".CurrentValue":
		return n.value, nil
	case ifApp + ".ToolkitName":
		return n.toolkit, nil
	}
	return nil, fmt.Errorf("fake: unexpected property %s", key)
}

func (f *fakeBus) ProcessID(ctx context.Context, dest string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.pidEr[dest]; ok {
		return 0, e
	}
	p, ok := f.pids[dest]
	if !ok {
		return 0, ErrGone
	}
	return p, nil
}

func (f *fakeBus) Close() error { return nil }

// stubWindows is a desktop.Windows with fixed content.
type stubWindows struct {
	list    []desktop.Window
	focused *desktop.Window
	err     error
}

func (s *stubWindows) List(context.Context) ([]desktop.Window, error) { return s.list, s.err }
func (s *stubWindows) Focused(context.Context) (desktop.Window, bool, error) {
	if s.err != nil {
		return desktop.Window{}, false, s.err
	}
	if s.focused == nil {
		return desktop.Window{}, false, nil
	}
	return *s.focused, true, nil
}
func (s *stubWindows) Focus(context.Context, string) error           { return nil }
func (s *stubWindows) FocusedOutput(context.Context) (string, error) { return "", nil }

// backendFor returns a Backend wired to bus; dials counts Dial calls.
func backendFor(bus *fakeBus, w desktop.Windows, mod func(*Config)) (*Backend, *int) {
	dials := new(int)
	cfg := Config{
		Windows: w,
		Dial: func(context.Context) (Transport, error) {
			*dials++
			return bus, nil
		},
	}
	if mod != nil {
		mod(&cfg)
	}
	return New(cfg), dials
}
