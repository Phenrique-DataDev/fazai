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

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func (n *fnode) setStates(bits ...uint) *fnode {
	n.st = bits
	return n
}

func (n *fnode) focusable() *fnode {
	n.addIface(ifComponent)
	n.st = append(n.st, stFocusable)
	return n
}

type fixture struct {
	b     *Backend
	bus   *fakeBus
	nodes map[string]*fnode
	snap  desktop.A11ySnapshot
	dials *int
}

func (f *fixture) ref(t *testing.T, name string) int {
	t.Helper()
	return find(t, f.snap, name).Ref
}

func (f *fixture) resnap(t *testing.T) {
	t.Helper()
	s, err := f.b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	f.snap = s
}

func newFixture(t *testing.T, mod func(*Config)) *fixture {
	t.Helper()
	bus, w, nodes := demo()
	b, dials := backendFor(bus, w, mod)
	f := &fixture{b: b, bus: bus, nodes: nodes, dials: dials}
	f.resnap(t)
	return f
}

func TestDoUsesExactAdvertisedAction(t *testing.T) {
	f := newFixture(t, nil)
	ok := f.nodes["ok"]
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), " CLICK "); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ok.didAct, []int32{0}) {
		t.Errorf("didAct = %v", ok.didAct)
	}

	// No click/press aliasing: only what the app advertises.
	ok.acts = []string{"press"}
	f.resnap(t)
	err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
	if err == nil || !strings.Contains(err.Error(), "no action") || !strings.Contains(err.Error(), "press") {
		t.Errorf("click on a press-only node: %v", err)
	}
	if len(ok.didAct) != 1 {
		t.Errorf("an action ran without a match: %v", ok.didAct)
	}

	// The index sent is the one of the freshly read list.
	ok.acts = []string{"open", "click"}
	f.resnap(t)
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ok.didAct, []int32{0, 1}) {
		t.Errorf("didAct = %v", ok.didAct)
	}

	ok.acts = []string{"click", "Click"}
	f.resnap(t)
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Errorf("ambiguous action: %v", err)
	}
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "  "); err == nil {
		t.Error("empty action accepted")
	}
}

func TestDoRejectsReorderedActions(t *testing.T) {
	f := newFixture(t, nil)
	ok := f.nodes["ok"]
	ok.acts = []string{"click", "press"}
	f.resnap(t)
	ok.acts = []string{"press", "click"} // the stored index 0 would now hit "press"
	err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
	if !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Fatalf("err = %v", err)
	}
	if len(ok.didAct) != 0 {
		t.Errorf("an action ran on a reordered list: %v", ok.didAct)
	}
}

func TestReturnedSlicesAreCopies(t *testing.T) {
	f := newFixture(t, nil)
	ok := f.nodes["ok"]
	n := &f.snap.Nodes[f.ref(t, "OK")]
	n.Actions[0] = "evil"
	n.Actions = append(n.Actions, "extra")
	if err := f.b.Do(ctxBG, f.snap.ID, n.Ref, "click"); err != nil {
		t.Fatalf("tampering with the returned node must not affect the stored target: %v", err)
	}
	if !slices.Equal(ok.didAct, []int32{0}) {
		t.Errorf("didAct = %v", ok.didAct)
	}
}

func TestDoRechecksTheElement(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(f *fixture)
		stale bool
		text  string
	}{
		{"renamed", func(f *fixture) { f.nodes["ok"].name = "Cancel" }, true, "changed"},
		{"other role", func(f *fixture) { f.nodes["ok"].role = rLabel }, true, "changed"},
		{"more actions", func(f *fixture) { f.nodes["ok"].acts = []string{"click", "extra"} }, true, "changed"},
		{"lost the action interface", func(f *fixture) { f.nodes["ok"].ifaces = []string{ifAccessible} }, true, "changed"},
		{"became editable", func(f *fixture) {
			f.nodes["ok"].addIface(ifEditable)
			f.nodes["ok"].st = append(f.nodes["ok"].st, stEditable)
		}, true, "changed"},
		{"became focusable", func(f *fixture) { f.nodes["ok"].focusable() }, true, "changed"},
		{"defunct", func(f *fixture) { f.nodes["ok"].state(stDefunct) }, true, "gone"},
		{"stale state", func(f *fixture) { f.nodes["ok"].state(stStale) }, true, "gone"},
		{"vanished", func(f *fixture) { f.bus.errs["/ok "+ifAccessible+".GetState"] = ErrGone }, true, "gone"},
		{"bus closed", func(f *fixture) { f.bus.errs["/ok "+ifAccessible+".GetState"] = ErrClosed }, true, "closed"},
		{"disabled", func(f *fixture) { f.nodes["ok"].setStates(stShowing) }, false, "disabled"},
		{"offscreen", func(f *fixture) { f.nodes["ok"].hidden() }, false, "not visible"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, nil)
			ref := f.ref(t, "OK")
			c.mut(f)
			err := f.b.Do(ctxBG, f.snap.ID, ref, "click")
			if err == nil || !strings.Contains(err.Error(), c.text) {
				t.Fatalf("err = %v, want text %q", err, c.text)
			}
			if got := errors.Is(err, desktop.ErrStaleSnapshot); got != c.stale {
				t.Errorf("stale = %v, want %v (%v)", got, c.stale, err)
			}
			if len(f.nodes["ok"].didAct) != 0 {
				t.Errorf("an action ran: %v", f.nodes["ok"].didAct)
			}
		})
	}
}

func TestDoFocus(t *testing.T) {
	f := newFixture(t, nil)
	f.nodes["ok"].focusable()
	f.resnap(t)
	// M2.2 validates explicit focus against this state before calling the backend.
	if st := find(t, f.snap, "OK").States; !slices.Contains(st, "focusable") {
		t.Fatalf("a focusable node must say so: states = %v", st)
	}
	if st := find(t, f.snap, "Hello").States; slices.Contains(st, "focusable") {
		t.Fatalf("a non-focusable node must not: states = %v", st)
	}
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "focus"); err != nil || !f.nodes["ok"].focused {
		t.Fatalf("focus: err=%v focused=%v", err, f.nodes["ok"].focused)
	}
	err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "Hello"), "focus")
	if err == nil || !strings.Contains(err.Error(), "cannot take keyboard focus") {
		t.Errorf("non-focusable focus: %v", err)
	}
}

func TestDoOutcomeUnknownIsNeverSuccess(t *testing.T) {
	hang := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	t.Run("no answer in time", func(t *testing.T) {
		f := newFixture(t, func(c *Config) { c.ActionTimeout = 20 * time.Millisecond })
		f.nodes["ok"].onDo = hang
		err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
		if !errors.Is(err, ErrActionUnconfirmed) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(err.Error(), "may have been performed") {
			t.Errorf("message does not say the action may have happened: %v", err)
		}
	})
	t.Run("caller cancels while waiting", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].onDo = hang
		ctx, cancel := context.WithCancel(ctxBG)
		go func() {
			time.Sleep(20 * time.Millisecond)
			cancel()
		}()
		err := f.b.Do(ctx, f.snap.ID, f.ref(t, "OK"), "click")
		if !errors.Is(err, ErrActionUnconfirmed) || !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("element vanishes while handling it", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].onDo = func(context.Context) error { return ErrGone }
		if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); !errors.Is(err, ErrActionUnconfirmed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("bus dies while handling it", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].onDo = func(context.Context) error { return ErrClosed }
		ref := f.ref(t, "OK")
		if err := f.b.Do(ctxBG, f.snap.ID, ref, "click"); !errors.Is(err, ErrActionUnconfirmed) {
			t.Fatalf("err = %v", err)
		}
		if err := f.b.Do(ctxBG, f.snap.ID, ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Errorf("refs must not survive a dead bus: %v", err)
		}
	})
	t.Run("malformed reply", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].rawDo = "yes"
		if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); !errors.Is(err, ErrActionUnconfirmed) || !errors.Is(err, ErrMalformed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the app says no", func(t *testing.T) {
		f := newFixture(t, nil)
		no := false
		f.nodes["ok"].doResult = &no
		err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
		if err == nil || errors.Is(err, ErrActionUnconfirmed) || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("the app returns an error", func(t *testing.T) {
		f := newFixture(t, nil)
		f.nodes["ok"].onDo = func(context.Context) error { return errors.New("boom") }
		err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
		if err == nil || errors.Is(err, ErrActionUnconfirmed) || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("an explicit error reply means nothing happened: %v", err)
		}
	})
}

func TestMalformedActionListBlocksTheAction(t *testing.T) {
	f := newFixture(t, nil)
	f.nodes["ok"].rawActs = "nonsense"
	err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click")
	if !errors.Is(err, ErrMalformed) || len(f.nodes["ok"].didAct) != 0 {
		t.Fatalf("err = %v didAct=%v", err, f.nodes["ok"].didAct)
	}
}

func TestSetText(t *testing.T) {
	f := newFixture(t, nil)
	ref := f.ref(t, "Name")
	if err := f.b.SetText(ctxBG, f.snap.ID, ref, "Grace"); err != nil {
		t.Fatal(err)
	}
	if got := f.nodes["entry"].setTo; got == nil || *got != "Grace" {
		t.Fatalf("setTo = %v", got)
	}

	for name, text := range map[string]string{
		"invalid utf-8": "a\xffb",
		"nul":           "a\x00b",
		"too long":      strings.Repeat("x", maxTextBytes+1),
	} {
		if err := f.b.SetText(ctxBG, f.snap.ID, ref, text); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := f.b.SetText(ctxBG, f.snap.ID, f.ref(t, "OK"), "x"); err == nil || !strings.Contains(err.Error(), "not an editable") {
		t.Errorf("button: %v", err)
	}

	f.nodes["entry"].state(stReadOnly)
	f.resnap(t)
	if err := f.b.SetText(ctxBG, f.snap.ID, f.ref(t, "Name"), "x"); err == nil || !strings.Contains(err.Error(), "not an editable") {
		t.Errorf("read-only: %v", err)
	}
}

func TestSetTextFailures(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		f := newFixture(t, nil)
		no := false
		f.nodes["entry"].setOK = &no
		err := f.b.SetText(ctxBG, f.snap.ID, f.ref(t, "Name"), "x")
		if err == nil || errors.Is(err, ErrActionUnconfirmed) || !strings.Contains(err.Error(), "refused") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("vanished while setting", func(t *testing.T) {
		f := newFixture(t, nil)
		f.bus.errs["/name "+ifEditable+".SetTextContents"] = ErrGone
		if err := f.b.SetText(ctxBG, f.snap.ID, f.ref(t, "Name"), "x"); !errors.Is(err, ErrActionUnconfirmed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("lost editability", func(t *testing.T) {
		f := newFixture(t, nil)
		ref := f.ref(t, "Name")
		f.nodes["entry"].ifaces = []string{ifAccessible, ifText, ifComponent}
		if err := f.b.SetText(ctxBG, f.snap.ID, ref, "x"); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("err = %v", err)
		}
		if f.nodes["entry"].setTo != nil {
			t.Error("text was set on a changed element")
		}
	})
}

func TestStaleAndReconnectedRefs(t *testing.T) {
	f := newFixture(t, nil)
	s1 := f.snap
	ref := f.ref(t, "OK")

	f.resnap(t)
	s2 := f.snap
	if s1.ID == s2.ID {
		t.Fatal("snapshot ids repeat")
	}
	if err := f.b.Do(ctxBG, s1.ID, ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("old snapshot: %v", err)
	}
	for _, id := range []string{"", "nope"} {
		if err := f.b.Do(ctxBG, id, ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Errorf("snapshot %q: %v", id, err)
		}
	}
	for _, r := range []int{-1, len(s2.Nodes), 99} {
		err := f.b.Do(ctxBG, s2.ID, r, "click")
		if err == nil || errors.Is(err, desktop.ErrStaleSnapshot) || !strings.Contains(err.Error(), "outside") {
			t.Errorf("ref %d: %v", r, err)
		}
	}

	// A bus that dies while snapshotting invalidates every ref, even the latest.
	f.bus.errs[ifAccessible+".GetChildren"] = ErrClosed
	if _, err := f.b.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("snapshot on a dead bus: %v", err)
	}
	delete(f.bus.errs, ifAccessible+".GetChildren")
	if err := f.b.Do(ctxBG, s2.ID, ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("ref from before the reset: %v", err)
	}
	f.resnap(t)
	if *f.dials != 2 {
		t.Errorf("dials = %d, want 2", *f.dials)
	}
	if err := f.b.Do(ctxBG, s2.ID, ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("ref from the old connection after reconnecting: %v", err)
	}
	if err := f.b.Do(ctxBG, f.snap.ID, f.ref(t, "OK"), "click"); err != nil {
		t.Errorf("fresh ref: %v", err)
	}

	// Close drops everything too.
	cur := f.snap
	if err := f.b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.b.Do(ctxBG, cur.ID, 1, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("after Close: %v", err)
	}
	f.resnap(t)
	if *f.dials != 3 {
		t.Errorf("dials after Close = %d, want 3", *f.dials)
	}
}

func TestFailedSnapshotLeavesRefsAlone(t *testing.T) {
	f := newFixture(t, nil)
	f.b.cfg.Timeout = 30 * time.Millisecond
	ref := f.ref(t, "OK")
	f.bus.hang = true
	if _, err := f.b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil {
		t.Fatal("hung snapshot succeeded")
	}
	f.bus.hang = false
	if err := f.b.Do(ctxBG, f.snap.ID, ref, "click"); err != nil {
		t.Errorf("refs of the last good snapshot must survive a timed-out read: %v", err)
	}
}

func TestSnapshotCannotReplaceRefsDuringAnAction(t *testing.T) {
	f := newFixture(t, nil)
	started := make(chan struct{})
	release := make(chan struct{})
	f.nodes["ok"].onDo = func(ctx context.Context) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	ref := f.ref(t, "OK")
	done := make(chan error, 1)
	go func() { done <- f.b.Do(ctxBG, f.snap.ID, ref, "click") }()
	<-started

	sctx, cancel := context.WithTimeout(ctxBG, 50*time.Millisecond)
	defer cancel()
	if _, err := f.b.Snapshot(sctx, desktop.A11yQuery{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a snapshot must wait behind the running action, got %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.b.lookup(f.snap.ID, ref); err != nil {
		t.Errorf("the waiting snapshot replaced the refs: %v", err)
	}
	if len(f.nodes["ok"].didAct) != 1 {
		t.Errorf("didAct = %v", f.nodes["ok"].didAct)
	}
}

func TestOperationGateRespectsContext(t *testing.T) {
	f := newFixture(t, nil)
	f.b.cfg.Timeout = 30 * time.Millisecond
	rel, err := f.b.acquire(ctxBG)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("snapshot behind a held gate: %v", err)
	}
	ctx, cancel := context.WithTimeout(ctxBG, 30*time.Millisecond)
	defer cancel()
	err = f.b.Do(ctx, f.snap.ID, 1, "click")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("action behind a held gate: %v", err)
	}
	err = f.b.SetText(ctx, f.snap.ID, 2, "x")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("set text behind a held gate: %v", err)
	}
	rel()
	if err := f.b.Do(ctxBG, f.snap.ID, 1, "click"); err != nil {
		t.Errorf("after release: %v", err)
	}

	cctx, ccancel := context.WithCancel(ctxBG)
	ccancel()
	if err := f.b.Do(cctx, f.snap.ID, 1, "click"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled before starting: %v", err)
	}
	if err := f.b.SetText(cctx, f.snap.ID, 2, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled before starting: %v", err)
	}
	if got := len(f.nodes["ok"].didAct); got != 1 {
		t.Errorf("actions executed = %d, want 1", got)
	}
}

func TestConfigCaps(t *testing.T) {
	b := New(Config{MaxNodes: 1 << 30, MaxDepth: 1 << 30, MaxChildren: 1 << 30, MaxVisits: 1 << 30,
		MaxApps: 1 << 30, MaxWindows: 1 << 30, ValueLimit: 1 << 30})
	c := b.cfg
	if c.MaxNodes != hardMaxNodes || c.MaxDepth != hardMaxDepth || c.MaxChildren != hardMaxChildren ||
		c.MaxVisits != hardMaxVisits || c.MaxApps != hardMaxApps || c.MaxWindows != hardMaxWindows || c.ValueLimit != hardMaxValue {
		t.Errorf("caps not applied: %+v", c)
	}
	d := New(Config{MaxNodes: -5, MaxChildren: -1}).cfg
	if d.MaxNodes != 150 || d.MaxChildren != 100 || d.Timeout <= 0 || d.OpTimeout <= 0 || d.ActionTimeout <= 0 {
		t.Errorf("defaults not applied: %+v", d)
	}
}

func TestRegistryAndWindowEnumerationAreBounded(t *testing.T) {
	bus := newFakeBus()
	for i := 0; i < 5; i++ {
		bus.app(":1."+string(rune('0'+i)), 100+i, "app")
	}
	w := &stubWindows{}
	b, _ := backendFor(bus, w, func(c *Config) { c.MaxApps = 2 })
	_, err := b.Snapshot(ctxBG, desktop.A11yQuery{PID: 103})
	if err == nil || !strings.Contains(err.Error(), "first 2 of 5") {
		t.Fatalf("err = %v", err)
	}
	if got := bus.calls("GetChildAtIndex"); got != 2 {
		t.Errorf("registry read by index %d times, want 2", got)
	}

	bus2 := newFakeBus()
	app := bus2.app(":1.1", 7, "app")
	for i := 0; i < 6; i++ {
		win := bus2.window(app, "/w"+string(rune('0'+i)), "W"+string(rune('0'+i)), 10, 10)
		bus2.child(win, "/b"+string(rune('0'+i)), rButton, "B").actions("click")
	}
	b2, _ := backendFor(bus2, nil, func(c *Config) { c.MaxWindows = 3 })
	if _, err := b2.Snapshot(ctxBG, desktop.A11yQuery{PID: 7}); err != nil {
		t.Fatal(err)
	}
	if got := bus2.calls("GetState"); got > 3+3 {
		t.Errorf("GetState calls = %d; windows must be bounded", got)
	}
}

func TestListingErrorsAreNotHidden(t *testing.T) {
	t.Run("malformed registry list", func(t *testing.T) {
		bus, w, _ := demo()
		bus.nodes[registryRoot].rawKids = "junk"
		b, _ := backendFor(bus, w, nil)
		if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, ErrMalformed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("bad item in an application list", func(t *testing.T) {
		bus, w, n := demo()
		n["app"].rawKids = [][]any{{"x"}}
		b, _ := backendFor(bus, w, nil)
		if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); !errors.Is(err, ErrMalformed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("windows that cannot be read", func(t *testing.T) {
		bus, w, n := demo()
		n["win"].rawState = "junk"
		b, _ := backendFor(bus, w, nil)
		_, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
		if !errors.Is(err, ErrNoContent) || !strings.Contains(err.Error(), "none could be read") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("application count malformed", func(t *testing.T) {
		bus, w, _ := demo()
		bus.errs["/org/a11y/atspi/accessible/root "+ifAccessible+".ChildCount"] = errors.New("denied")
		b, _ := backendFor(bus, w, nil)
		if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "denied") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestConcurrentUseWithClose(t *testing.T) {
	f := newFixture(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				s, err := f.b.Snapshot(ctxBG, desktop.A11yQuery{})
				if err != nil {
					// Close may overtake a read; nothing else may fail.
					if !strings.Contains(err.Error(), "reset") {
						t.Error(err)
					}
					continue
				}
				err = f.b.Do(ctxBG, s.ID, 1, "click")
				// Close may also overtake the action's call: it then reports that the action may
				// have been performed, with the reset as the cause.
				if err != nil && !errors.Is(err, desktop.ErrStaleSnapshot) && !strings.Contains(err.Error(), "reset") {
					t.Error(err)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 5; j++ {
			f.b.Close()
			time.Sleep(time.Millisecond)
		}
	}()
	wg.Wait()
}

func TestSnapshotOvertakenByCloseIsNotCommitted(t *testing.T) {
	bus, w, _ := demo()
	closing := &closingBus{fakeBus: bus}
	b, _ := backendFor(bus, w, func(c *Config) {
		c.Dial = func(context.Context) (Transport, error) { return closing, nil }
	})
	s1, err := b.Snapshot(ctxBG, desktop.A11yQuery{})
	if err != nil {
		t.Fatal(err)
	}
	closing.arm(5, func() { b.Close() })
	if _, err := b.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("a snapshot overtaken by Close must not commit: %v", err)
	}
	if err := b.Do(ctxBG, s1.ID, 1, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("refs must not survive Close: %v", err)
	}
}

// closingBus runs a function once, on the n-th call after arm.
type closingBus struct {
	*fakeBus
	cmu   sync.Mutex
	left  int
	armed bool
	fire  func()
}

func (c *closingBus) arm(after int, fire func()) {
	c.cmu.Lock()
	c.left, c.armed, c.fire = after, true, fire
	c.cmu.Unlock()
}

func (c *closingBus) Call(ctx context.Context, o Object, iface, method string, args ...any) ([]any, error) {
	var fire func()
	c.cmu.Lock()
	if c.armed {
		c.left--
		if c.left == 0 {
			c.armed, fire = false, c.fire
		}
	}
	c.cmu.Unlock()
	if fire != nil {
		fire()
	}
	return c.fakeBus.Call(ctx, o, iface, method, args...)
}
