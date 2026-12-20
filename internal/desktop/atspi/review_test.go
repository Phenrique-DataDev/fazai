//go:build !windows

package atspi

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// trackedBus counts Close calls so tests can see who closed a transport and when.
type trackedBus struct {
	*fakeBus
	closes atomic.Int32
}

func (t *trackedBus) Close() error {
	t.closes.Add(1)
	return nil
}

func TestCloseDuringDialDiscardsTheLateBus(t *testing.T) {
	bus, w, _ := demo()
	late := &trackedBus{fakeBus: bus}
	fresh := &trackedBus{fakeBus: bus}
	started := make(chan struct{})
	release := make(chan struct{})
	dials := 0
	b := New(Config{Windows: w, Dial: func(context.Context) (Transport, error) {
		dials++
		if dials == 1 {
			close(started)
			<-release
			return late, nil
		}
		return fresh, nil
	}})

	errc := make(chan error, 1)
	go func() {
		_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		errc <- err
	}()
	<-started
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	err := <-errc
	if err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("a snapshot whose bus arrived after Close must fail, got %v", err)
	}
	if got := late.closes.Load(); got != 1 {
		t.Errorf("late bus closed %d times, want once and before Snapshot returned", got)
	}
	b.mu.Lock()
	kept := b.tr != nil || b.cur != nil
	b.mu.Unlock()
	if kept {
		t.Error("the late bus or a snapshot was kept")
	}

	s, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil || dials != 2 || s.ID == "" {
		t.Fatalf("recovery: err=%v dials=%d", err, dials)
	}
	if late.closes.Load() != 1 || fresh.closes.Load() != 0 {
		t.Errorf("closes: late=%d fresh=%d", late.closes.Load(), fresh.closes.Load())
	}
}

func TestDialFinishingAfterCancelDiscardsTheBus(t *testing.T) {
	bus, w, _ := demo()
	late := &trackedBus{fakeBus: bus}
	started := make(chan struct{})
	release := make(chan struct{})
	b := New(Config{Windows: w, Dial: func(context.Context) (Transport, error) {
		close(started)
		<-release // ignores ctx on purpose: a Dial that cannot be interrupted
		return late, nil
	}})
	ctx, cancel := context.WithCancel(ctxBG)
	errc := make(chan error, 1)
	go func() {
		_, err := b.Snapshot(ctx, desktop.A11yQuery{})
		errc <- err
	}()
	<-started
	cancel()
	close(release)
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if got := late.closes.Load(); got != 1 {
		t.Errorf("late bus closed %d times, want 1", got)
	}
	b.mu.Lock()
	kept := b.tr != nil
	b.mu.Unlock()
	if kept {
		t.Error("a bus that arrived after cancellation was kept")
	}
}

func TestSnapshotEndingAtCommitPublishesNothing(t *testing.T) {
	bus, w, _ := demo()
	cb := &cancelAfter{fakeBus: bus}
	b, _ := backendFor(bus, w, func(c *Config) {
		c.Dial = func(context.Context) (Transport, error) { return cb, nil }
	})
	good, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	total := cb.count() // bus calls of one complete read

	// Cancel on the very last bus call: everything was read, but the context is over at commit.
	ctx, cancel := context.WithCancel(ctxBG)
	defer cancel()
	cb.cancel = cancel
	cb.armAt(total)
	if _, err := b.Snapshot(ctx, desktop.A11yQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	b.mu.Lock()
	cur := b.cur
	b.mu.Unlock()
	if cur == nil || cur.id != good.ID {
		t.Fatalf("a snapshot that ended with its context was published: %+v", cur)
	}
	if err := b.Do(ctxBG, good.ID, 1, "click"); err != nil {
		t.Errorf("the previous snapshot's refs must still work: %v", err)
	}
}

// cancelAfter cancels a context on the n-th bus call (Call or Property) counted from armAt.
type cancelAfter struct {
	*fakeBus
	cancel context.CancelFunc
	n      atomic.Int64
	at     atomic.Int64
}

func (c *cancelAfter) armAt(n int64) { c.n.Store(0); c.at.Store(n) }
func (c *cancelAfter) count() int64  { return c.n.Load() }

func (c *cancelAfter) tick() {
	if n := c.n.Add(1); n == c.at.Load() {
		c.cancel()
	}
}

func (c *cancelAfter) Call(ctx context.Context, o Object, iface, method string, args ...any) ([]any, error) {
	body, err := c.fakeBus.Call(ctx, o, iface, method, args...)
	c.tick()
	return body, err
}

func (c *cancelAfter) Property(ctx context.Context, o Object, iface, name string) (any, error) {
	v, err := c.fakeBus.Property(ctx, o, iface, name)
	c.tick()
	return v, err
}

func TestIdentityUsesRawNameAndNumericRole(t *testing.T) {
	long := strings.Repeat("n", 300)
	cases := []struct {
		name  string
		start func(n *fnode)
		mut   func(n *fnode)
	}{
		{"same 200-rune prefix", func(n *fnode) { n.name = long + "A" }, func(n *fnode) { n.name = long + "B" }},
		{"whitespace only", func(n *fnode) { n.name = "Send" }, func(n *fnode) { n.name = "Send " }},
		{"inner whitespace", func(n *fnode) { n.name = "Send  now" }, func(n *fnode) { n.name = "Send now" }},
		{"control characters", func(n *fnode) { n.name = "Send" }, func(n *fnode) { n.name = "Send\x01" }},
		{"role number with the same label", func(n *fnode) { n.role = 67 }, func(n *fnode) { n.role = 999 }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bus, w, nodes := demo()
			c.start(nodes["ok"])
			b, _ := backendFor(bus, w, nil)
			snap, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
			if err != nil {
				t.Fatal(err)
			}
			ref := -1
			for _, n := range snap.Nodes {
				if len(n.Actions) == 1 && n.Parent == 0 && n.Depth == 2 {
					ref = n.Ref
				}
			}
			if ref < 0 {
				t.Fatalf("button not in snapshot: %+v", snap.Nodes)
			}
			if err := b.Do(ctxBG, snap.ID, ref, "click"); err != nil {
				t.Fatalf("unchanged element: %v", err)
			}
			c.mut(nodes["ok"])
			err = b.Do(ctxBG, snap.ID, ref, "click")
			if !errors.Is(err, desktop.ErrStaleSnapshot) {
				t.Fatalf("a different element was accepted: %v", err)
			}
			if got := len(nodes["ok"].didAct); got != 1 {
				t.Errorf("actions executed = %d, want 1", got)
			}
		})
	}
}

func TestOverlongActionNamesAreNeitherTruncatedNorMerged(t *testing.T) {
	f := newFixture(t, nil)
	ok := f.nodes["ok"]
	l1 := "click" + strings.Repeat("x", 100) + "1"
	l2 := "click" + strings.Repeat("x", 100) + "2"
	ok.acts = []string{l1, "click", l2}
	f.resnap(t)
	n := find(t, f.snap, "OK")
	if len(n.Actions) != 1 || n.Actions[0] != "click" {
		t.Fatalf("shown actions = %v; overlong names must not be offered", n.Actions)
	}
	if err := f.b.Do(ctxBG, f.snap.ID, n.Ref, "click"); err != nil {
		t.Fatalf("exact click must not collide with its overlong lookalikes: %v", err)
	}
	if got := ok.didAct; len(got) != 1 || got[0] != 1 {
		t.Errorf("didAct = %v, want the index of the real click (1)", got)
	}
	if err := f.b.Do(ctxBG, f.snap.ID, n.Ref, strings.ToLower(l1)); err == nil || !strings.Contains(err.Error(), "no action") {
		t.Errorf("overlong action selected: %v", err)
	}

	// Swapping one overlong name for another is a change even though neither is selectable.
	ok.acts = []string{l2, "click", l1}
	if err := f.b.Do(ctxBG, f.snap.ID, n.Ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("changed overlong names: %v", err)
	}
	for _, bad := range []string{"has\ncontrol", "\xff"} {
		if got := selectableActions([]string{bad}); len(got) != 1 || got[0] != "" {
			t.Errorf("selectableActions(%q) = %q", bad, got)
		}
	}
}

func TestRefusesBeforeSendingWhenContextOrBusChanged(t *testing.T) {
	t.Run("context ends after the recheck", func(t *testing.T) {
		f := newFixture(t, nil)
		ctx, cancel := context.WithCancel(ctxBG)
		f.nodes["ok"].onActs = cancel // the last read before the effect
		err := f.b.Do(ctx, f.snap.ID, f.ref(t, "OK"), "click")
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrActionUnconfirmed) {
			t.Fatalf("nothing was sent, so this must be a plain cancellation: %v", err)
		}
		if len(f.nodes["ok"].didAct) != 0 {
			t.Error("the action ran after cancellation")
		}
	})
	t.Run("bus reset after the recheck", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].onActs = func() { f.b.Close() }
		err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
		if !errors.Is(err, desktop.ErrStaleSnapshot) || errors.Is(err, ErrActionUnconfirmed) {
			t.Fatalf("err = %v", err)
		}
		if len(f.nodes["ok"].didAct) != 0 {
			t.Error("the action ran on a reset bus")
		}
	})
	t.Run("set text on a reset bus", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["entry"].addIface(ifAction) // so the recheck reads GetActions, where the hook fires
		f.nodes["entry"].acts = nil
		f.resnap(t)
		f.nodes["entry"].onActs = func() { f.b.Close() }
		err := f.b.SetText(ctxBG, f.snap.ID, f.ref(t, "Name"), "x")
		if !errors.Is(err, desktop.ErrStaleSnapshot) || f.nodes["entry"].setTo != nil {
			t.Fatalf("err = %v setTo=%v", err, f.nodes["entry"].setTo)
		}
	})
	t.Run("close races the call itself", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].onDo = func(context.Context) error {
			f.b.Close()
			return errors.New("connection lost") // the message may already have left
		}
		err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
		if !errors.Is(err, ErrActionUnconfirmed) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDisabledMatchesTheLabel(t *testing.T) {
	for _, bits := range [][]uint{{stShowing}, {stShowing, stEnabled}, {stShowing, stSensitive}, {stShowing, stEnabled, stSensitive}} {
		s := states(0)
		for _, b := range bits {
			s |= 1 << b
		}
		labelled := false
		for _, l := range s.labels() {
			if l == "disabled" {
				labelled = true
			}
		}
		if labelled != s.disabled() {
			t.Errorf("states %v: label=%v disabled()=%v", bits, labelled, s.disabled())
		}
	}
	// A node the snapshot shows as enabled and that becomes disabled is refused, not clicked.
	f := newFixture(t, nil)
	if find(t, f.snap, "OK").States != nil {
		for _, s := range find(t, f.snap, "OK").States {
			if s == "disabled" {
				t.Fatal("fixture button should start enabled")
			}
		}
	}
	f.nodes["ok"].setStates(stShowing, stEnabled) // enabled only: still live
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); err != nil {
		t.Errorf("enabled-only widget refused: %v", err)
	}
	f.nodes["ok"].setStates(stShowing)
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled widget: %v", err)
	}
}

func TestNoVisibleWindowIsAnErrorNotAFallback(t *testing.T) {
	bus := newFakeBus()
	app := bus.app(":1.1", 4, "app")
	hidden := bus.window(app, "/w", "Minimised", 100, 100).hidden()
	bus.child(hidden, "/b", rButton, "Go").actions("click")
	b, _ := backendFor(bus, &stubWindows{focused: &desktop.Window{PID: 4, Title: "Minimised"}}, nil)
	_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if !errors.Is(err, ErrNoContent) || !strings.Contains(err.Error(), "none is visible") {
		t.Fatalf("err = %v", err)
	}
	if bus.calls("GetChildren") > 2 {
		t.Error("the hidden window's tree was read")
	}
}

// A bus that stops reading must not hold the daemon: the write is abandoned at the context's
// deadline, the half-written stream is closed, and later calls fail at once instead of queueing
// behind it.
func TestStalledWriteIsBoundedAndPoisonsTheConnection(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("cannot listen on a unix socket here: %v", err)
	}
	defer ln.Close()
	peer := make(chan net.Conn, 1)
	go func() {
		if c, err := ln.Accept(); err == nil {
			peer <- c // held open and never read
		}
	}()
	nc, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	uc := nc.(*net.UnixConn)
	conn, err := dbus.DialUnix(uc)
	if err != nil {
		t.Fatal(err)
	}
	tr := &dbusTransport{conn: conn, sock: uc}
	defer tr.Close()
	defer func() {
		select {
		case c := <-peer:
			c.Close()
		default:
		}
	}()

	ctx, cancel := context.WithTimeout(ctxBG, 200*time.Millisecond)
	defer cancel()
	big := strings.Repeat("x", 8<<20)
	res := make(chan error, 1)
	go func() {
		_, err := tr.Call(ctx, Object{Dest: ":1.1", Path: "/x"}, "a.b", "C", big)
		res <- err
	}()
	select {
	case err := <-res:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("stalled write: err = %v, want ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a blocked write was not abandoned at the deadline")
	}

	start := time.Now()
	_, err = tr.Call(ctxBG, Object{Dest: ":1.1", Path: "/x"}, "a.b", "C")
	if !errors.Is(err, ErrClosed) || time.Since(start) > 2*time.Second {
		t.Errorf("a call after the stall must fail fast with ErrClosed: err=%v after %s", err, time.Since(start))
	}
}

func TestNegativeCountsAndRolesAreMalformed(t *testing.T) {
	if _, err := decodeUint([]any{int32(-1)}, "role"); !errors.Is(err, ErrMalformed) {
		t.Errorf("negative role: %v", err)
	}
	if n, err := decodeUint([]any{uint32(23)}, "role"); err != nil || n != 23 {
		t.Errorf("valid role: %d %v", n, err)
	}
	bus, w, nodes := demo()
	neg := int32(-3)
	nodes["app"].badCount = &neg
	b, _ := backendFor(bus, w, nil)
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, ErrMalformed) {
		t.Errorf("negative window count: %v", err)
	}
	bus2, w2, _ := demo()
	bus2.nodes[registryRoot].badCount = &neg
	b2, _ := backendFor(bus2, w2, nil)
	if _, err := b2.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, ErrMalformed) {
		t.Errorf("negative application count: %v", err)
	}
}

func TestEveryShownActionCanBeCalled(t *testing.T) {
	got := selectableActions([]string{" click", "click ", "\topen", "Save As", "press"})
	want := []string{"", "", "", "save as", "press"}
	if !slices.Equal(got, want) {
		t.Fatalf("selectableActions = %q, want %q", got, want)
	}
	f := newFixture(t, nil)
	ok := f.nodes["ok"]
	ok.acts = []string{" click", "Save As"}
	f.resnap(t)
	n := find(t, f.snap, "OK")
	if !slices.Equal(n.Actions, []string{"save as"}) {
		t.Fatalf("shown actions = %q", n.Actions)
	}
	// Do trims what it is asked for; a shown name must survive that and match.
	if err := f.b.Do(ctxBG, f.snap.ID, n.Ref, " "+n.Actions[0]+" "); err != nil {
		t.Fatalf("a shown action could not be called: %v", err)
	}
	if !slices.Equal(ok.didAct, []int32{1}) {
		t.Errorf("didAct = %v, want the index of the real action (1)", ok.didAct)
	}
}

func TestStateLabelsIncludeFocusableAndSelectable(t *testing.T) {
	s := states(1<<stFocusable | 1<<stSelectable | 1<<stEnabled)
	got := s.labels()
	for _, want := range []string{"focusable", "selectable"} {
		if !slices.Contains(got, want) {
			t.Errorf("labels %v lack %q", got, want)
		}
	}
	if slices.Contains(states(1<<stEnabled).labels(), "focusable") {
		t.Error("focusable reported for a node that is not")
	}
}

func TestReplyAfterCloseRaceIsUnconfirmed(t *testing.T) {
	f := newFixture(t, nil)
	f.nodes["ok"].onDo = func(context.Context) error {
		f.b.Close()
		return nil // the fake still answers with a normal body
	}
	err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
	if !errors.Is(err, ErrActionUnconfirmed) {
		t.Fatalf("a reply that arrived across a Close must not count as success: %v", err)
	}
}
