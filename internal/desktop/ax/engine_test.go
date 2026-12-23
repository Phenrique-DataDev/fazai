package ax

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
)

var ctxBG = context.Background()

func TestDo(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	if err := g.Do(ctxBG, s.ID, find(t, s, "Send").Ref, " Click "); err != nil {
		t.Fatal(err)
	}
	if got := f.done(); !slices.Equal(got, []string{"AXPress 2"}) {
		t.Fatalf("%v", got)
	}
	err := g.Do(ctxBG, s.ID, find(t, s, "Status").Ref, "click")
	if err == nil || !strings.Contains(err.Error(), "available: none") {
		t.Fatalf("%v", err)
	}
	if err := g.Do(ctxBG, s.ID, find(t, s, "Send").Ref, "focus"); err == nil {
		t.Fatal("focus on what can't take it")
	}
	if err := g.Do(ctxBG, s.ID, 99, "click"); err == nil {
		t.Fatal("ref out of range")
	}
	if err := g.Do(ctxBG, s.ID, 0, " "); err == nil {
		t.Fatal("empty action")
	}
	if len(f.done()) != 1 {
		t.Fatalf("a refused action had an effect: %v", f.done())
	}
}

func TestSelectAndExpand(t *testing.T) {
	f := form()
	f.add(1, 20, node{attrs: attrs{role: roleRow, title: "Folder", bounds: at(110, 200), disclosing: yes},
		settable: map[string]bool{attrSelected: true, attrDisclosing: true}})
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	r := find(t, s, "Folder").Ref
	for _, a := range []string{"select", "collapse"} {
		if err := g.Do(ctxBG, s.ID, r, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.Do(ctxBG, s.ID, r, "expand"); err == nil {
		t.Fatal("expanded an open row")
	}
	if got := f.done(); !slices.Equal(got, []string{"AXSelected=true 20", "AXDisclosing=false 20"}) {
		t.Fatalf("%v", got)
	}
}

func TestFocusElement(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	r := find(t, s, "To").Ref
	if err := g.Do(ctxBG, s.ID, r, "focus"); err == nil || !strings.Contains(err.Error(), "did not take focus") {
		t.Fatalf("%v", err)
	}
	f.after = func(f *fakeAX, _ string) { f.nodes[3].focused = yes }
	if err := g.Do(ctxBG, s.ID, r, "focus"); err != nil {
		t.Fatal(err)
	}
}

// Whatever changed since the snapshot, the action is refused before anything is sent.
func TestStale(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fakeAX)
		stale  bool
	}{
		"renamed":          {func(f *fakeAX) { f.nodes[2].title = "Delete" }, true},
		"another role":     {func(f *fakeAX) { f.nodes[2].role = "AXLink" }, true},
		"another subrole":  {func(f *fakeAX) { f.nodes[2].subrole = "AXCloseButton" }, true},
		"other actions":    {func(f *fakeAX) { f.nodes[2].acts = []string{"AXShowMenu"} }, true},
		"gone":             {func(f *fakeAX) { delete(f.nodes, 2) }, true},
		"window gone":      {func(f *fakeAX) { delete(f.nodes, 1) }, true},
		"disabled":         {func(f *fakeAX) { f.nodes[2].enabled = no }, false},
		"scrolled away":    {func(f *fakeAX) { f.nodes[2].bounds = at(5000, 5000) }, false},
		"no place":         {func(f *fakeAX) { f.nodes[2].bounds = desktop.Rect{} }, false},
		"window minimized": {func(f *fakeAX) { f.nodes[1].minimized = yes }, false},
		"busy":             {func(f *fakeAX) { f.nodes[2].err = map[string]error{"attrs": errBusy} }, false},
		"actions busy":     {func(f *fakeAX) { f.nodes[2].err = map[string]error{"actions": errBusy} }, false},
		"no permission":    {func(f *fakeAX) { f.denied = true }, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := form()
			g := start(t, f, Config{})
			s := snap(t, g, desktop.A11yQuery{})
			f.edit(func() { c.change(f) })
			err := g.Do(ctxBG, s.ID, find(t, s, "Send").Ref, "click")
			if err == nil || errors.Is(err, desktop.ErrStaleSnapshot) != c.stale || errors.Is(err, ErrActionUnconfirmed) {
				t.Fatalf("%v", err)
			}
			if got := f.done(); len(got) != 0 {
				t.Fatalf("acted: %v", got)
			}
		})
	}
}

func TestOnlyTheLatestSnapshot(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	if err := g.Do(ctxBG, "", 0, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Fatalf("%v", err)
	}
	a := snap(t, g, desktop.A11yQuery{})
	b := snap(t, g, desktop.A11yQuery{})
	if a.ID == b.ID {
		t.Fatal("same id twice")
	}
	if err := g.Do(ctxBG, a.ID, 1, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Fatalf("%v", err)
	}
	if err := g.SetText(ctxBG, a.ID, 2, "x"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Fatalf("%v", err)
	}
	if err := g.Do(ctxBG, b.ID, find(t, b, "Send").Ref, "click"); err != nil {
		t.Fatal(err)
	}
}

// Only an answer that means "I don't do that" says the action did not happen.
func TestActionErrors(t *testing.T) {
	for _, c := range []struct {
		code    int
		unknown bool
	}{
		{axCannotComplete, true}, {axInvalidElement, true}, {axFailure, true}, {axNotImplemented, true},
		{axException, true}, {-99999, true},
		{axActionUnsupported, false}, {axAttributeUnsupported, false}, {axIllegalArgument, false}, {axAPIDisabled, false},
	} {
		f := form()
		g := start(t, f, Config{})
		s := snap(t, g, desktop.A11yQuery{})
		f.effErr = axError(c.code)
		for _, err := range []error{
			g.Do(ctxBG, s.ID, find(t, s, "Send").Ref, "click"),
			g.SetText(ctxBG, s.ID, find(t, s, "To").Ref, "x"),
			g.Do(ctxBG, s.ID, find(t, s, "To").Ref, "focus"),
		} {
			if err == nil || errors.Is(err, ErrActionUnconfirmed) != c.unknown {
				t.Errorf("AXError %d: %v", c.code, err)
			}
			if c.unknown && !strings.Contains(err.Error(), "before retrying") {
				t.Errorf("the message doesn't stop a retry: %v", err)
			}
		}
	}
}

// A caller that leaves while the action is with the application learns that it may have happened,
// at once, and gets its refs back in order.
func TestCallerLeavesDuringTheAction(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		f := form()
		cfg := Config{}
		if deadline {
			cfg.OpTimeout = 30 * time.Millisecond
		}
		g := start(t, f, cfg)
		s := snap(t, g, desktop.A11yQuery{})
		f.entered, f.stall = make(chan string, 1), make(chan struct{})
		ctx, cancel := context.WithCancel(ctxBG)
		defer cancel()
		if !deadline {
			go func() { <-f.entered; cancel() }()
		}
		want := context.Canceled
		if deadline {
			want = context.DeadlineExceeded
		}
		if err := g.Do(ctx, s.ID, find(t, s, "Send").Ref, "click"); !errors.Is(err, ErrActionUnconfirmed) || !errors.Is(err, want) {
			t.Fatalf("%v", err)
		}
		close(f.stall)
		waitIdle(t, g)
	}
}

// A caller that leaves before the action was sent gets a definite answer, and nothing is sent later.
func TestCallerLeavesBeforeTheAction(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	ctx, cancel := context.WithCancel(ctxBG)
	stall, left := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.onRead = func(e int) {
		if e == 2 {
			once.Do(func() { cancel(); <-stall })
		}
	}
	go func() { <-left; close(stall) }()
	err := g.Do(ctx, s.ID, find(t, s, "Send").Ref, "click")
	close(left)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrActionUnconfirmed) {
		t.Fatalf("%v", err)
	}
	waitIdle(t, g)
	if got := f.done(); len(got) != 0 {
		t.Fatalf("acted after the caller left: %v", got)
	}
}

// A snapshot whose caller left publishes nothing: the refs before it stay valid.
func TestAbandonedSnapshot(t *testing.T) {
	f := form()
	g := start(t, f, Config{Timeout: 50 * time.Millisecond})
	s := snap(t, g, desktop.A11yQuery{})
	stall := make(chan struct{})
	f.onRead = func(e int) {
		if e == 4 {
			<-stall
		}
	}
	if _, err := g.Snapshot(ctxBG, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("%v", err)
	}
	close(stall)
	waitIdle(t, g)
	if err := g.Do(ctxBG, s.ID, find(t, s, "Send").Ref, "click"); err != nil {
		t.Fatal(err)
	}
}

func TestSetText(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	to, pw := find(t, s, "To").Ref, find(t, s, "Password").Ref

	// The application says yes and changes nothing.
	if err := g.SetText(ctxBG, s.ID, to, "bia@example.com"); !errors.Is(err, ErrActionUnconfirmed) || !strings.Contains(err.Error(), "old text") {
		t.Fatalf("%v", err)
	}
	f.after = func(f *fakeAX, op string) { f.nodes[3].val.text = "bia@example.com" }
	if err := g.SetText(ctxBG, s.ID, to, "bia@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := g.SetText(ctxBG, s.ID, to, "bia@example.com"); err != nil {
		t.Fatalf("the same text again: %v", err)
	}
	// A password can be typed but is never read back.
	f.valued = nil
	if err := g.SetText(ctxBG, s.ID, pw, "new"); err != nil {
		t.Fatal(err)
	}
	if len(f.valued) != 0 {
		t.Fatalf("read back: %v", f.valued)
	}
	n := len(f.done())
	for _, bad := range []string{"\xff", "a\x00b", strings.Repeat("x", maxSetTextBytes+1)} {
		if err := g.SetText(ctxBG, s.ID, to, bad); err == nil || errors.Is(err, ErrActionUnconfirmed) {
			t.Errorf("%v", err)
		}
	}
	if err := g.SetText(ctxBG, s.ID, find(t, s, "Send").Ref, "x"); err == nil {
		t.Error("set the text of a button")
	}
	if len(f.done()) != n {
		t.Fatal("a refused text was sent")
	}
}

// Adding to a text is checked like any other change. Only a text that was not read to its end can't
// tell.
func TestSetTextThatContinuesTheOldOne(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	to := func(s desktop.A11ySnapshot) int { return find(t, s, "To").Ref }
	s := snap(t, g, desktop.A11yQuery{})
	if err := g.SetText(ctxBG, s.ID, to(s), "ana@example.com, bia@example.com"); !errors.Is(err, ErrActionUnconfirmed) {
		t.Fatalf("an ignored addition: %v", err)
	}
	for shown, same := range map[string]bool{
		strings.Repeat("x", textUnits):                  true,
		strings.Repeat("x", textUnits-1):                true, // cut before a pair
		strings.Repeat("\U0001F600", textUnits/2):       true,
		strings.Repeat("x", textUnits-2):                false,
		strings.Repeat("é", textUnits/2):                false, // many bytes, still whole
		"":                                              false,
		strings.Repeat("x", textUnits-1) + "\U0001F600": true,
	} {
		if sameText(shown, shown+" and more") != same {
			t.Errorf("%d bytes: same = %v", len(shown), !same)
		}
	}
}

// A field without a value is an empty one, before and after.
func TestSetTextOfAnEmptyField(t *testing.T) {
	f := form()
	f.nodes[3].hasVal = false
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	to := find(t, s, "To").Ref
	if err := g.SetText(ctxBG, s.ID, to, "bia"); !errors.Is(err, ErrActionUnconfirmed) {
		t.Fatalf("an ignored text: %v", err)
	}
	f.after = func(f *fakeAX, _ string) { f.nodes[3].val.text, f.nodes[3].hasVal = "bia", true }
	if err := g.SetText(ctxBG, s.ID, to, "bia"); err != nil {
		t.Fatal(err)
	}
	f.after = func(f *fakeAX, _ string) { f.nodes[3].val.text, f.nodes[3].hasVal = "", false }
	if err := g.SetText(ctxBG, s.ID, to, ""); err != nil {
		t.Fatalf("cleared: %v", err)
	}
}

// Once the application took a change, no failed check afterwards says that it didn't happen.
func TestFailedCheckAfterTheChange(t *testing.T) {
	for _, code := range []int{axAttributeUnsupported, axNoValue, axIllegalArgument, axAPIDisabled, axInvalidElement, axCannotComplete, axFailure} {
		f := form()
		g := start(t, f, Config{})
		s := snap(t, g, desktop.A11yQuery{})
		to := find(t, s, "To").Ref
		f.after = func(f *fakeAX, _ string) { f.nodes[3].err = map[string]error{"attrs": axError(code)} }
		if err := g.Do(ctxBG, s.ID, to, "focus"); !errors.Is(err, ErrActionUnconfirmed) {
			t.Errorf("focus, AXError %d: %v", code, err)
		}
		f.edit(func() { f.nodes[3].err = nil })
		f.after = func(f *fakeAX, _ string) { f.nodes[3].err = map[string]error{"value": axError(code)} }
		if err := g.SetText(ctxBG, s.ID, to, "bia"); !errors.Is(err, ErrActionUnconfirmed) {
			t.Errorf("set text, AXError %d: %v", code, err)
		}
	}
}

func TestRefusals(t *testing.T) {
	locked := errors.New("the screen is locked")
	for name, c := range map[string]struct {
		cfg    Config
		change func(f *fakeAX)
		q      desktop.A11yQuery
		want   string
	}{
		"no permission":    {change: func(f *fakeAX) { f.denied = true }, want: "Accessibility"},
		"locked":           {cfg: Config{Session: func() error { return locked }}, want: "locked"},
		"negative pid":     {q: desktop.A11yQuery{PID: -1}, want: "invalid"},
		"negative nodes":   {q: desktop.A11yQuery{MaxNodes: -1}, want: "invalid"},
		"no such process":  {q: desktop.A11yQuery{PID: 5}, want: "no window"},
		"nothing focused":  {cfg: Config{Windows: &fake.Windows{}}, want: "no window has focus"},
		"minimized":        {change: func(f *fakeAX) { f.nodes[1].minimized = yes }, want: "minimized"},
		"window not found": {change: func(f *fakeAX) { f.wins = nil }, want: "doesn't list this window"},
		"window moved":     {change: func(f *fakeAX) { f.wins[0].bounds.X += 40 }, want: "doesn't list this window"},
		"listing failed":   {change: func(f *fakeAX) { f.winErr = errBusy }, want: "did not answer"},
		"own window": {cfg: Config{Windows: &fake.Windows{Items: []desktop.Window{{PID: selfPID, Focused: true, Bounds: winRect}}}},
			want: "its own windows"},
		"off screen": {cfg: Config{Windows: &fake.Windows{Items: []desktop.Window{{PID: appPID, Focused: true}}}}, want: "not on screen"},
	} {
		t.Run(name, func(t *testing.T) {
			f := form()
			if c.change != nil {
				c.change(f)
			}
			_, err := start(t, f, c.cfg).Snapshot(ctxBG, c.q)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v", err)
			}
		})
	}
	if err := (&engine[int]{c: &fakeAX{denied: true}}).allowed(); !errors.Is(err, ErrPermission) {
		t.Fatalf("%v", err)
	}
}

func TestClose(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	s := snap(t, g, desktop.A11yQuery{})
	if f.held() == 0 {
		t.Fatal("the snapshot holds nothing")
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if n := f.held(); n != 0 {
		t.Fatalf("%d references after Close", n)
	}
	if err := g.Do(ctxBG, s.ID, 1, "click"); !errors.Is(err, errClosed) {
		t.Fatalf("%v", err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCloseWithAStuckApplication(t *testing.T) {
	old := closeWait
	closeWait = 20 * time.Millisecond
	defer func() { closeWait = old }()
	f := form()
	g := newEngine[int](f, Config{Windows: &fake.Windows{Items: listed()}}, selfPID)
	s := snap(t, g, desktop.A11yQuery{})
	f.entered, f.stall = make(chan string, 1), make(chan struct{})
	res := make(chan error, 1)
	go func() { res <- g.Do(ctxBG, s.ID, find(t, s, "Send").Ref, "click") }()
	<-f.entered
	if err := g.Close(); err == nil {
		t.Fatal("no word about the stuck application")
	}
	close(f.stall)
	if err := <-res; err != nil {
		t.Fatalf("the action did finish: %v", err)
	}
	for end := time.Now().Add(5 * time.Second); f.held() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d references leaked", f.held())
		}
	}
}

func TestConcurrentUse(t *testing.T) {
	f := form()
	g := start(t, f, Config{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				s, err := g.Snapshot(ctxBG, desktop.A11yQuery{})
				if err != nil {
					t.Error(err)
					return
				}
				if err := g.Do(ctxBG, s.ID, 1, "click"); err != nil && !errors.Is(err, desktop.ErrStaleSnapshot) {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}
