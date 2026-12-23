package winhud

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

var testShortcut = cocoa.Key{Code: macKeys["space"], Mods: cocoa.ModControl | cocoa.ModOption}

// press presses a shortcut now, and reports false when fazai does not hold it.
func (r *macRig) press(k cocoa.Key, own bool) (held bool) {
	r.t.Helper()
	time.Sleep(3 * time.Millisecond)
	r.main(func() {
		if h := r.m.keys[k]; h != nil {
			held = true
			h.pressed(r.m.uptime(), own)
		}
	})
	return held
}

// typed types into the prompt now, as the user or as fazai, and reports whether it was let in.
func (r *macRig) typed(s string, own bool) (in bool) {
	r.t.Helper()
	time.Sleep(3 * time.Millisecond)
	r.main(func() { in = r.m.prompts[0].types(s, cocoa.Input{At: r.m.uptime(), Own: own}) })
	return in
}

// openPrompt opens the prompt with the shortcut.
func (r *macRig) openPrompt() *fakePrompt {
	r.t.Helper()
	if !r.press(testShortcut, false) {
		r.t.Fatal("the shortcut is not registered")
	}
	r.until("the prompt", func() bool { return len(r.m.prompts) == 1 && r.m.prompts[0].key })
	return r.m.prompts[0]
}

func TestMacPrompt(t *testing.T) {
	r := newMacRig(t)
	p := r.openPrompt()
	r.main(func() {
		// 520 points wide in a 1440 point display, a fifth down its 805 point work area.
		if p.at != (cocoa.Rect{X: 460, Y: 186, W: 520, H: 52}) {
			t.Errorf("prompt at %+v", p.at)
		}
	})
	r.typed("  ", false)
	r.typed("\r", false)
	r.idle()
	if got := r.ctl.requests(); len(got) != 0 || !p.visible {
		t.Fatalf("a blank request: sent %q, prompt open %t", got, p.visible)
	}
	r.typed("envie a declaração ", false)
	r.typed("\x1b", false)
	r.until("the prompt closed by Esc", func() bool { return !p.visible })
	r.press(testShortcut, false)
	r.until("the prompt again", func() bool { return p.visible })
	r.press(testShortcut, false)
	r.until("the prompt closed by its shortcut", func() bool { return !p.visible })
	r.h.Show("hud")
	r.until("the prompt from the command line", func() bool { return p.visible })
	if !r.typed("\r", false) {
		t.Error("Return was refused")
	}
	r.until("the request", func() bool { return len(r.ctl.requests()) == 1 })
	if got := r.ctl.requests(); !slices.Equal(got, []string{"envie a declaração"}) {
		t.Errorf("sent %q", got)
	}
	r.main(func() {
		if p.visible || p.text != "" || len(r.m.prompts) != 1 {
			t.Errorf("after sending: visible %t, text %q, %d prompts", p.visible, p.text, len(r.m.prompts))
		}
	})
	if err := r.stop(); err != nil {
		t.Error(err)
	}
	if !p.closed || len(r.m.keys) != 0 {
		t.Errorf("after the end: prompt freed %t, %d shortcuts held", p.closed, len(r.m.keys))
	}
}

func TestMacPromptIsTheUsers(t *testing.T) {
	r := newMacRig(t)
	r.press(testShortcut, true)
	r.idle()
	if len(r.m.prompts) != 0 {
		t.Fatal("fazai's own keys opened the prompt")
	}
	p := r.openPrompt()
	if r.typed("rm -rf", true) || r.typed("\r", true) {
		t.Error("fazai typed into its own prompt")
	}
	before := r.m.uptime()
	r.main(func() {
		if p.ev.Allow(cocoa.Input{At: before + 1000, Secondary: true}) {
			t.Error("a secondary click may open a menu")
		}
	})
	for _, name := range []string{"capture", "pointer"} {
		guard := r.h.Overlay().HideForCapture
		if name == "pointer" {
			guard = r.h.Overlay().PassThrough
		}
		err := guard(context.Background(), func() error {
			r.main(func() {
				if p.visible || p.key {
					t.Errorf("%s: the prompt stayed", name)
				}
				if p.ev.Allow(cocoa.Input{At: r.m.uptime()}) {
					t.Errorf("%s: the prompt takes input", name)
				}
			})
			r.press(testShortcut, false)
			return nil
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r.until("the prompt back", func() bool { return p.visible && p.key == (name == "capture") })
	}
	r.main(func() {
		if p.ev.Allow(cocoa.Input{At: before}) {
			t.Error("a key from before the guards got in")
		}
	})
	// A pointer guard left the keyboard with the app in front; the shortcut brings it back.
	r.press(testShortcut, false)
	r.until("the keyboard back", func() bool { return p.visible && p.key })
	if !r.typed("oi", false) || p.text != "oi" {
		t.Error("the user can't type after the guards")
	}
	r.main(func() { p.keeps = true })
	err := r.h.Overlay().PassThrough(context.Background(), func() error { t.Error("clicked"); return nil })
	if err == nil {
		t.Error("a guard ran with the keyboard still in the prompt")
	}
	r.main(func() { p.keeps = false })
}

func TestMacPromptLivesBetweenTurns(t *testing.T) {
	r := newMacRig(t)
	p := r.openPrompt()
	r.typed("draft", false)
	r.ctl.state(core.StateThinking)
	r.until("the prompt gone with a turn", func() bool { return !p.visible })
	r.press(testShortcut, false)
	r.h.Show("hud")
	r.idle()
	r.main(func() {
		if p.visible {
			t.Error("the prompt opened during a turn")
		}
	})
	r.ctl.state(core.StateDone)
	r.press(testShortcut, false)
	r.until("the prompt after the turn", func() bool { return p.visible })
	if p.text != "draft" {
		t.Errorf("the draft became %q", p.text)
	}
	// A turn the HUD has not heard of yet: the request would be lost, so it stays a draft.
	r.ctl.set(func(s *core.Status) { s.State = core.StateListening })
	r.typed("\r", false)
	r.until("the prompt closed", func() bool { return !p.visible })
	if got := r.ctl.requests(); len(got) != 0 || p.text != "draft" {
		t.Errorf("sent %q, draft %q", got, p.text)
	}
	r.ctl.state(core.StateIdle)
	r.openMenu()
	r.main(func() { r.m.status.choose(tray.TypeRequest, false) })
	r.until("the prompt from the menu", func() bool { return p.visible })
	r.main(func() { r.m.h.Screens() })
	r.until("the prompt closed as the displays changed", func() bool { return !p.visible })
}

func TestMacShortcutOptions(t *testing.T) {
	keys := func(o Options, m *fakeMac) []cocoa.Key {
		r := startMacRig(t, m, newHUD(m, o), newMacCtl())
		r.idle()
		var out []cocoa.Key
		r.main(func() {
			for k := range m.keys {
				out = append(out, k)
			}
		})
		return out
	}
	if got := keys(Options{}, newFakeMac()); !slices.Equal(got, []cocoa.Key{testShortcut}) {
		t.Errorf("default: %v", got)
	}
	if got := keys(Options{Shortcut: "Cmd+Shift+F5"}, newFakeMac()); !slices.Equal(got, []cocoa.Key{{Code: 0x60, Mods: cocoa.ModCommand | cocoa.ModShift}}) {
		t.Errorf("chosen: %v", got)
	}
	m := newFakeMac()
	m.systems = true // only worth a warning
	m.taken = map[cocoa.Key]error{testShortcut: errors.New("another app has this shortcut")}
	for name, got := range map[string][]cocoa.Key{
		"off": keys(Options{Shortcut: NoShortcut}, newFakeMac()), "invalid": keys(Options{Shortcut: "space"}, newFakeMac()), "taken": keys(Options{}, m),
	} {
		if len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestParseShortcut(t *testing.T) {
	for in, want := range map[string]cocoa.Key{
		"ctrl+alt+space":         testShortcut,
		" Control + Option+A":    {Code: 0, Mods: cocoa.ModControl | cocoa.ModOption},
		"super+shift+pagedown":   {Code: 0x79, Mods: cocoa.ModCommand | cocoa.ModShift},
		"command+option+shift+9": {Code: 0x19, Mods: cocoa.ModCommand | cocoa.ModOption | cocoa.ModShift},
	} {
		if got, err := parseShortcut(in); err != nil || got != want {
			t.Errorf("%q: %+v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "a", "f5", "shift+a", "ctrl", "ctrl+", "ctrl+ctrl+a", "ctrl+option+alt+a", "hyper+a", "ctrl+é", "ctrl+a+b", "ctrl+esc"} {
		if got, err := parseShortcut(in); err == nil {
			t.Errorf("%q was read as %+v", in, got)
		}
	}
	seen := map[uint32]string{}
	for name, code := range macKeys {
		if old := seen[code]; old != "" {
			t.Errorf("%q and %q share code %#x", name, old, code)
		}
		seen[code] = name
	}
}

// A decision of several pages holds the paging shortcuts while it is on screen, and gives them
// back for a guard: the agent must be able to press the same keys in an app.
func TestMacPagingShortcuts(t *testing.T) {
	r := newMacRig(t)
	st := loopWaiting("q1", time.Time{})
	st.Pending.Detail = strings.Repeat("echo uma linha comprida do comando; ", 200)
	r.ctl.set(func(s *core.Status) { s.State, s.Pending = st.State, st.Pending })
	r.ctl.events <- core.Event{Kind: core.EvState, State: core.StateWaiting}
	r.ctl.events <- loopApprovalEvent(st)
	// The page shown, once the window server confirmed it: only then does it turn.
	page := func() int {
		if f := r.h.loop.frame; f != nil && f == r.h.loop.pages.confirmed {
			return f.Page
		}
		return 0
	}
	r.until("the first page with its shortcuts", func() bool { return page() == 1 && r.m.keys[macPageKeys[pageKeyNext]] != nil })
	r.press(macPageKeys[pageKeyNext], true)
	r.idle()
	r.main(func() {
		if page() != 1 {
			t.Error("fazai turned a page itself")
		}
	})
	r.press(macPageKeys[pageKeyNext], false)
	r.until("the second page", func() bool { return page() == 2 })
	err := r.h.Overlay().PassThrough(context.Background(), func() error {
		if r.press(macPageKeys[pageKeyNext], false) || r.press(macPageKeys[pageKeyPrevious], false) {
			t.Error("the paging shortcuts are held during a guard")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.until("the shortcuts back", func() bool { return r.m.keys[macPageKeys[pageKeyPrevious]] != nil })
	r.press(macPageKeys[pageKeyPrevious], false)
	r.until("the first page again", func() bool { return page() == 1 })
	if len(r.ctl.answered()) != 0 {
		t.Error("paging answered the question")
	}
}
