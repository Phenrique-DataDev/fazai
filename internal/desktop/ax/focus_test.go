package ax

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestMatchWindow(t *testing.T) {
	other := desktop.Rect{X: 5, Y: 5, W: 300, H: 200}
	w := func(title string, r desktop.Rect, focused bool) axWindow[int] {
		return axWindow[int]{title: title, bounds: r, focused: focused}
	}
	near := winRect
	near.X += 0.5
	for name, c := range map[string]struct {
		ws    []axWindow[int]
		title string
		front bool
		want  int
		err   error
	}{
		"by place":              {ws: []axWindow[int]{w("A", other, false), w("B", near, false)}, want: 1},
		"title differs":         {ws: []axWindow[int]{w("Page - Browser", winRect, false)}, title: "Something", want: 0},
		"none":                  {ws: []axWindow[int]{w("A", other, true)}, title: "A", err: errNoWindow},
		"by title":              {ws: []axWindow[int]{w("A", winRect, false), w("B", winRect, false)}, title: "B", want: 1},
		"by longer title":       {ws: []axWindow[int]{w("A", winRect, false), w("B - App", winRect, false)}, title: "B", want: 1},
		"exact title first":     {ws: []axWindow[int]{w("B - App", winRect, false), w("B", winRect, false)}, title: "B", want: 1},
		"twins":                 {ws: []axWindow[int]{w("A", winRect, false), w("A", winRect, true)}, title: "A", err: errWhich},
		"front twin":            {ws: []axWindow[int]{w("A", winRect, false), w("A", winRect, true)}, title: "A", front: true, want: 1},
		"twins, titles unknown": {ws: []axWindow[int]{w("A", winRect, false), w("B", winRect, false)}, err: errWhich},
	} {
		i, err := matchWindow(c.ws, Window{Title: c.title, Bounds: winRect, Front: c.front})
		if !errors.Is(err, c.err) || (err == nil && i != c.want) {
			t.Errorf("%s: %d, %v", name, i, err)
		}
	}
}

// Another window in the place of one that is not on screen is not that one: raising it would leave
// the user in front of the wrong window.
func TestMatchHiddenWindow(t *testing.T) {
	ws := []axWindow[int]{{title: "Inbox", bounds: winRect, focused: true}}
	for title, want := range map[string]error{"Report": errNoWindow, "Inbox": nil, "In": nil} {
		if _, err := matchWindow(ws, Window{Title: title, Bounds: winRect, Hidden: true}); !errors.Is(err, want) {
			t.Errorf("%q: %v", title, err)
		}
	}

	f := background()
	f.wins[0].title = "Inbox"
	w := formWindow()
	w.Hidden = true
	if err := focusRig(t, f).Focus(ctxBG, w, nil); !errors.Is(err, errNoWindow) {
		t.Fatalf("%v", err)
	}
	if got := f.done(); slices.Contains(got, "AXRaise 1") || !slices.Contains(got, "activate") {
		t.Fatalf("%v", got)
	}
}

func focusRig(t *testing.T, f *fakeAX) *focuser[int] {
	t.Helper()
	fc := newFocuser[int](f, nil, nil, selfPID)
	fc.limit = 400 * time.Millisecond
	t.Cleanup(func() {
		fc.gate <- struct{}{} // the last request is over
		if n := f.held(); n != 0 {
			t.Errorf("%d element references leaked", n)
		}
	})
	return fc
}

func formWindow() Window { return Window{PID: appPID, Title: "Form", Bounds: winRect} }

// background is the form's application behind another one, with a window that becomes focused
// when it is asked to.
func background() *fakeAX {
	f := form()
	f.wins[0].focused, f.wins[0].main = false, false
	f.after = func(f *fakeAX, op string) {
		switch op {
		case "app AXFrontmost=true":
			f.flags[attrFrontmost] = true
		case "AXRaise 1":
			f.wins[0].focused = true
		case "AXMinimized=false 1":
			f.wins[0].minimized = false
			f.wins[0].bounds.Y++
		case "app AXHidden=false":
			f.flags[attrHidden] = false
		}
	}
	return f
}

func TestFocusWindow(t *testing.T) {
	f := background()
	f.flags[attrHidden] = true
	f.wins[0].minimized = true
	f.effErr = errUnsupported // refusals of single steps don't matter if the window ends up focused
	if err := focusRig(t, f).Focus(ctxBG, formWindow(), nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"app AXHidden=false", "AXMinimized=false 1", "AXRaise 1", "AXMain=true 1", "activate", "app AXFrontmost=true"}
	if got := f.done(); !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
}

// The request going through is not the focus having changed.
func TestFocusIsChecked(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(f *fakeAX)
		confirm func() (bool, error)
		want    string
	}{
		"application stays behind": {change: func(f *fakeAX) { f.after = nil }, want: "did not bring"},
		"another window in front": {change: func(f *fakeAX) {
			f.after = func(f *fakeAX, op string) { f.flags[attrFrontmost] = true }
		}, want: "did not bring"},
		"the window list disagrees": {confirm: func() (bool, error) { return false, nil }, want: "did not bring"},
		"the window list fails":     {confirm: func() (bool, error) { return false, errBoom }, want: "boom"},
		"stuck application":         {change: func(f *fakeAX) { f.effErr = errBusy }, want: "did not answer"},
		"application quit":          {change: func(f *fakeAX) { f.effErr = errGone }, want: "no longer available"},
	} {
		t.Run(name, func(t *testing.T) {
			f := background()
			if c.change != nil {
				c.change(f)
			}
			err := focusRig(t, f).Focus(ctxBG, formWindow(), c.confirm)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v", err)
			}
		})
	}
}

// A window on another Space appears only once its application is active.
func TestFocusOnAnotherSpace(t *testing.T) {
	f := background()
	wins := f.wins
	f.wins = nil
	inner := f.after
	f.after = func(f *fakeAX, op string) {
		if op == "activate" {
			f.wins = wins
		}
		if len(f.wins) > 0 {
			inner(f, op)
		}
	}
	if err := focusRig(t, f).Focus(ctxBG, formWindow(), nil); err != nil {
		t.Fatal(err)
	}
	f = background()
	f.wins = nil
	f.after = nil
	if err := focusRig(t, f).Focus(ctxBG, formWindow(), nil); !errors.Is(err, errNoWindow) {
		t.Fatalf("%v", err)
	}
}

func TestFocusRefusals(t *testing.T) {
	f := background()
	fc := focusRig(t, f)
	if err := fc.Focus(ctxBG, Window{PID: selfPID, Bounds: winRect}, nil); err == nil {
		t.Error("focused fazai")
	}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if err := fc.Focus(ctx, formWindow(), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	twin := f.wins[0]
	f.wins = append(f.wins, twin)
	if err := fc.Focus(ctxBG, formWindow(), nil); !errors.Is(err, errWhich) {
		t.Errorf("%v", err)
	}
	f.denied = true
	if err := fc.Focus(ctxBG, formWindow(), nil); !errors.Is(err, ErrPermission) {
		t.Errorf("%v", err)
	}
	f.denied = false
	fc.session = func() error { return errBoom }
	if err := fc.Focus(ctxBG, formWindow(), nil); !errors.Is(err, errBoom) {
		t.Errorf("%v", err)
	}
	if got := f.done(); len(got) != 0 {
		t.Fatalf("a refused focus did %v", got)
	}
}

// A cancelled caller returns at once and no further step is sent.
func TestFocusCancelled(t *testing.T) {
	f := background()
	f.entered, f.stall = make(chan string, 1), make(chan struct{})
	fc := focusRig(t, f)
	fc.limit = 5 * time.Second
	ctx, cancel := context.WithCancel(ctxBG)
	go func() { <-f.entered; cancel() }()
	if err := fc.Focus(ctx, formWindow(), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	close(f.stall)
	fc.gate <- struct{}{}
	<-fc.gate
	if got := f.done(); len(got) != 1 {
		t.Fatalf("went on after the caller left: %v", got)
	}
}

func TestLists(t *testing.T) {
	f := background()
	f.wins[0].bounds = winRect
	fc := focusRig(t, f)
	near, bubble := winRect, desktop.Rect{X: 1, Y: 2, W: 83, H: 45}
	near.X += 0.5
	pid := formWindow().PID
	ws := []Window{{PID: pid, Bounds: bubble}, {PID: pid, Bounds: near}}
	if got, err := fc.Lists(ctxBG, ws); err != nil || !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("%v %v", got, err)
	}
	if got, err := fc.Lists(ctxBG, nil); err != nil || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	if _, err := fc.Lists(ctx, ws); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// While a window is being focused the answer is "busy", at once.
	fc.gate <- struct{}{}
	if _, err := fc.Lists(ctxBG, ws); !errors.Is(err, errBusy) {
		t.Fatal(err)
	}
	<-fc.gate
}
