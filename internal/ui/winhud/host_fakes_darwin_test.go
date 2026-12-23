package winhud

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// fakeMac stands in for AppKit and the window server, so the whole HUD runs in a test with
// nothing on screen. The goroutine that calls run is its main thread; everything AppKit owns is
// touched there only, which the race detector checks. The window server's list is separate from
// what AppKit was told, and can lag behind it.
type fakeMac struct {
	sig    chan struct{}
	inject chan func()
	born   time.Time

	// Main-thread state.
	h        cocoa.Handler
	timer    *time.Timer
	stopped  bool
	finished bool
	ss       []cocoa.Screen
	panels   []*fakePanel
	status   *fakeStatus
	prompts  []*fakePrompt
	forms    []*fakeForm
	keys     map[cocoa.Key]*fakeHotKey

	mu      sync.Mutex
	server  map[int]cocoa.Window // on screen, as the window server has it
	leaving map[int]int          // windows ordered out, by how many more looks still show them
	lag     int                  // looks a window ordered out still shows in
	looks   int
	listErr error
	last    int // the last window number

	noStatus error               // no room in the menu bar; set before Run
	taken    map[cocoa.Key]error // shortcuts another app holds; set before Run
	systems  bool                // macOS uses every shortcut itself; set before Run
}

func newFakeMac() *fakeMac {
	return &fakeMac{
		sig: make(chan struct{}, 1), inject: make(chan func()), born: time.Now(),
		ss:     []cocoa.Screen{retina()},
		server: map[int]cocoa.Window{}, leaving: map[int]int{}, keys: map[cocoa.Key]*fakeHotKey{},
	}
}

// retina is a 1440×900 point display at 2x with a 25 point menu bar and a 70 point Dock.
func retina() cocoa.Screen {
	return cocoa.Screen{Name: "display-1", Frame: cocoa.Rect{W: 1440, H: 900}, Visible: cocoa.Rect{Y: 70, W: 1440, H: 805}, Scale: 2, FPS: 60}
}

func (m *fakeMac) available() error { return nil }
func (m *fakeMac) onMain() bool     { return true }
func (m *fakeMac) start(h cocoa.Handler) error {
	m.h = h
	m.timer = time.NewTimer(time.Hour)
	return nil
}

// run is AppKit's loop: an open menu tracks inside it, so a stop waits for the menu to close.
func (m *fakeMac) run() error {
	for !m.stopped || (m.status != nil && m.status.open) {
		select {
		case <-m.sig:
			m.h.Wake()
		case <-m.timer.C:
			m.h.Timer()
		case fn := <-m.inject:
			fn()
		}
	}
	return nil
}

func (m *fakeMac) stop()   { m.stopped = true }
func (m *fakeMac) finish() { m.finished = true; m.timer.Stop() }
func (m *fakeMac) signal() {
	select {
	case m.sig <- struct{}{}:
	default:
	}
}
func (m *fakeMac) setTimer(d time.Duration) error   { m.timer.Reset(d); return nil }
func (m *fakeMac) stopTimer() error                 { m.timer.Stop(); return nil }
func (m *fakeMac) uptime() uint64                   { return 1000 + uint64(time.Since(m.born)/time.Millisecond) }
func (m *fakeMac) screens() ([]cocoa.Screen, error) { return slices.Clone(m.ss), nil }

func (m *fakeMac) windows() ([]cocoa.Window, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.looks++
	if m.listErr != nil {
		return nil, m.listErr
	}
	var out []cocoa.Window
	for n, w := range m.server {
		if left, going := m.leaving[n]; going {
			if left == 0 {
				delete(m.server, n)
				delete(m.leaving, n)
				continue
			}
			m.leaving[n]--
		}
		out = append(out, w)
	}
	return out, nil
}

// order puts a window on the server's screen or takes it off.
func (m *fakeMac) order(number, level int, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if on {
		m.server[number] = cocoa.Window{Number: number, Level: level}
		delete(m.leaving, number)
	} else if _, up := m.server[number]; up {
		m.leaving[number] = m.lag
	}
}

func (m *fakeMac) number() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last++
	return m.last
}

// onServer lists what is on screen beyond the menu bar icon.
func (m *fakeMac) onServer() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []int
	for n, w := range m.server {
		if w.Level != cocoa.StatusLevel {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func (m *fakeMac) set(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn()
}

func (m *fakeMac) newPanel(in func(cocoa.Pointer)) (panelOps, error) {
	p := &fakePanel{m: m, in: in, ignores: in == nil}
	m.panels = append(m.panels, p)
	return p, nil
}

// fakePanel is a panel as AppKit keeps it. sticky is one whose clicks the server won't give up.
type fakePanel struct {
	m                *fakeMac
	in               func(cocoa.Pointer)
	number           int
	visible, ignores bool
	closed, sticky   bool
	hideFails        bool
	w, h             int
	pix              []byte
	at               cocoa.Rect
}

func (p *fakePanel) level() int {
	if p.in != nil {
		return cocoa.StatusLevel + 2
	}
	return cocoa.StatusLevel + 1
}

func (p *fakePanel) Present(bgra []byte, w, h int, at cocoa.Rect) error {
	if p.closed {
		return errors.New("closed")
	}
	p.pix, p.w, p.h, p.at = append(p.pix[:0], bgra...), w, h, at
	return nil
}

func (p *fakePanel) Show(on bool) (bool, int, error) {
	if p.closed {
		return false, 0, errors.New("closed")
	}
	if !on && p.hideFails {
		return p.visible, p.number, nil
	}
	if on && p.number == 0 {
		p.number = p.m.number()
	}
	if on != p.visible {
		p.m.order(p.number, p.level(), on)
	}
	p.visible = on
	return on, p.number, nil
}

func (p *fakePanel) IgnoreMouse(on bool) (bool, error) { p.ignores = on; return on, nil }

func (p *fakePanel) Hit() (bool, error) { return p.visible && (!p.ignores || p.sticky), nil }

func (p *fakePanel) Close() {
	if p.visible {
		p.m.order(p.number, p.level(), false)
	}
	p.closed, p.visible = true, false
}

// fakeStatus is the menu bar item. Its menu opens like AppKit's: filled first, on screen only
// with items, and closed before a choice arrives. stubborn ignores that many requests to close.
type fakeStatus struct {
	m        *fakeMac
	ev       cocoa.MenuEvents
	icons    []cocoa.Icon
	number   int
	open     bool
	items    []cocoa.MenuItem
	stubborn int
	closed   bool
}

const fakeMenuLevel = 101 // NSPopUpMenuWindowLevel

func (m *fakeMac) newStatus(ev cocoa.MenuEvents) (statusOps, error) {
	if m.noStatus != nil {
		return nil, m.noStatus
	}
	m.status = &fakeStatus{m: m, ev: ev}
	m.order(m.number(), cocoa.StatusLevel, true)
	return m.status, nil
}

func (s *fakeStatus) SetIcon(i cocoa.Icon) error { s.icons = append(s.icons, i); return nil }

func (s *fakeStatus) Cancel() {
	if s.stubborn > 0 {
		s.stubborn--
		return
	}
	s.leave()
}

func (s *fakeStatus) leave() {
	if s.open {
		s.open = false
		s.m.order(s.number, fakeMenuLevel, false)
		s.ev.Up(false)
	}
}

func (s *fakeStatus) Close() { s.leave(); s.closed = true }

// click opens the menu as a click on the item at a time does, and reports whether it opened.
func (s *fakeStatus) click(at uint64, own bool) bool {
	s.items = s.ev.Fill(at, own)
	if len(s.items) == 0 {
		return false
	}
	s.open, s.number = true, s.m.number()
	s.m.order(s.number, fakeMenuLevel, true)
	s.ev.Up(true)
	return s.open
}

func (s *fakeStatus) item(a tray.Action) (cocoa.MenuItem, bool) {
	for _, it := range s.items {
		if it.ID == int(a) {
			return it, true
		}
	}
	return cocoa.MenuItem{}, false
}

// choose picks an item of the open menu.
func (s *fakeStatus) choose(a tray.Action, own bool) {
	if it, ok := s.item(a); ok && it.Enabled {
		s.leave()
		s.ev.Choose(it.ID, own)
	}
}

// fakeHotKey is a shortcut fazai holds. stuck can't be released.
type fakeHotKey struct {
	m       *fakeMac
	k       cocoa.Key
	pressed func(at uint64, own bool)
	stuck   bool
}

func (m *fakeMac) newHotKey(k cocoa.Key, pressed func(uint64, bool)) (hotKeyOps, error) {
	if err := m.taken[k]; err != nil {
		return nil, err
	}
	if m.keys[k] != nil {
		return nil, errors.New("registered twice")
	}
	m.keys[k] = &fakeHotKey{m: m, k: k, pressed: pressed}
	return m.keys[k], nil
}

func (m *fakeMac) shortcutTaken(cocoa.Key) bool { return m.systems }

func (h *fakeHotKey) Close() error {
	if h.stuck {
		return errors.New("not released")
	}
	delete(h.m.keys, h.k)
	return nil
}

// fakePrompt is the prompt's panel, with the text typed into it. keeps is one that would not
// give the keyboard up.
type fakePrompt struct {
	m                    *fakeMac
	ev                   cocoa.PromptEvents
	number               int
	visible, key, closed bool
	keeps                bool
	text                 string
	at                   cocoa.Rect
	shows                int
}

func (m *fakeMac) newPrompt(l cocoa.PromptLook, ev cocoa.PromptEvents) (promptOps, error) {
	p := &fakePrompt{m: m, ev: ev, number: m.number()}
	m.prompts = append(m.prompts, p)
	return p, nil
}

func (p *fakePrompt) Key() bool { return p.key }

func (p *fakePrompt) Show(at cocoa.Rect, key bool) (bool, int, error) {
	p.m.order(p.number, cocoa.StatusLevel+2, true)
	p.visible, p.key, p.at = true, p.key || key, at
	p.shows++
	return true, p.number, nil
}

func (p *fakePrompt) Hide() (bool, bool, error) {
	if p.visible {
		p.m.order(p.number, cocoa.StatusLevel+2, false)
	}
	p.visible, p.key = false, p.keeps
	return false, p.keeps, nil
}

func (p *fakePrompt) Clear() error { p.text = ""; return nil }

func (p *fakePrompt) Close() { p.Hide(); p.closed = true }

// types is keys arriving at the panel while it has the keyboard; "\r" is Return and "\x1b" Esc.
// It reports whether they were let in.
func (p *fakePrompt) types(s string, in cocoa.Input) bool {
	if !p.key || !p.ev.Allow(in) {
		return false
	}
	switch s {
	case "\r":
		p.ev.Send(p.text)
	case "\x1b":
		p.ev.Leave()
	default:
		p.text += s
	}
	return true
}

// fakeForm is the settings window as AppKit keeps it.
type fakeForm struct {
	m                    *fakeMac
	ev                   cocoa.FormEvents
	number               int
	visible, key, closed bool
	keeps                bool
	ctls                 map[int]cocoa.Control
	states               map[int]cocoa.ControlState
	at                   map[int]cocoa.Rect
	rows                 []string
	selected             int
	focus                int
	shows, keyed         int
	w, h                 float64
}

func (m *fakeMac) newForm(title string, w, h, minW, minH float64, ev cocoa.FormEvents) (formOps, error) {
	f := &fakeForm{
		m: m, ev: ev, number: m.number(), w: w, h: h, selected: -1,
		ctls: map[int]cocoa.Control{}, states: map[int]cocoa.ControlState{}, at: map[int]cocoa.Rect{},
	}
	m.forms = append(m.forms, f)
	return f, nil
}

func (f *fakeForm) Add(c cocoa.Control) error {
	if _, dup := f.ctls[c.ID]; dup || c.ID == 0 {
		return errors.New("a control twice")
	}
	f.ctls[c.ID] = c
	f.states[c.ID] = cocoa.ControlState{Text: c.Text}
	return nil
}

func (f *fakeForm) Set(id int, s cocoa.ControlState) error {
	if _, ok := f.ctls[id]; !ok {
		return errors.New("no such control")
	}
	if !s.SetText {
		s.Text = f.states[id].Text
	}
	f.states[id] = s
	return nil
}

func (f *fakeForm) SetRows(_ int, rows []string, selected int) error {
	if rows != nil {
		f.rows = rows
	}
	f.selected = selected
	return nil
}

func (f *fakeForm) Place(id int, r cocoa.Rect) error     { f.at[id] = r; return nil }
func (f *fakeForm) SetBody(top, content float64) error   { return nil }
func (f *fakeForm) Size() (float64, float64)             { return f.w, f.h }
func (f *fakeForm) TextWidth(id int) float64             { return 7 * float64(len(f.states[id].Text)) }
func (f *fakeForm) TextHeight(id int, w float64) float64 { return 16 }
func (f *fakeForm) Metrics() (float64, float64)          { return 16, 22 }
func (f *fakeForm) Focus(id int)                         { f.focus = id }
func (f *fakeForm) Key() bool                            { return f.key }
func (f *fakeForm) Close()                               { f.Hide(); f.closed = true }

func (f *fakeForm) Show(key, center bool) (bool, int, error) {
	f.m.order(f.number, 0, true)
	f.visible, f.key = true, f.key || key
	f.shows++
	if key {
		f.keyed++
		f.ev.Keyed()
	}
	return true, f.number, nil
}

func (f *fakeForm) Hide() (bool, bool, error) {
	if f.visible {
		f.m.order(f.number, 0, false)
	}
	f.visible, f.key = false, f.keeps
	return false, f.keeps, nil
}

// use clicks an enabled control the way AppKit does: the control changes, then it reports.
func (f *fakeForm) use(id ctlID, by cocoa.Action) bool {
	s, c := f.states[int(id)], f.ctls[int(id)]
	if s.Hidden || s.Disabled || c.ID == 0 {
		return false
	}
	s.On = c.Kind == cocoa.ControlRadio || (c.Kind == cocoa.ControlCheck && !s.On)
	f.states[int(id)] = s
	f.ev.Click(int(id), s.On, by)
	return true
}

func (f *fakeForm) types(id ctlID, text string, by cocoa.Action) {
	s := f.states[int(id)]
	s.Text = text
	f.states[int(id)] = s
	f.ev.Edit(int(id), text, by)
}

// macRig runs a HUD on a fakeMac.
type macRig struct {
	t      testing.TB
	m      *fakeMac
	h      *HUD
	ctl    *macCtl
	cancel context.CancelFunc
	done   chan error
	ended  bool
}

// macCtl is a controller whose status the test sets, with the events it publishes.
type macCtl struct {
	core.Controller
	mu      sync.Mutex
	st      core.Status
	answers []loopAnswer
	asked   []string
	log     []string
	refuse  error
	events  chan core.Event
}

func newMacCtl() *macCtl {
	return &macCtl{st: core.Status{State: core.StateIdle, Settings: core.DefaultSettings()}, events: make(chan core.Event, 64)}
}

func (c *macCtl) Subscribe() (<-chan core.Event, func()) { return c.events, func() {} }

func (c *macCtl) Status() core.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st
}

func (c *macCtl) Settings() core.Settings { return c.Status().Settings }

func (c *macCtl) note(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.log = append(c.log, s)
}

func (c *macCtl) calls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.log)
}

func (c *macCtl) Listen()                   { c.note("listen") }
func (c *macCtl) StopListening()            { c.note("stop listening") }
func (c *macCtl) Cancel()                   { c.note("cancel") }
func (c *macCtl) Pause()                    { c.note("pause") }
func (c *macCtl) Resume()                   { c.note("resume") }
func (c *macCtl) NewConversation()          { c.note("new") }
func (c *macCtl) Recheck()                  { c.note("recheck") }
func (c *macCtl) ListModels(core.AgentKind) {}

func (c *macCtl) Submit(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, text)
}

func (c *macCtl) requests() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

func (c *macCtl) Answer(id string, allow bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answers = append(c.answers, loopAnswer{id, allow})
}

func (c *macCtl) answered() []loopAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.answers)
}

func (c *macCtl) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refuse != nil {
		return c.refuse
	}
	c.st.Settings = s
	return nil
}

func (c *macCtl) set(fn func(*core.Status)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fn(&c.st)
}

// waiting puts a question to the user in the status and publishes it.
func (c *macCtl) waiting(id string) {
	st := loopWaiting(id, time.Time{})
	c.set(func(s *core.Status) { s.State, s.Pending = st.State, st.Pending })
	c.events <- core.Event{Kind: core.EvState, State: core.StateWaiting}
	c.events <- loopApprovalEvent(st)
}

func (c *macCtl) state(s core.State) {
	c.set(func(st *core.Status) { st.State, st.Pending = s, nil })
	c.events <- core.Event{Kind: core.EvState, State: s}
}

func newMacRig(t testing.TB) *macRig {
	m := newFakeMac()
	return startMacRig(t, m, newHUD(m, Options{}), newMacCtl())
}

func startMacRig(t testing.TB, m *fakeMac, h *HUD, ctl *macCtl) *macRig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &macRig{t: t, m: m, h: h, ctl: ctl, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- h.Run(ctx, ctl) }()
	t.Cleanup(func() {
		if !r.ended {
			if err := r.stop(); err != nil {
				t.Errorf("Run: %v", err)
			}
		}
	})
	r.main(func() {}) // the loop is up
	return r
}

// stop ends the HUD and returns what Run did.
func (r *macRig) stop() error {
	r.cancel()
	return r.wait()
}

func (r *macRig) wait() error {
	r.t.Helper()
	r.ended = true
	select {
	case err := <-r.done:
		return err
	case <-time.After(testWait):
		r.t.Fatal("Run did not return")
		return nil
	}
}

// main runs fn on the main thread, as AppKit would deliver an event.
func (r *macRig) main(fn func()) {
	r.t.Helper()
	done := make(chan struct{})
	select {
	case r.m.inject <- func() { defer close(done); fn() }:
		<-done
	case err := <-r.done:
		r.done <- err
		r.t.Fatalf("Run ended: %v", err)
	case <-time.After(testWait):
		r.t.Fatal("the main thread is stuck")
	}
}

// until waits for ok, which runs on the main thread.
func (r *macRig) until(what string, ok func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		var yes bool
		r.main(func() { yes = ok() })
		if yes {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("never happened: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// button waits for the panel over the live button with action a, once its question can be
// answered: input before that is stale by design.
func (r *macRig) button(a Action) *macPanel {
	r.t.Helper()
	var out *macPanel
	r.until("a button on screen", func() bool {
		for _, tg := range r.h.loop.targets {
			if p := tg.ops.(*macPanel); tg.inUse && tg.t.Action == a && p.p.(*fakePanel).visible {
				out = p
				return true
			}
		}
		return false
	})
	return out
}

// click presses and releases at the middle of a panel. own is input fazai injected itself.
func (r *macRig) click(p *macPanel, own bool) {
	r.t.Helper()
	time.Sleep(3 * time.Millisecond) // later than the binding of the button
	fp := p.p.(*fakePanel)
	for _, k := range []cocoa.PointerKind{cocoa.PointerMove, cocoa.PointerDown, cocoa.PointerUp} {
		r.main(func() {
			if fp.ignores || !fp.visible {
				return // the server gives it to the window below
			}
			fp.in(cocoa.Pointer{Kind: k, X: fp.at.W / 2, Y: fp.at.H / 2, At: r.m.uptime(), Own: own})
		})
	}
	r.main(func() {})
}

// idle waits until the HUD worked off everything asked of it so far.
func (r *macRig) idle() {
	r.t.Helper()
	time.Sleep(20 * time.Millisecond)
	r.main(func() {})
}
