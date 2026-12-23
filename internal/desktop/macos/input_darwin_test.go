//go:build darwin && cgo

package macos

import (
	"context"
	"errors"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/macinput"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

const inputLayoutPrefix = "com.apple.keylayout."

// Keyboard layouts can only be read on the main thread, which is where Go runs init.
var inputLayouts = map[string]*keyTable{}

func init() {
	for _, id := range []string{"US", "Brazilian-ABNT2", "German", "French", "Dvorak", "DVORAK-QWERTYCMD", "Russian"} {
		if t, err := inputLayout(inputLayoutPrefix + id); err == nil {
			inputLayouts[id] = t
		}
	}
	if t, err := inputLayout(""); err == nil {
		inputLayouts["current"] = t
	}
}

func TestInputRealLayouts(t *testing.T) {
	if len(inputLayouts) == 0 {
		t.Skip("no keyboard layouts here (no login session)")
	}
	for _, tt := range []struct {
		layout string
		keys   []string
		want   []uint16
	}{
		{"US", []string{"cmd", "["}, []uint16{0x37, 0x21}},
		{"US", []string{"cmd", "/"}, []uint16{0x37, 0x2C}},
		{"Brazilian-ABNT2", []string{"cmd", "["}, []uint16{0x37, 0x1E}},
		{"Brazilian-ABNT2", []string{"cmd", "/"}, []uint16{0x37, 0x5E}},
		{"Brazilian-ABNT2", []string{"cmd", "c"}, []uint16{0x37, 0x08}},
		{"German", []string{"cmd", "z"}, []uint16{0x37, 0x10}},
		{"French", []string{"cmd", "a"}, []uint16{0x37, 0x0C}},
		{"Dvorak", []string{"cmd", "c"}, []uint16{0x37, 0x22}},
		{"DVORAK-QWERTYCMD", []string{"cmd", "c"}, []uint16{0x37, 0x08}},
		{"DVORAK-QWERTYCMD", []string{"ctrl", "c"}, []uint16{0x3B, 0x22}},
		{"Russian", []string{"ctrl", "c"}, []uint16{0x3B, 0x08}},
	} {
		table := inputLayouts[tt.layout]
		if table == nil {
			t.Logf("%s: not available here", tt.layout)
			continue
		}
		got, err := keyChord(tt.keys, func() (*keyTable, error) { return table, nil })
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s %v: %#x, %v; want %#x", tt.layout, tt.keys, got, err, tt.want)
		}
	}
	// Every token the contract names works on ABNT2.
	if table := inputLayouts["Brazilian-ABNT2"]; table != nil {
		for _, c := range "abcdefghijklmnopqrstuvwxyz0123456789" + keyPunct {
			for _, with := range []string{"super", "ctrl"} {
				if _, err := keyChord([]string{with, string(c)}, func() (*keyTable, error) { return table, nil }); err != nil {
					t.Errorf("ABNT2 %s+%c: %v", with, c, err)
				}
			}
		}
	}
}

// Off the main thread the layout needs a running main loop. Here there is none, so it must give
// up. Go may run one of these goroutines on the main thread, but not both.
func TestInputLayoutGivesUpWithoutAMainLoop(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			both.Done()
			both.Wait()
			_, err := inputLayout("")
			errs <- err
		}()
	}
	if a, b := <-errs, <-errs; a == nil && b == nil {
		t.Fatal("read a layout off the main thread with no main loop")
	}
}

func TestInputBuiltEvents(t *testing.T) {
	cmd := keyModifiers[keyLeftCommand]
	units := utf16.Encode([]rune("ação 🙂"))
	for _, tt := range []struct {
		name  string
		ev    inputEvent
		kind  uint32
		check func(inputBuilt) bool
	}{
		{"move", inputEvent{kind: inputMove, x: 12, y: 34}, 5, func(b inputBuilt) bool { return b.x == 12 && b.y == 34 }},
		{"drag", inputEvent{kind: inputMove, x: -12, y: 34, down: true}, 6, func(b inputBuilt) bool { return b.x == -12 }},
		{"second click", inputEvent{kind: inputButton, x: 1, y: 2, clicks: 2, down: true}, 1, func(b inputBuilt) bool { return b.clicks == 2 }},
		{"left up", inputEvent{kind: inputButton, clicks: 1}, 2, func(b inputBuilt) bool { return b.clicks == 1 }},
		{"right down", inputEvent{kind: inputButton, button: desktop.ButtonRight, clicks: 1, down: true}, 3, func(b inputBuilt) bool { return b.button == 1 }},
		{"middle down", inputEvent{kind: inputButton, button: desktop.ButtonMiddle, clicks: 1, down: true}, 25, func(b inputBuilt) bool { return b.button == 2 }},
		{"wheel", inputEvent{kind: inputWheel, x: 5, y: 6, dx: 3, dy: -30}, 22, func(b inputBuilt) bool { return b.dx == 3 && b.dy == -30 && b.x == 5 && b.y == 6 }},
		{"command down", inputEvent{kind: inputKey, key: keyLeftCommand, down: true, flags: cmd}, 12, func(b inputBuilt) bool { return b.flags&0x10207F == cmd }},
		{"command up", inputEvent{kind: inputKey, key: keyLeftCommand}, 12, func(b inputBuilt) bool { return b.flags&0x10207F == 0 }},
		{"command+C", inputEvent{kind: inputKey, key: 8, down: true, flags: cmd}, 10, func(b inputBuilt) bool { return b.key == 8 && b.flags&cmd == cmd }},
		{"arrow keeps fn", inputEvent{kind: inputKey, key: 0x7B, down: true}, 10, func(b inputBuilt) bool { return b.flags&0xA00000 == 0xA00000 }},
		{"text", inputEvent{kind: inputText, down: true, text: units}, 10, func(b inputBuilt) bool { return slices.Equal(b.text, units) }},
		{"text up", inputEvent{kind: inputText, text: units}, 11, func(b inputBuilt) bool { return slices.Equal(b.text, units) }},
	} {
		b, err := inputBuild(tt.ev)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if b.kind != tt.kind || !tt.check(b) {
			t.Errorf("%s: %+v", tt.name, b)
		}
		if b.pid != int64(os.Getpid()) || b.tag != macinput.EventTag {
			t.Errorf("%s: pid %d, tag %#x: the watcher would take it for the user", tt.name, b.pid, b.tag)
		}
	}
	if _, err := inputBuild(inputEvent{kind: inputText, text: make([]uint16, inputTextUnits+1)}); err == nil {
		t.Error("too much text for one event accepted")
	}
}

// The user's own events are never held back while fazai acts.
func TestInputNeverSuppressesTheUser(t *testing.T) {
	if s, after, drag := inputSuppression(); s != 0 || after != 7 || drag != 7 {
		t.Errorf("suppression %v s, filters %#x and %#x", s, after, drag)
	}
}

func TestInputRealQueries(t *testing.T) {
	rects, err := inputNative{}.displays()
	if err != nil {
		t.Skipf("no display: %v", err)
	}
	for _, r := range rects {
		if r.Empty() {
			t.Errorf("empty display %+v", r)
		}
	}
	if x, y, err := (inputNative{}).pointer(); err != nil || math.IsNaN(x+y) {
		t.Errorf("pointer %v, %v: %v", x, y, err)
	}
}

// The real backend with nobody watching. ready fails, so nothing could be sent.
func TestInputRealBackendNeedsAWatcher(t *testing.T) {
	for name, act := range inputActions {
		if err := act(NewInput(takeover.Ready), context.Background()); err == nil {
			t.Errorf("%s went ahead", name)
		}
	}
}

// Moves the real pointer a few points and back while a real watcher runs: fazai's own events must
// come back marked, not as the user's. Don't touch anything while it runs.
func TestLiveInput(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_MACOS_INPUT") != "1" {
		t.Skip("set FAZAI_LIVE_MACOS_INPUT=1 to move the real pointer")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	healthy := make(chan struct{}, 1)
	ended := make(chan error, 1)
	var faults []string
	var events []takeover.Kind
	go func() {
		ended <- takeover.New().Run(ctx, func(ev takeover.Event) { events = append(events, ev.Kind) }, func(h takeover.Health) {
			if !h.OK() {
				faults = append(faults, h.Fault)
				return
			}
			select {
			case healthy <- struct{}{}:
			default:
			}
		})
	}()
	select {
	case <-healthy:
	case err := <-ended:
		t.Fatalf("no watcher: %v", err)
	}
	x, y, err := inputNative{}.pointer()
	if err != nil {
		t.Fatal(err)
	}
	e := NewInput(takeover.Ready)
	for i := range 6 {
		start := time.Now()
		if err := e.Move(ctx, desktop.Point{X: math.Floor(x) + float64(40*((i+1)%2)), Y: math.Floor(y)}); err != nil {
			t.Error(err)
		}
		t.Logf("move %d took %v", i, time.Since(start))
	}
	time.Sleep(time.Second) // time for a swallowed event to be noticed
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Errorf("watcher: %v", err)
	}
	if len(events) != 0 || len(faults) != 0 {
		t.Errorf("fazai's own moves read as events %v, faults %s", events, strings.Join(faults, "; "))
	}
}
