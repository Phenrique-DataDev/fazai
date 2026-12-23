package ax

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	defaultTimeout   = 8 * time.Second
	defaultOpTimeout = 10 * time.Second
	// maxSetTextBytes bounds what SetText sends to another application.
	maxSetTextBytes = 64 << 10
	// settle is how long an application gets to show the effect of a focus or a new text.
	settle     = 300 * time.Millisecond
	settlePoll = 50 * time.Millisecond
)

// closeWait bounds how long Close waits for the request in progress. Each call to an application
// has a timeout of its own, well below it. Tests shorten it.
var closeWait = 5 * time.Second

var errClosed = errors.New("ax: Accessibility is closed")

// client is the Accessibility API as the engine and the Focuser use it. Implementations take one
// call at a time per element; none of the calls prompts for a permission.
type client[E comparable] interface {
	reader[E]
	// trusted reports whether fazai has the Accessibility permission.
	trusted() bool
	// windows lists the windows of an application on the current Space, minimized ones included.
	windows(pid int) ([]axWindow[E], error)
	// menuBar returns the application's menu bar.
	menuBar(pid int) (E, bool, error)
	// appFlag reads a boolean attribute of the application itself.
	appFlag(pid int, attr string) (bool, error)

	// The rest have a side effect in another application, and nothing else: whoever calls them
	// decides right before.
	perform(e E, action string) error
	setBool(e E, attr string, v bool) error
	setText(e E, text string) error
	setAppFlag(pid int, attr string, v bool) error
	// activate asks macOS to make the application active. It is only a request.
	activate(pid int) error
}

type snapshot[E comparable] struct {
	id      string
	pid     int
	root    E // the window: targets[0].el
	targets []target[E]
}

// outcome is what a request leaves behind. commit runs only when the caller received err, abort
// only when the caller gave up first; either may be nil. Both run before any later request.
type outcome struct {
	err           error
	commit, abort func()
}

// engine runs one request at a time, so a snapshot can never replace the refs between an action's
// check and its effect. Only the latest snapshot's refs are valid.
type engine[E comparable] struct {
	c         client[E]
	windows   desktop.Windows
	session   func() error
	act       func() error // nil only in tests
	self      int
	timeout   time.Duration
	opTimeout time.Duration

	gate chan struct{} // held by the request in progress; guards seq and cur
	quit chan struct{} // closed by Close
	once sync.Once

	seq uint64
	cur *snapshot[E]
}

func newEngine[E comparable](c client[E], cfg Config, self int) *engine[E] {
	g := &engine[E]{
		c: c, windows: cfg.Windows, session: cfg.Session, act: cfg.Act, self: self,
		timeout: cfg.Timeout, opTimeout: cfg.OpTimeout,
		gate: make(chan struct{}, 1), quit: make(chan struct{}),
	}
	if g.timeout <= 0 {
		g.timeout = defaultTimeout
	}
	if g.opTimeout <= 0 {
		g.opTimeout = defaultOpTimeout
	}
	return g
}

// An effect's fate, decided once: either the caller leaves first and it never starts, or it
// starts and the caller can no longer say that nothing happened.
const (
	effectPending int32 = iota
	effectStarted
	effectAbandoned
)

// run executes fn while holding the gate. fn calls begin right before its side effect and does
// nothing when begin fails. A caller whose context ends returns at once, although a call to a
// stuck application may take longer: with the context's error when the effect did not and will not
// start, and with ErrActionUnconfirmed when it did.
func (g *engine[E]) run(ctx context.Context, fn func(ok, begin func() error) outcome) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case g.gate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-g.quit:
		return errClosed
	}
	var fate atomic.Int32
	ok := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-g.quit:
			return errClosed
		default:
			return nil
		}
	}
	begin := func() error {
		if err := ok(); err != nil {
			return err
		}
		if !fate.CompareAndSwap(effectPending, effectStarted) {
			return context.Canceled
		}
		return nil
	}
	done := make(chan error) // unbuffered: a send succeeds only when the caller receives it
	go func() {
		defer func() { <-g.gate }()
		o := outcome{err: ok()}
		if o.err == nil {
			o = fn(ok, begin)
		}
		select {
		case done <- o.err:
			if o.commit != nil {
				o.commit()
			}
		case <-ctx.Done():
			if o.abort != nil {
				o.abort()
			}
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if fate.CompareAndSwap(effectPending, effectAbandoned) {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", ErrActionUnconfirmed, ctx.Err())
	}
}

// Close refuses later requests and releases every element. It waits at most closeWait for the
// request in progress. It may be called again.
func (g *engine[E]) Close() error {
	var err error
	g.once.Do(func() {
		close(g.quit)
		drop := func() {
			if g.cur != nil {
				releaseAll[E](g.c, g.cur.targets)
				g.cur = nil
			}
		}
		t := time.NewTimer(closeWait)
		defer t.Stop()
		select {
		case g.gate <- struct{}{}: // kept: nothing runs after Close
			drop()
		case <-t.C:
			go func() { g.gate <- struct{}{}; drop() }()
			err = fmt.Errorf("ax: Accessibility did not stop within %s; an application may be stuck", closeWait)
		}
	})
	return err
}

// allowed checks what every request needs: the permission, and a session the user is working in.
func (g *engine[E]) allowed() error {
	if g.session != nil {
		if err := g.session(); err != nil {
			return fmt.Errorf("ax: %w", err)
		}
	}
	if !g.c.trusted() {
		return ErrPermission
	}
	return nil
}

// start is the last step before a change: whether fazai may act is asked here and not earlier,
// because reading a slow application takes long enough for the user to take over.
func (g *engine[E]) start(begin func() error) error {
	if g.act != nil {
		if err := g.act(); err != nil {
			return fmt.Errorf("ax: %w", err)
		}
	}
	return begin()
}

// Snapshot reads the pruned tree of the focused window (q.PID 0) or of a window of q.PID, and the
// application's menu bar. A cancelled or timed-out read publishes nothing and leaves the previous
// refs valid.
func (g *engine[E]) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	if q.PID < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("ax: pid %d is invalid", q.PID)
	}
	if q.MaxNodes < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("ax: max nodes %d is invalid", q.MaxNodes)
	}
	limit := defaultMaxNodes
	if q.MaxNodes > 0 {
		limit = min(q.MaxNodes, hardMaxNodes)
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	fail := func(err error) (desktop.A11ySnapshot, error) {
		if parent.Err() != nil {
			return desktop.A11ySnapshot{}, parent.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return desktop.A11ySnapshot{}, fmt.Errorf("ax: reading the accessibility tree timed out after %s; the application may be busy", g.timeout)
		}
		return desktop.A11ySnapshot{}, err
	}
	if err := g.allowed(); err != nil {
		return fail(err)
	}
	win, err := g.window(ctx, q.PID)
	if err != nil {
		return fail(err)
	}
	if win.PID <= 0 {
		return fail(fmt.Errorf("ax: the window %q has no process id", win.Title))
	}
	if win.PID == g.self {
		return fail(errors.New("ax: fazai doesn't read its own windows"))
	}
	if win.Bounds.Empty() {
		return fail(fmt.Errorf("ax: the window %q is not on screen; focus it first", win.Title))
	}
	var snap desktop.A11ySnapshot
	err = g.run(ctx, func(ok, _ func() error) outcome {
		w := &walker[E]{
			r:         g.c,
			maxNodes:  limit,
			maxDepth:  defaultMaxDepth,
			maxVisits: defaultVisits,
			filter:    strings.ToLower(strings.TrimSpace(q.Filter)),
			stop:      ok,
		}
		if err := g.read(w, win, limit); err != nil {
			releaseAll[E](g.c, w.targets)
			return outcome{err: fmt.Errorf("ax: reading %q: %w", win.Title, err)}
		}
		g.seq++
		next := &snapshot[E]{
			id:  "ax-" + strconv.FormatUint(g.seq, 10) + "-" + rand.Text()[:12],
			pid: win.PID, root: w.targets[0].el, targets: w.targets,
		}
		snap = desktop.A11ySnapshot{ID: next.id, App: win.AppID, Window: win.Title, PID: win.PID, Nodes: w.out}
		return outcome{
			commit: func() {
				old := g.cur
				g.cur = next
				if old != nil {
					releaseAll[E](g.c, old.targets)
				}
			},
			abort: func() { releaseAll[E](g.c, next.targets) },
		}
	})
	if err != nil {
		return fail(err)
	}
	return snap, nil
}

// read walks the window, then the menu bar with what is left of the limit. Some of it is set
// aside for the menu bar, and more while a menu is open: that menu is what the user looks at.
func (g *engine[E]) read(w *walker[E], win desktop.Window, limit int) error {
	root, err := g.find(win)
	if err != nil {
		return err
	}
	n, err := w.load(root, true)
	if err != nil {
		g.c.release(root)
		return err
	}
	if n.minimized == yes {
		g.c.release(root)
		return errors.New("the window is minimized; focus it first")
	}
	clip := n.bounds
	if clip.Empty() {
		clip = win.Bounds
	}
	bar, hasBar, open := g.openMenu(w, win.PID)
	reserve := 0
	if hasBar {
		reserve = min(20, limit/4)
		if open {
			reserve = limit / 2
		}
	}
	w.maxNodes = limit - reserve
	if err := w.visit(root, n, 0, -1, clip, false); err != nil {
		if hasBar {
			g.c.release(bar)
		}
		return err
	}
	if !hasBar {
		return nil
	}
	w.maxNodes = limit
	w.maxVisits += maxChildren // a large window must not hide the menu bar
	bn, err := w.load(bar, false)
	if err != nil {
		g.c.release(bar)
		if w.stuck() {
			return err
		}
		return nil // the window alone is still useful
	}
	if len(w.out) >= limit {
		g.c.release(bar)
		return nil
	}
	return w.visit(bar, bn, 0, -1, desktop.Rect{}, true)
}

// openMenu returns the application's menu bar and whether one of its menus is open.
func (g *engine[E]) openMenu(w *walker[E], pid int) (bar E, ok, open bool) {
	bar, ok, err := g.c.menuBar(pid)
	if err != nil || !ok {
		_ = w.tolerate(err)
		return bar, false, false
	}
	items, err := g.c.children(bar, attrChildren, maxChildren)
	_ = w.tolerate(err)
	for _, it := range items {
		if !open && !w.stuck() {
			a, err := g.c.attrs(it)
			_ = w.tolerate(err)
			open = err == nil && a.selected == yes
		}
		g.c.release(it)
	}
	return bar, true, open
}

// find returns the accessibility element of a listed window.
func (g *engine[E]) find(win desktop.Window) (E, error) {
	var none E
	ws, err := g.c.windows(win.PID)
	if err != nil {
		return none, err
	}
	i, err := matchWindow(ws, Window{PID: win.PID, Title: win.Title, Bounds: win.Bounds, Front: win.Focused})
	for j := range ws {
		if err != nil || j != i {
			g.c.release(ws[j].el)
		}
	}
	if err != nil {
		return none, err
	}
	return ws[i].el, nil
}

// window picks the window to read: the focused one, or for a pid its focused window when it has
// focus and otherwise its first window.
func (g *engine[E]) window(ctx context.Context, pid int) (desktop.Window, error) {
	if g.windows == nil {
		return desktop.Window{}, errors.New("ax: no window source is configured")
	}
	if pid == 0 {
		w, ok, err := g.windows.Focused(ctx)
		if err != nil {
			return desktop.Window{}, fmt.Errorf("ax: finding the focused window: %w", err)
		}
		if !ok {
			return desktop.Window{}, errors.New("ax: no window has focus; focus one or pass a pid")
		}
		return w, nil
	}
	ws, err := g.windows.List(ctx)
	if err != nil {
		return desktop.Window{}, fmt.Errorf("ax: listing windows: %w", err)
	}
	var first *desktop.Window
	for i := range ws {
		if ws[i].PID != pid {
			continue
		}
		if ws[i].Focused {
			return ws[i], nil
		}
		if first == nil {
			first = &ws[i]
		}
	}
	if first == nil {
		return desktop.Window{}, fmt.Errorf("ax: process %d has no window on the desktop", pid)
	}
	return *first, nil
}

func describe(n info) string {
	name := clean(n.name, 60)
	if name == "" {
		return "unnamed " + n.roleName()
	}
	return fmt.Sprintf("%s %q", n.roleName(), name)
}

func stale(n info, why string) error {
	return fmt.Errorf("%w: the %s %s", desktop.ErrStaleSnapshot, describe(n), why)
}

// prepare finds a ref of the latest snapshot and checks, live, that it is still the element the
// snapshot described: same role, name and actions, enabled and on screen, in a window that is
// still open.
func (g *engine[E]) prepare(snapshotID string, ref int) (target[E], error) {
	cur := g.cur
	if cur == nil || snapshotID == "" || cur.id != snapshotID {
		return target[E]{}, fmt.Errorf("%w (snapshot %q is not the latest)", desktop.ErrStaleSnapshot, snapshotID)
	}
	if ref < 0 || ref >= len(cur.targets) {
		return target[E]{}, fmt.Errorf("ax: ref %d is outside snapshot %s (valid: 0..%d)", ref, snapshotID, len(cur.targets)-1)
	}
	if err := g.allowed(); err != nil {
		return target[E]{}, err
	}
	t := cur.targets[ref]
	win, err := g.c.attrs(cur.root)
	if errors.Is(err, errGone) {
		return t, fmt.Errorf("%w: the window closed", desktop.ErrStaleSnapshot)
	}
	if err != nil {
		return t, fmt.Errorf("ax: reading the window: %w", err)
	}
	if win.minimized == yes {
		return t, errors.New("ax: the window is minimized; focus it and take a new snapshot")
	}
	w := &walker[E]{r: g.c}
	now, err := w.load(t.el, false)
	if errors.Is(err, errGone) {
		return t, stale(t.info, "is gone")
	}
	if err != nil {
		return t, fmt.Errorf("ax: reading the %s: %w", describe(t.info), err)
	}
	if w.busy > 0 {
		return t, fmt.Errorf("ax: reading the %s: %w", describe(t.info), errBusy)
	}
	if now.role != t.info.role || now.subrole != t.info.subrole || now.name != t.info.name ||
		now.secure() != t.info.secure() || !slices.Equal(now.actions(), t.info.actions()) || now.canType != t.info.canType {
		return t, stale(t.info, "changed")
	}
	if now.disabled() {
		return t, fmt.Errorf("ax: the %s is disabled", describe(t.info))
	}
	gone := now.bounds.Empty() && !t.info.bounds.Empty()
	if !t.free && !now.bounds.Empty() && !win.bounds.Empty() {
		gone = intersect(now.bounds, win.bounds).Empty()
	}
	if gone {
		return t, fmt.Errorf("ax: the %s is not on screen", describe(t.info))
	}
	t.info = now
	return t, nil
}

// failed turns the error of the one call that changes something into the one Do and SetText
// report. Only an answer that means "I don't do that" is definite. After anything else the
// application may have acted, also when the element is gone: a button that closes its own window
// ends like that.
func failed(n info, err error, what string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errUnsupported), errors.Is(err, errRefused), errors.Is(err, ErrPermission):
		return fmt.Errorf("ax: %s on the %s: %w", what, describe(n), err)
	}
	return unconfirmed(n, err, what)
}

// unconfirmed is for every error after the change was sent and accepted: whatever a later read
// says, "I don't support this" included, it doesn't take the change back.
func unconfirmed(n info, err error, what string) error {
	return fmt.Errorf("%w (%s on the %s): %w", ErrActionUnconfirmed, what, describe(n), err)
}

// Do performs an action the node advertised, matched case-insensitively, or "focus" on a focusable
// node. If the application does not answer in time the error wraps ErrActionUnconfirmed: the
// action may have happened.
func (g *engine[E]) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	want := strings.ToLower(strings.TrimSpace(action))
	if want == "" {
		return errors.New("ax: action is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, g.opTimeout)
	defer cancel()
	return g.run(ctx, func(ok, begin func() error) outcome {
		t, err := g.prepare(snapshotID, ref)
		if err != nil {
			return outcome{err: err}
		}
		if want == "focus" {
			return outcome{err: g.focus(t, ok, begin)}
		}
		var call func() error
		acts := t.info.actions()
		if slices.Contains(acts, want) {
			switch want {
			case "select":
				call = func() error { return g.c.setBool(t.el, attrSelected, true) }
			case "expand", "collapse":
				call = func() error { return g.c.setBool(t.el, t.info.expandAttr, want == "expand") }
			default:
				for _, a := range actionNames {
					if a.name == want {
						call = func() error { return g.c.perform(t.el, a.ax) }
					}
				}
			}
		}
		if call == nil {
			avail := strings.Join(acts, ", ")
			if avail == "" {
				avail = "none"
			}
			return outcome{err: fmt.Errorf("ax: action %q is not available on the %s (available: %s)", action, describe(t.info), avail)}
		}
		if err := g.start(begin); err != nil {
			return outcome{err: err}
		}
		return outcome{err: failed(t.info, call(), want)}
	})
}

// focus gives an element the keyboard focus and checks that it took it.
func (g *engine[E]) focus(t target[E], ok, begin func() error) error {
	if !t.info.canKey {
		return fmt.Errorf("ax: the %s cannot take keyboard focus", describe(t.info))
	}
	if err := g.start(begin); err != nil {
		return err
	}
	if err := failed(t.info, g.c.setBool(t.el, attrFocused, true), "focus"); err != nil {
		return err
	}
	took, err := g.settled(ok, func() (bool, error) {
		a, err := g.c.attrs(t.el)
		return a.focused == yes, err
	})
	if err != nil {
		return unconfirmed(t.info, err, "focus")
	}
	if !took {
		return fmt.Errorf("ax: the %s did not take focus", describe(t.info))
	}
	return nil
}

// settled polls check until it holds or the application had its time.
func (g *engine[E]) settled(ok func() error, check func() (bool, error)) (bool, error) {
	for end := time.Now().Add(settle); ; time.Sleep(settlePoll) {
		if err := ok(); err != nil {
			return false, err
		}
		done, err := check()
		if done || err != nil {
			return done, err
		}
		if time.Now().After(end) {
			return false, nil
		}
	}
}

// SetText replaces the text of an editable node. Some applications accept a new value and ignore
// it, so the text is read back, except from a protected field.
func (g *engine[E]) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("ax: set text: the text must be valid UTF-8 without NUL characters")
	}
	if len(text) > maxSetTextBytes {
		return fmt.Errorf("ax: set text: %d bytes is over the %d limit", len(text), maxSetTextBytes)
	}
	ctx, cancel := context.WithTimeout(ctx, g.opTimeout)
	defer cancel()
	return g.run(ctx, func(ok, begin func() error) outcome {
		t, err := g.prepare(snapshotID, ref)
		if err != nil {
			return outcome{err: err}
		}
		if !t.info.canType {
			return outcome{err: fmt.Errorf("ax: the %s is not editable", describe(t.info))}
		}
		// An editable element that has no value is an empty one.
		read := func() (string, error) {
			v, err := g.c.value(t.el)
			if errors.Is(err, errUnsupported) {
				return "", nil
			}
			return v.text, err
		}
		before, known := "", false
		if !t.info.secure() {
			before, err = read()
			known = err == nil
		}
		if err := g.start(begin); err != nil {
			return outcome{err: err}
		}
		if err := failed(t.info, g.c.setText(t.el, text), "set text"); err != nil {
			return outcome{err: err}
		}
		if !known || sameText(before, text) {
			return outcome{} // nothing to compare with
		}
		changed, err := g.settled(ok, func() (bool, error) {
			now, err := read()
			return now != before && (now != "" || text == ""), err
		})
		if errors.Is(err, errProtected) {
			return outcome{}
		}
		if err != nil {
			return outcome{err: unconfirmed(t.info, err, "set text")}
		}
		if !changed {
			return outcome{err: fmt.Errorf("%w: the %s still shows its old text, or none", ErrActionUnconfirmed, describe(t.info))}
		}
		return outcome{}
	})
}

// sameText reports whether a value already looks like the text to set. A value is read only up to
// textUnits, so one that long is compared by its beginning. A shorter one is whole: adding to it is
// a change like any other.
func sameText(shown, text string) bool {
	if shown == text {
		return true
	}
	units := 0
	for _, r := range shown {
		units += utf16.RuneLen(r)
	}
	return units >= textUnits-1 && strings.HasPrefix(text, shown) // one less when a pair was cut
}
