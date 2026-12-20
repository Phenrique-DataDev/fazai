//go:build windows

package uia

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Config tunes a Backend.
type Config struct {
	// Windows supplies the focused window and the windows of a process (win32.Windows).
	Windows desktop.Windows
	// Timeout bounds one snapshot (default 8 s); OpTimeout one Do or SetText (default 10 s).
	Timeout   time.Duration
	OpTimeout time.Duration
}

// Backend implements desktop.A11y with UI Automation. Every COM call runs on one worker thread in
// the multithreaded apartment, one request at a time, so a snapshot can never replace the refs
// between an action's check and its effect. Only the latest snapshot's refs are valid.
type Backend struct {
	cfg Config

	once    sync.Once
	reqs    chan func(*automation)
	initErr error

	mu  sync.Mutex // guards seq and cur's identity for callers; cur's elements belong to the worker
	seq uint64
	cur *snapshot
}

type snapshot struct {
	id      string
	targets []target[uintptr]
}

var _ desktop.A11y = (*Backend)(nil)

// New returns a Backend. UI Automation starts on first use.
func New(cfg Config) *Backend {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 8 * time.Second
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = 10 * time.Second
	}
	return &Backend{cfg: cfg}
}

func (b *Backend) start() {
	ready := make(chan struct{})
	b.reqs = make(chan func(*automation))
	go func() {
		// COM objects created here are used only here: the thread never changes under them.
		runtime.LockOSThread()
		uninit, err := winsys.InitCOM()
		var a *automation
		if err == nil {
			a, err = newAutomation()
		}
		b.initErr = err
		close(ready)
		if err != nil {
			if uninit != nil {
				uninit()
			}
			return
		}
		for fn := range b.reqs {
			fn(a)
		}
	}()
	<-ready
}

// run executes fn on the worker. The worker takes one request at a time; a request whose caller
// gave up before it started is skipped, and fn sees the caller's context to stop early.
func (b *Backend) run(ctx context.Context, fn func(a *automation) error) error {
	b.once.Do(b.start)
	if b.initErr != nil {
		return b.initErr
	}
	done := make(chan error, 1)
	req := func(a *automation) {
		if err := ctx.Err(); err != nil {
			done <- err
			return
		}
		done <- fn(a)
	}
	select {
	case b.reqs <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Snapshot reads the pruned tree of the focused window (q.PID 0) or of a window of q.PID.
func (b *Backend) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	if q.PID < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("uia: pid %d is invalid", q.PID)
	}
	if q.MaxNodes < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("uia: max nodes %d is invalid", q.MaxNodes)
	}
	limit := defaultMaxNodes
	if q.MaxNodes > 0 {
		limit = min(q.MaxNodes, hardMaxNodes)
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	win, err := b.window(ctx, q.PID)
	if err != nil {
		return desktop.A11ySnapshot{}, err
	}
	hwnd, err := win32.Handle(win.ID)
	if err != nil {
		return desktop.A11ySnapshot{}, err
	}
	var snap desktop.A11ySnapshot
	err = b.run(ctx, func(a *automation) error {
		root, err := a.fromWindow(hwnd)
		if err != nil {
			return err
		}
		rootInfo, err := a.info(root)
		if err != nil {
			a.release(root)
			return fmt.Errorf("uia: reading %q: %w", win.Title, err)
		}
		w := &walker[uintptr]{
			t:         a,
			maxNodes:  limit,
			maxDepth:  defaultMaxDepth,
			maxVisits: defaultVisits,
			filter:    strings.ToLower(strings.TrimSpace(q.Filter)),
			clip:      rootInfo.bounds,
			stop:      ctx.Err,
		}
		if err := w.visit(root, rootInfo, 0, -1); err != nil {
			releaseAll(w.targets)
			return err
		}
		if err := ctx.Err(); err != nil {
			releaseAll(w.targets)
			return err
		}
		b.mu.Lock()
		b.seq++
		id := "uia-" + strconv.FormatUint(b.seq, 10) + "-" + rand.Text()[:12]
		old := b.cur
		b.cur = &snapshot{id: id, targets: w.targets}
		b.mu.Unlock()
		if old != nil {
			releaseAll(old.targets)
		}
		snap = desktop.A11ySnapshot{ID: id, App: win.AppID, Window: win.Title, PID: win.PID, Nodes: w.out}
		return nil
	})
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		return desktop.A11ySnapshot{}, fmt.Errorf("uia: reading the accessibility tree timed out after %s; the application may be busy", b.cfg.Timeout)
	}
	return snap, err
}

func releaseAll(ts []target[uintptr]) {
	for _, t := range ts {
		winsys.Release(t.el)
	}
}

// window picks the window to read: the focused one, or for a pid its focused window when it has
// focus and otherwise its first switchable window.
func (b *Backend) window(ctx context.Context, pid int) (desktop.Window, error) {
	if b.cfg.Windows == nil {
		return desktop.Window{}, errors.New("uia: no window source is configured")
	}
	if pid == 0 {
		w, ok, err := b.cfg.Windows.Focused(ctx)
		if err != nil {
			return desktop.Window{}, fmt.Errorf("uia: finding the focused window: %w", err)
		}
		if !ok {
			return desktop.Window{}, errors.New("uia: no window has focus; focus one or pass a pid")
		}
		return w, nil
	}
	ws, err := b.cfg.Windows.List(ctx)
	if err != nil {
		return desktop.Window{}, fmt.Errorf("uia: listing windows: %w", err)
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
		return desktop.Window{}, fmt.Errorf("uia: process %d has no window on the desktop", pid)
	}
	return *first, nil
}

func describe(n info) string {
	name := clean(n.name, 60)
	if name == "" {
		return "unnamed " + n.role()
	}
	return fmt.Sprintf("%s %q", n.role(), name)
}

// prepare finds a ref of the latest snapshot and checks, live, that it is still the element the
// snapshot described: same control type and name, enabled and on screen. It runs on the worker.
func (b *Backend) prepare(snapshotID string, ref int) (target[uintptr], error) {
	b.mu.Lock()
	cur := b.cur
	b.mu.Unlock()
	if cur == nil || cur.id != snapshotID {
		return target[uintptr]{}, desktop.ErrStaleSnapshot
	}
	if ref < 0 || ref >= len(cur.targets) {
		return target[uintptr]{}, fmt.Errorf("uia: ref %d is not in snapshot %s", ref, snapshotID)
	}
	t := cur.targets[ref]
	now, err := readCurrent(t.el)
	if err != nil {
		if gone(err) {
			return t, fmt.Errorf("%w: the %s is gone", desktop.ErrStaleSnapshot, describe(t.info))
		}
		return t, fmt.Errorf("uia: reading the %s: %w", describe(t.info), err)
	}
	if now.ctype != t.info.ctype || now.name != t.info.name {
		return t, fmt.Errorf("%w: the %s changed", desktop.ErrStaleSnapshot, describe(t.info))
	}
	if !now.enabled {
		return t, fmt.Errorf("uia: the %s is disabled", describe(t.info))
	}
	if now.offscreen {
		return t, fmt.Errorf("uia: the %s is not on screen", describe(t.info))
	}
	return t, nil
}

// Do performs an action the node advertised ("click", "toggle", "select", "expand", "collapse"),
// matched case-insensitively, or "focus" on a focusable node.
func (b *Backend) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	want := strings.ToLower(strings.TrimSpace(action))
	if want == "" {
		return errors.New("uia: action is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.OpTimeout)
	defer cancel()
	return b.run(ctx, func(a *automation) error {
		t, err := b.prepare(snapshotID, ref)
		if err != nil {
			return err
		}
		if want == "focus" {
			if !t.info.focusable {
				return fmt.Errorf("uia: the %s cannot take keyboard focus", describe(t.info))
			}
			return act(t, winsys.Call(t.el, slotSetFocus), "focus")
		}
		if !slices.Contains(t.info.actions(), want) {
			return fmt.Errorf("uia: action %q is not available on the %s (available: %s)", action, describe(t.info), strings.Join(t.info.actions(), ", "))
		}
		var id, slot uintptr
		iid := &iidInvokePattern
		switch want {
		case "click":
			id, slot = patternInvoke, slotInvoke
		case "toggle":
			id, iid, slot = patternToggle, &iidTogglePattern, slotToggle
		case "select":
			id, iid, slot = patternSelectionItem, &iidSelectionItemPattern, slotSelect
		case "expand":
			id, iid, slot = patternExpandCollapse, &iidExpandCollapsePattern, slotExpand
		case "collapse":
			id, iid, slot = patternExpandCollapse, &iidExpandCollapsePattern, slotCollapse
		}
		p, err := pattern(t.el, id, iid)
		if err != nil {
			return act(t, err, want)
		}
		defer winsys.Release(p)
		return act(t, winsys.Call(p, int(slot)), want)
	})
}

// act turns the result of an action call into the error Do reports.
func act(t target[uintptr], res error, what string) error {
	var hr winsys.HRESULT
	if errors.As(res, &hr) && !hr.Failed() {
		return nil
	}
	if res == nil {
		return nil
	}
	if gone(res) {
		return fmt.Errorf("%w: the %s is gone", desktop.ErrStaleSnapshot, describe(t.info))
	}
	return fmt.Errorf("uia: %s on the %s: %w", what, describe(t.info), res)
}

// SetText replaces an editable node's value through its Value pattern.
func (b *Backend) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	ctx, cancel := context.WithTimeout(ctx, b.cfg.OpTimeout)
	defer cancel()
	return b.run(ctx, func(a *automation) error {
		t, err := b.prepare(snapshotID, ref)
		if err != nil {
			return err
		}
		if !t.info.editable() {
			return fmt.Errorf("uia: the %s is not editable", describe(t.info))
		}
		p, err := pattern(t.el, patternValue, &iidValuePattern)
		if err != nil {
			return act(t, err, "set text")
		}
		defer winsys.Release(p)
		s, err := winsys.NewBSTR(text)
		if err != nil {
			return fmt.Errorf("uia: set text: %w", err)
		}
		defer winsys.FreeBSTR(s)
		return act(t, winsys.Call(p, slotSetValue, uintptr(s)), "set text")
	})
}

// Ping starts UI Automation if needed and reads the desktop's root element, for fazai doctor.
func (b *Backend) Ping(ctx context.Context) error {
	return b.run(ctx, func(a *automation) error {
		var root uintptr
		if hr := winsys.Call(a.auto, slotGetRootElement, uintptr(unsafe.Pointer(&root))); hr.Failed() {
			return winsys.Check("uia: desktop root element", hr)
		}
		winsys.Release(root)
		return nil
	})
}
