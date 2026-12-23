//go:build linux

package atspi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Config tunes a Backend. Every limit has a default and a hard ceiling, so no configuration can ask
// for an unbounded walk.
type Config struct {
	// Dial opens the accessibility bus. Default: Dial, the real bus via godbus.
	Dial func(ctx context.Context) (Transport, error)
	// Windows supplies the focused window's pid and, on Wayland, the window rectangle that
	// window-relative extents are added to. Without it only explicit-pid snapshots work and no node
	// has bounds.
	Windows desktop.Windows

	MaxNodes    int // emitted nodes when the query sets none (default 150, at most 1000)
	MaxDepth    int // tree depth below the window (default 30, at most 64)
	MaxChildren int // children read per node (default 100, at most 1000)
	MaxVisits   int // accessibles fetched per snapshot, emitted or not (default 1500, at most 10000)
	MaxApps     int // applications examined when looking for a pid (default 256, at most 1024)
	MaxWindows  int // windows examined per snapshot (default 32, at most 128)
	ValueLimit  int // runes kept of a node's text or value (default 200, at most 4096)

	Timeout       time.Duration // one snapshot, including waiting for the operation gate (default 8 s)
	OpTimeout     time.Duration // one Do or SetText, including waiting for the gate (default 10 s)
	ActionTimeout time.Duration // wait for an app to answer an action (default 2 s)
	// ElementTimeout bounds one call about one element inside the tree (default 2 s). An app
	// answers those in milliseconds; a stuck element is left out instead of costing the snapshot.
	ElementTimeout time.Duration
}

const (
	hardMaxNodes    = 1000
	hardMaxDepth    = 64
	hardMaxChildren = 1000
	hardMaxVisits   = 10000
	hardMaxApps     = 1024
	hardMaxWindows  = 128
	hardMaxValue    = 4096
	maxTextBytes    = 64 << 10
)

func clampDefault(v, def, ceiling int) int {
	if v <= 0 {
		return def
	}
	return min(v, ceiling)
}

func (c *Config) defaults() {
	c.MaxNodes = clampDefault(c.MaxNodes, 150, hardMaxNodes)
	c.MaxDepth = clampDefault(c.MaxDepth, 30, hardMaxDepth)
	c.MaxChildren = clampDefault(c.MaxChildren, 100, hardMaxChildren)
	c.MaxVisits = clampDefault(c.MaxVisits, 1500, hardMaxVisits)
	c.MaxApps = clampDefault(c.MaxApps, 256, hardMaxApps)
	c.MaxWindows = clampDefault(c.MaxWindows, 32, hardMaxWindows)
	c.ValueLimit = clampDefault(c.ValueLimit, 200, hardMaxValue)
	if c.Timeout <= 0 {
		c.Timeout = 8 * time.Second
	}
	if c.OpTimeout <= 0 {
		c.OpTimeout = 10 * time.Second
	}
	if c.ActionTimeout <= 0 {
		c.ActionTimeout = 2 * time.Second
	}
	if c.ElementTimeout <= 0 {
		c.ElementTimeout = 2 * time.Second
	}
	if c.Dial == nil {
		c.Dial = Dial
	}
}

// Backend implements desktop.A11y. It is safe for concurrent use. Snapshot, Do and SetText run one
// at a time through a context-aware gate, so a snapshot can never replace the refs between an
// action's last check and its effect. Only the latest snapshot's refs are valid, and a reset or
// closed bus invalidates them.
type Backend struct {
	cfg  Config
	gate chan struct{}

	mu  sync.Mutex // guards the fields below
	tr  Transport
	gen uint64 // changes whenever tr is replaced or dropped
	seq uint64
	cur *current
}

type current struct {
	id      string
	gen     uint64
	targets []target
}

var _ desktop.A11y = (*Backend)(nil)

// New returns a Backend. It does not touch the bus until the first call, so a daemon can start
// before the accessibility bus exists.
func New(cfg Config) *Backend {
	cfg.defaults()
	return &Backend{cfg: cfg, gate: make(chan struct{}, 1)}
}

// acquire takes the operation gate or gives up when ctx ends.
func (b *Backend) acquire(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case b.gate <- struct{}{}:
		return func() { <-b.gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close drops the bus connection and every ref. It does not wait for the gate, so it can interrupt
// a stuck operation; the Backend redials on the next call.
func (b *Backend) Close() error {
	b.mu.Lock()
	tr := b.tr
	b.tr, b.cur = nil, nil
	b.gen++
	b.mu.Unlock()
	if tr != nil {
		return tr.Close()
	}
	return nil
}

// transport returns the live bus, dialing if needed. A new bus invalidates all refs. The caller
// holds the gate, so dials never overlap.
func (b *Backend) transport(ctx context.Context) (Transport, uint64, error) {
	b.mu.Lock()
	if b.tr != nil {
		tr, gen := b.tr, b.gen
		b.mu.Unlock()
		return tr, gen, nil
	}
	dialGen := b.gen
	b.mu.Unlock()

	tr, err := b.cfg.Dial(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		if !errors.Is(err, ErrNoBus) {
			err = fmt.Errorf("%w: %v", ErrNoBus, err)
		}
		return nil, 0, fmt.Errorf("%w (the accessibility bus comes with at-spi2-core; start a session that runs it)", err)
	}
	if tr == nil {
		return nil, 0, fmt.Errorf("%w: dial returned no transport", ErrNoBus)
	}
	// Dial may have outlived ctx or a Close. Install the bus only if neither happened; otherwise it
	// is a late arrival nobody asked for and is closed right here, never kept or handed on.
	b.mu.Lock()
	if err := ctx.Err(); err != nil || b.gen != dialGen || b.tr != nil {
		b.mu.Unlock()
		tr.Close()
		if err != nil {
			return nil, 0, err
		}
		return nil, 0, errors.New("atspi: the accessibility bus connection was reset while connecting; try again")
	}
	b.tr, b.cur = tr, nil
	b.gen++
	gen := b.gen
	b.mu.Unlock()
	return tr, gen, nil
}

// drop forgets the bus of generation gen after it reported itself dead, together with all refs.
func (b *Backend) drop(gen uint64) {
	b.mu.Lock()
	var tr Transport
	if b.gen == gen {
		tr = b.tr
		b.tr, b.cur = nil, nil
		b.gen++
	}
	b.mu.Unlock()
	if tr != nil {
		tr.Close()
	}
}

func (b *Backend) sameGen(gen uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gen == gen
}

func newSnapshotID(seq uint64) string {
	return "a11y-" + strconv.FormatUint(seq, 10) + "-" + rand.Text()[:12]
}

// Snapshot reads the pruned accessibility tree of one application window: the focused window's
// when q.PID is 0, otherwise a window of that process. It returns the whole tree or an error;
// a cancelled or timed-out read publishes nothing and leaves the previous refs as they were.
func (b *Backend) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	if q.PID < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("atspi: pid %d is invalid", q.PID)
	}
	if q.MaxNodes < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("atspi: max nodes %d is invalid", q.MaxNodes)
	}
	if err := ctx.Err(); err != nil {
		return desktop.A11ySnapshot{}, err
	}
	limit := b.cfg.MaxNodes
	if q.MaxNodes > 0 {
		limit = min(q.MaxNodes, hardMaxNodes)
	}

	callCtx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()

	fail := func(err error) (desktop.A11ySnapshot, error) {
		if ctx.Err() != nil {
			return desktop.A11ySnapshot{}, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return desktop.A11ySnapshot{}, fmt.Errorf("atspi: reading the accessibility tree timed out after %s; another accessibility operation or the application may be stuck", b.cfg.Timeout)
		}
		return desktop.A11ySnapshot{}, err
	}

	release, err := b.acquire(callCtx)
	if err != nil {
		return fail(err)
	}
	defer release()

	pid, wantTitle, err := b.resolvePID(callCtx, q.PID)
	if err != nil {
		return fail(err)
	}
	tr, gen, err := b.transport(callCtx)
	if err != nil {
		return fail(err)
	}
	snap, targets, err := b.readFrom(callCtx, tr, pid, wantTitle, q.Filter, limit)
	if err != nil {
		if errors.Is(err, ErrClosed) {
			b.drop(gen)
		}
		return fail(err)
	}
	if err := callCtx.Err(); err != nil {
		return fail(err)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	// Checked under the lock that publishes: a deadline or Close landing now still publishes nothing.
	if err := callCtx.Err(); err != nil {
		return fail(err)
	}
	if b.gen != gen {
		return desktop.A11ySnapshot{}, errors.New("atspi: the accessibility bus connection was reset while reading; try again")
	}
	b.seq++
	snap.ID = newSnapshotID(b.seq)
	b.cur = &current{id: snap.ID, gen: gen, targets: targets}
	return snap, nil
}

// resolvePID decides which process to read and which window title to prefer.
func (b *Backend) resolvePID(ctx context.Context, pid int) (int, string, error) {
	if pid > 0 {
		title := ""
		if b.cfg.Windows != nil {
			if w, ok, err := b.cfg.Windows.Focused(ctx); err == nil && ok && w.PID == pid {
				title = w.Title
			}
		}
		return pid, title, nil
	}
	if b.cfg.Windows == nil {
		return 0, "", errors.New("atspi: the focused window is unknown because no window source is configured; pass a pid")
	}
	w, ok, err := b.cfg.Windows.Focused(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("atspi: finding the focused window: %w", err)
	}
	if !ok {
		return 0, "", errors.New("atspi: no window has focus; focus one or pass a pid")
	}
	if w.PID <= 0 {
		return 0, "", errors.New("atspi: the compositor did not report the focused window's process id; pass a pid")
	}
	return w.PID, w.Title, nil
}

func (b *Backend) readFrom(ctx context.Context, tr Transport, pid int, wantTitle, filter string, limit int) (desktop.A11ySnapshot, []target, error) {
	w := &walker{
		tr:          tr,
		maxNodes:    limit,
		maxDepth:    b.cfg.MaxDepth,
		maxChildren: b.cfg.MaxChildren,
		maxVisits:   b.cfg.MaxVisits,
		valueLimit:  b.cfg.ValueLimit,
		filter:      strings.ToLower(strings.TrimSpace(filter)),
		seen:        map[Object]bool{},
	}

	apps, err := b.appsForPID(ctx, w, pid)
	if err != nil {
		return desktop.A11ySnapshot{}, nil, err
	}

	// Candidate windows across every connection the process owns.
	var wins []nodeInfo
	unreadable := 0
	for _, app := range apps {
		count := 0
		if v, err := tr.Property(ctx, app, ifAccessible, "ChildCount"); err != nil {
			return desktop.A11ySnapshot{}, nil, fmt.Errorf("atspi: counting the windows of process %d: %w", pid, err)
		} else if n, ok := asInt(v); ok && n >= 0 {
			count = n
		} else {
			return desktop.A11ySnapshot{}, nil, malformed("window count")
		}
		kids, err := w.children(ctx, app, count, b.cfg.MaxWindows, true)
		if err != nil {
			return desktop.A11ySnapshot{}, nil, fmt.Errorf("atspi: listing the windows of process %d: %w", pid, err)
		}
		for _, k := range kids {
			if len(wins)+unreadable >= b.cfg.MaxWindows {
				break
			}
			info := w.fetch(ctx, k, true)
			if info.err != nil {
				return desktop.A11ySnapshot{}, nil, info.err
			}
			if info.skip {
				unreadable++
				continue
			}
			info.app = app
			wins = append(wins, info)
		}
	}
	if len(wins) == 0 {
		return desktop.A11ySnapshot{}, nil, fmt.Errorf("%w: process %d has %d window(s) on the accessibility bus but none could be read%s",
			ErrNoContent, pid, unreadable, chromiumHint(ctx, tr, apps[0], true))
	}

	root := chooseWindow(wins, wantTitle)
	if root == nil {
		return desktop.A11ySnapshot{}, nil, fmt.Errorf("%w: process %d has %d window(s) but none is visible (minimised, or on a workspace that is not shown)",
			ErrNoContent, pid, len(wins))
	}
	appName := ""
	if v, err := tr.Property(ctx, root.app, ifAccessible, "Name"); err == nil {
		appName, _ = asString(v)
		appName = clean(appName, nameLimit)
	} else if isFatal(err) {
		return desktop.A11ySnapshot{}, nil, err
	}

	w.origin = b.windowOrigin(ctx, pid, root, countShowing(wins))
	w.wantExt = !w.origin.Empty()
	w.seen[root.obj] = true
	inTree := &elementTransport{Transport: tr, limit: b.cfg.ElementTimeout}
	w.tr = inTree
	if err := w.visit(ctx, root, 0, -1); err != nil {
		return desktop.A11ySnapshot{}, nil, err
	}
	w.truncated = w.truncated || inTree.slow.Load()
	if len(w.out) <= 1 && root.childCount == 0 {
		return desktop.A11ySnapshot{}, nil, fmt.Errorf("%w: %q has an empty accessibility tree%s", ErrNoContent, root.name, chromiumHint(ctx, tr, root.app, false))
	}
	return desktop.A11ySnapshot{App: appName, Window: root.name, PID: pid, Nodes: w.out, Truncated: w.truncated}, w.targets, nil
}

// appsForPID lists the registry (bounded) and returns the applications owned by pid.
func (b *Backend) appsForPID(ctx context.Context, w *walker, pid int) ([]Object, error) {
	v, err := w.tr.Property(ctx, registryRoot, ifAccessible, "ChildCount")
	if err != nil {
		return nil, fmt.Errorf("atspi: counting applications: %w", err)
	}
	count, ok := asInt(v)
	if !ok || count < 0 {
		return nil, fmt.Errorf("atspi: counting applications: %w", malformed("application count"))
	}
	all, err := w.children(ctx, registryRoot, count, b.cfg.MaxApps, true)
	if err != nil {
		return nil, fmt.Errorf("atspi: listing applications: %w", err)
	}
	var match []Object
	unknown := 0
	for _, a := range all {
		p, err := w.tr.ProcessID(ctx, a.Dest)
		if err != nil {
			if isFatal(err) {
				return nil, err
			}
			unknown++
			continue
		}
		if p == pid {
			match = append(match, a)
		}
	}
	if len(match) == 0 {
		note := ""
		if count > len(all) {
			note = fmt.Sprintf(" (only the first %d of %d were checked)", len(all), count)
		}
		if unknown > 0 {
			note += fmt.Sprintf(" (%d had no readable process id)", unknown)
		}
		return nil, fmt.Errorf("atspi: no accessible application for process %d among %d registered%s; "+
			"the app may not expose accessibility, or it runs in a sandbox that hides its pid. "+
			"Chromium and Electron apps need --force-renderer-accessibility", pid, len(all), note)
	}
	return match, nil
}

func countShowing(wins []nodeInfo) int {
	n := 0
	for i := range wins {
		if wins[i].st.onScreen() {
			n++
		}
	}
	return n
}

// chooseWindow picks the window to read: the one titled like the compositor's window, else the
// active one, else the first showing one, else nil.
func chooseWindow(wins []nodeInfo, title string) *nodeInfo {
	if title != "" {
		for i := range wins {
			if wins[i].name == clean(title, nameLimit) && wins[i].st.onScreen() {
				return &wins[i]
			}
		}
	}
	for i := range wins {
		if wins[i].st.has(stActive) && wins[i].st.onScreen() {
			return &wins[i]
		}
	}
	for i := range wins {
		if wins[i].st.onScreen() {
			return &wins[i]
		}
	}
	return nil // never fall back to a window that is not showing
}

// windowOrigin returns the compositor rectangle of root's window when node extents can be placed
// on the desktop with certainty, and an empty Rect otherwise. It requires: a window source, exactly
// one compositor window that matches root (same pid and title, or the only window of both
// sides), a visible rectangle, and window-relative extents that look window-relative (the root
// sits at 0,0 and has the compositor window's size within a tolerance).
func (b *Backend) windowOrigin(ctx context.Context, pid int, root *nodeInfo, showing int) desktop.Rect {
	if b.cfg.Windows == nil || !root.haveExt {
		return desktop.Rect{}
	}
	list, err := b.cfg.Windows.List(ctx)
	if err != nil {
		return desktop.Rect{}
	}
	var ofPID, titled []desktop.Window
	for _, w := range list {
		if w.PID != pid {
			continue
		}
		ofPID = append(ofPID, w)
		if root.name != "" && clean(w.Title, nameLimit) == root.name {
			titled = append(titled, w)
		}
	}
	match := titled
	if len(match) == 0 && len(ofPID) == 1 && showing == 1 {
		match = ofPID
	}
	if len(match) != 1 {
		return desktop.Rect{}
	}
	r := match[0].Bounds
	if r.Empty() || !finite(r.X, r.Y, r.W, r.H) {
		return desktop.Rect{}
	}
	e := root.ext
	if e[0] != 0 || e[1] != 0 {
		return desktop.Rect{}
	}
	tolW := math.Max(16, r.W*0.05)
	tolH := math.Max(16, r.H*0.05)
	if math.Abs(float64(e[2])-r.W) > tolW || math.Abs(float64(e[3])-r.H) > tolH {
		return desktop.Rect{}
	}
	return r
}

func finite(v ...float64) bool {
	for _, f := range v {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

func chromiumHint(ctx context.Context, tr Transport, app Object, noWindows bool) string {
	chromium := false
	if app.Dest != "" {
		if v, err := tr.Property(ctx, app, ifApp, "ToolkitName"); err == nil {
			if s, ok := asString(v); ok {
				l := strings.ToLower(s)
				chromium = strings.Contains(l, "chrom") || strings.Contains(l, "electron") || strings.Contains(l, "blink")
			}
		}
	}
	if chromium {
		return "; Chromium and Electron apps build their accessibility tree only when started with --force-renderer-accessibility (or after enabling it at chrome://accessibility)"
	}
	if noWindows {
		return ""
	}
	return "; the app may not support accessibility, so use screenshots instead"
}

// lookup returns the target of ref in the latest snapshot together with the bus generation it was
// read on. Refs from any other snapshot, or from a bus that has since been reset, are stale.
func (b *Backend) lookup(id string, ref int) (target, Transport, uint64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil || id == "" || id != b.cur.id || b.cur.gen != b.gen || b.tr == nil {
		return target{}, nil, 0, fmt.Errorf("%w (snapshot %q is not the latest, or the accessibility bus was reset)", desktop.ErrStaleSnapshot, id)
	}
	if ref < 0 || ref >= len(b.cur.targets) {
		return target{}, nil, 0, fmt.Errorf("atspi: ref %d is outside snapshot %s (valid: 0..%d)", ref, id, len(b.cur.targets)-1)
	}
	t := b.cur.targets[ref]
	return t, b.tr, b.gen, nil
}
