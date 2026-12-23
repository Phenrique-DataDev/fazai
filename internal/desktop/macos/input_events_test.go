package macos

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/macinput"
)

var inputActions = map[string]func(*Input, context.Context) error{
	"move":  func(e *Input, ctx context.Context) error { return e.Move(ctx, desktop.Point{X: 300, Y: 200}) },
	"click": func(e *Input, ctx context.Context) error { return e.Click(ctx, desktop.Point{X: 300, Y: 200}, 0, 2) },
	"drag": func(e *Input, ctx context.Context) error {
		return e.Drag(ctx, desktop.Point{X: 300, Y: 200}, desktop.Point{X: 600, Y: 400})
	},
	"scroll": func(e *Input, ctx context.Context) error { return e.Scroll(ctx, desktop.Point{X: 300, Y: 200}, 0, 40) },
	"keys":   func(e *Input, ctx context.Context) error { return e.Keys(ctx, []string{"super", "shift", "t"}) },
	"type":   func(e *Input, ctx context.Context) error { return e.Type(ctx, strings.Repeat("olá\n", 9)) },
}

func TestInputRefusesUnlessAllSafe(t *testing.T) {
	boom := errors.New("nobody watches")
	for name, act := range inputActions {
		for _, tt := range []struct {
			name string
			edit func(*inputFake)
			want error
		}{
			{"no accessibility", func(f *inputFake) { f.st.Accessibility = false }, macinput.ErrAccessibility},
			{"no post permission", func(f *inputFake) { f.noPost = true }, macinput.ErrAccessibility},
			{"secure input", func(f *inputFake) { f.st.SecureInput = true }, macinput.ErrSecureInput},
			{"locked", func(f *inputFake) { f.st.Locked = true }, macinput.ErrLocked},
			{"not on console", func(f *inputFake) { f.st.OnConsole = false }, macinput.ErrNotOnConsole},
			{"unwatched", func(f *inputFake) { f.watchErr = boom }, boom},
		} {
			f := newInputFake()
			tt.edit(f)
			if err := act(f.input(), context.Background()); !errors.Is(err, tt.want) {
				t.Errorf("%s, %s: %v, want %v", name, tt.name, err, tt.want)
			}
			if len(f.batches) != 0 {
				t.Errorf("%s, %s: sent %v", name, tt.name, f.batches)
			}
		}
		f := newInputFake()
		if err := act(newInput(f, nil), context.Background()); !errors.Is(err, errInputUnwatched) || len(f.batches) != 0 {
			t.Errorf("%s without a watcher: %v, sent %v", name, err, f.batches)
		}
	}
}

// Whatever goes wrong after any batch, nothing more of the action is sent and nothing stays down.
func TestInputStopsAndReleasesAtEveryPoint(t *testing.T) {
	stops := map[string]func(*inputFake, context.CancelFunc){
		"cancelled":    func(_ *inputFake, cancel context.CancelFunc) { cancel() },
		"secure input": func(f *inputFake, _ context.CancelFunc) { f.st.SecureInput = true },
		"locked":       func(f *inputFake, _ context.CancelFunc) { f.st.Locked = true },
		"watcher died": func(f *inputFake, _ context.CancelFunc) { f.watchErr = errors.New("gone") },
	}
	for name, act := range inputActions {
		whole := newInputFake()
		if err := act(whole.input(), context.Background()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if k, b := whole.leftDown(); k+b != 0 {
			t.Fatalf("%s leaves %d keys and %d buttons down", name, k, b)
		}
		for why, stop := range stops {
			for at := 1; at < len(whole.batches); at++ {
				f := newInputFake()
				ctx, cancel := context.WithCancel(context.Background())
				f.onSend = func(n int) {
					if n == at {
						stop(f, cancel)
					}
				}
				err := act(f.input(), ctx)
				cancel()
				if err == nil {
					t.Errorf("%s, %s after batch %d: no error", name, why, at)
				}
				if k, b := f.leftDown(); k+b != 0 {
					t.Errorf("%s, %s after batch %d: %d keys and %d buttons down", name, why, at, k, b)
				}
				for _, ev := range slices.Concat(f.batches[at:]...) {
					if ev.down || ev.kind == inputMove || ev.kind == inputWheel {
						t.Errorf("%s, %s after batch %d: still sent %+v", name, why, at, ev)
					}
				}
			}
		}
	}
}

// macOS drops events silently once the post permission is gone, so a long action must notice.
func TestInputNoticesARevokedPostPermission(t *testing.T) {
	f := newInputFake()
	f.onSend = func(n int) { f.noPost = n >= 3 }
	err := f.input().Type(context.Background(), strings.Repeat("0123456789", 500))
	if !errors.Is(err, macinput.ErrAccessibility) {
		t.Fatalf("Type = %v", err)
	}
	if most := 3 + int(inputPostFresh/inputTextDelay); len(f.batches) > most {
		t.Errorf("%d batches went out, want at most %d", len(f.batches), most)
	}
}

func TestInputDragReleasesWhereThePointerIs(t *testing.T) {
	f := newInputFake()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onSend = func(int) {
		if evs := f.others(); len(evs) == 1 && f.x > 400 {
			f.x, f.y = 77, 88 // the user grabbed the mouse
			cancel()
		}
	}
	if err := f.input().Drag(ctx, desktop.Point{X: 300, Y: 200}, desktop.Point{X: 600, Y: 400}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Drag = %v", err)
	}
	evs := f.others()
	if up := evs[len(evs)-1]; len(evs) != 2 || up.down || up.x != 77 || up.y != 88 {
		t.Errorf("events %+v", evs)
	}
}

func TestInputDrag(t *testing.T) {
	f := newInputFake()
	if err := f.input().Drag(context.Background(), desktop.Point{X: 300, Y: 200}, desktop.Point{X: 600, Y: 400}); err != nil {
		t.Fatal(err)
	}
	pressed := false
	for _, ev := range slices.Concat(f.batches...) {
		switch ev.kind {
		case inputButton:
			pressed = ev.down
			if want := (desktop.Point{X: 300, Y: 200}); pressed && (ev.x != want.X || ev.y != want.Y) {
				t.Errorf("pressed at %+v", ev)
			}
			if !pressed && (ev.x != 600 || ev.y != 400) {
				t.Errorf("released at %+v", ev)
			}
		case inputMove:
			if ev.down != pressed {
				t.Errorf("move %+v while pressed = %v", ev, pressed)
			}
		}
	}
	// Both ends are checked first.
	f = newInputFake()
	if err := f.input().Drag(context.Background(), desktop.Point{X: 300, Y: 200}, desktop.Point{X: 6000, Y: 400}); !errors.Is(err, desktop.ErrOffscreen) || len(f.batches) != 0 {
		t.Errorf("offscreen end: %v, sent %v", err, f.batches)
	}
}

func TestInputPartialFailureReleases(t *testing.T) {
	f := newInputFake()
	f.limit = 3 // Command, Shift and T go down, no release
	err := f.input().Keys(context.Background(), []string{"super", "shift", "t"})
	if err == nil || !strings.Contains(err.Error(), "3 of 6") {
		t.Fatalf("Keys = %v", err)
	}
	if k, _ := f.leftDown(); k != 0 {
		t.Errorf("%d keys down", k)
	}
	want := []inputEvent{
		{kind: inputKey, key: 0x11, flags: keyFlags([]uint16{keyLeftCommand, keyLeftShift})},
		{kind: inputKey, key: keyLeftCommand, flags: keyFlags([]uint16{keyLeftShift})},
		{kind: inputKey, key: keyLeftShift},
	}
	if got := f.batches[1]; !slices.EqualFunc(got, want, inputSame) {
		t.Errorf("release %+v, want %+v", got, want)
	}
}

func TestInputKeepsTrackOfWhatItCouldNotRelease(t *testing.T) {
	f := newInputFake()
	e := f.input()
	f.limit = 1
	f.onSend = func(int) { f.st.Accessibility = false }
	if err := e.Keys(context.Background(), []string{"super", "c"}); !errors.Is(err, macinput.ErrAccessibility) {
		t.Fatalf("Keys = %v", err)
	}
	if err := e.ReleaseAll(context.Background()); !errors.Is(err, macinput.ErrAccessibility) {
		t.Errorf("ReleaseAll = %v, want it to say Command is still down", err)
	}
	f.onSend, f.limit, f.st.Accessibility = nil, 0, true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.ReleaseAll(ctx); err != nil {
		t.Fatal(err)
	}
	if k, _ := f.leftDown(); k != 0 {
		t.Errorf("%d keys down", k)
	}
	n := len(f.batches)
	if err := e.ReleaseAll(ctx); err != nil || len(f.batches) != n {
		t.Errorf("a second ReleaseAll sent something (%v)", err)
	}
}

func inputSame(a, b inputEvent) bool { return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b) }

func TestInputOffscreen(t *testing.T) {
	f := newInputFake()
	// A second display to the left, shorter than the first: below it there is nothing.
	f.rects = append(f.rects, desktop.Rect{X: -1000, Y: 0, W: 1000, H: 600})
	e := f.input()
	for _, p := range []desktop.Point{
		{X: 1440, Y: 10}, {X: 10, Y: 900}, {X: -1, Y: 700}, {X: -1000.5, Y: 10}, {X: 10, Y: -0.5},
		{X: math.NaN(), Y: 1}, {X: math.Inf(1), Y: 1},
	} {
		if err := e.Click(context.Background(), p, desktop.ButtonLeft, 1); !errors.Is(err, desktop.ErrOffscreen) {
			t.Errorf("%v: %v", p, err)
		}
	}
	if len(f.batches) != 0 {
		t.Fatalf("sent %v", f.batches)
	}
	// Crossing the gap sends no point inside it.
	f.x, f.y = 1000, 890
	if err := e.Move(context.Background(), desktop.Point{X: -900, Y: 590}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range slices.Concat(f.batches...) {
		if !inputOnscreen(f.rects, desktop.Point{X: ev.x, Y: ev.y}) {
			t.Errorf("sent offscreen point %+v", ev)
		}
	}
	if f.x != -900 || f.y != 590 {
		t.Errorf("pointer at %v, %v", f.x, f.y)
	}
}

func TestInputWontClickWhereThePointerIsNot(t *testing.T) {
	f := newInputFake()
	f.stuck = true
	if err := f.input().Click(context.Background(), desktop.Point{X: 300, Y: 200}, desktop.ButtonLeft, 1); err == nil {
		t.Fatal("clicked anyway")
	}
	if evs := f.others(); len(evs) != 0 {
		t.Errorf("sent %+v", evs)
	}
}

func TestInputClick(t *testing.T) {
	f := newInputFake()
	if err := f.input().Click(context.Background(), desktop.Point{X: 300.7, Y: 200.2}, desktop.ButtonRight, 2); err != nil {
		t.Fatal(err)
	}
	ev := inputEvent{kind: inputButton, button: desktop.ButtonRight, x: 300, y: 200}
	var want []inputEvent
	for _, s := range []struct {
		clicks int
		down   bool
	}{{1, true}, {1, false}, {2, true}, {2, false}} {
		ev.clicks, ev.down = s.clicks, s.down
		want = append(want, ev)
	}
	if got := f.batches[len(f.batches)-1]; !slices.EqualFunc(got, want, inputSame) {
		t.Errorf("got %+v", got)
	}
	for _, bad := range []struct {
		b desktop.Button
		n int
	}{{0, 0}, {0, 4}, {3, 1}, {-1, 1}} {
		if err := f.input().Click(context.Background(), desktop.Point{X: 1, Y: 1}, bad.b, bad.n); err == nil {
			t.Errorf("button %d, count %d accepted", bad.b, bad.n)
		}
	}
}

func TestInputScroll(t *testing.T) {
	f := newInputFake()
	if err := f.input().Scroll(context.Background(), desktop.Point{X: 5, Y: 5}, -2, 23); err != nil {
		t.Fatal(err)
	}
	var got [][2]int32
	for _, ev := range f.others() {
		got = append(got, [2]int32{ev.dx, ev.dy})
	}
	// Down and right are negative for macOS.
	if want := [][2]int32{{6, -30}, {0, -30}, {0, -9}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if err := f.input().Scroll(context.Background(), desktop.Point{X: 5, Y: 5}, 0, math.MinInt); err == nil {
		t.Error("an absurd scroll was accepted")
	}
}

func TestInputType(t *testing.T) {
	const text = "Olá, açúcar 🙂🙂🙂🙂🙂🙂🙂🙂🙂🙂🙂 fim\r\n\tx\ry"
	f := newInputFake()
	if err := f.input().Type(context.Background(), text); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for i, b := range f.batches {
		if len(b) != 2 || !b[0].down || b[1].down || b[0].key != b[1].key || !slices.Equal(b[0].text, b[1].text) || b[0].flags != 0 {
			t.Fatalf("batch %d: %+v", i, b)
		}
		switch ev := b[0]; {
		case ev.kind == inputKey && ev.key == keyReturn:
			got.WriteByte('\n')
		case ev.kind == inputKey && ev.key == keyTab:
			got.WriteByte('\t')
		case ev.kind == inputText:
			if len(ev.text) == 0 || len(ev.text) > inputTextUnits {
				t.Errorf("batch %d has %d units", i, len(ev.text))
			}
			if last := rune(ev.text[len(ev.text)-1]); last >= 0xD800 && last < 0xDC00 {
				t.Errorf("batch %d splits a surrogate pair", i)
			}
			got.WriteString(string(utf16.Decode(ev.text)))
		}
	}
	if want := "Olá, açúcar 🙂🙂🙂🙂🙂🙂🙂🙂🙂🙂🙂 fim\n\tx\ny"; got.String() != want {
		t.Errorf("typed %q, want %q", got.String(), want)
	}
	n := len(f.batches)
	for _, bad := range []string{"a\x08", "\x1b[A", "\xff", "\u0085"} {
		if err := f.input().Type(context.Background(), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if len(f.batches) != n {
		t.Error("part of a rejected text was sent")
	}
}

// What CheckText accepts is what Type accepts, so a refusal comes before the user is asked.
func TestCheckText(t *testing.T) {
	for text, ok := range map[string]bool{
		"héllo €\r\n\t😀\rnext": true, "no\u00a0break": true, "bell\a": false, "\x1b[0m": false, "\xff": false,
	} {
		if err := new(Input).CheckText(text); (err == nil) != ok {
			t.Errorf("%q: %v, want ok %v", text, err, ok)
		}
	}
}
