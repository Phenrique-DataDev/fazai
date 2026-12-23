//go:build linux

package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/conversations"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/settings"
	"github.com/nathabonfim59/fazai/internal/ui/setup"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
	"github.com/nathabonfim59/fazai/internal/ui/window"
)

// Interaction proof for the main window and its three pages with real input: keys and
// pointer reach GTK through the compositor (a virtual keyboard and pointer on the private
// headless sway of internal/ui/testdata/live-outputs.sh, mode interaction), so focus moves,
// :focus-visible and the rings it draws are GTK's own, not a GrabFocus or an emitted
// signal. Each finding is its own step: a failed step is reported under its name and the
// next step still runs, starting from a state it sets up itself.
//
// Steps run on the test's locked OS thread, which is the GTK thread; t.Run is not used
// because its callbacks run on other goroutines. Input, captures, PNG writes and swaymsg
// run on goroutines with bounded contexts while the main loop turns.
//
// Safety: uitest.RequireLiveOutputs proves the private session before GTK starts. Input is
// warmed (one inert Shift and a pointer motion to a spot no window covers) before any
// window exists, on the one connection every later action reuses. Before every key, click
// or drag, armed proves the session again and that sway's focused window is this process's
// window and GTK holds it active; a pointer action also lands inside that window. A guard
// failure stops the whole test: no further input is sent.

const (
	ixAppID   = "dev.fazai.InteractionLiveTest"
	ixBudget  = 10 * time.Second       // one wait on the main loop
	ixOff     = 8 * time.Second        // one off-thread input, capture, write or swaymsg
	ixKeyWait = 3 * time.Second        // a key's effect on focus or state
	ixQuiet   = 150 * time.Millisecond // a key that should change nothing has had its chance
	ixCapWait = 8 * ixQuiet            // a ring proof: well inside GTK's focus-visible time
	ixRingTol = 8                      // software renderer rounding on a solid 2px ring
	ixMaxPNGs = 5                      // bounded export: two key proofs plus failures
	ixMaxPNGb = 700_000                // and at most this many PNG bytes in all
	ixKeepB   = 200_000                // kept, with one PNG, for the G7 bindings label
	ixRecent  = 20                     // focus changes kept for a failure
	ixCands   = 30                     // focus candidates listed for a stalled Tab
	ixMaxTabs = 30                     // a Tab walk that never leaves a page is a trap
	ixScale   = 2                      // ring geometry below is in device pixels at 2x
)

// ixConvs are the canned conversations, newest first: three rows so the arrows have
// somewhere to go in both directions.
var ixConvs = []struct{ id, title string }{
	{"ix-a", "Book a table for two on Friday"},
	{"ix-b", "Rename the screenshots folder"},
	{"ix-c", "Find the train times to Porto"},
}

// ixCtl is the scripted controller with a fixed history whose deletes are refused, so a
// delete leaves the row and raises the inline notice with its Dismiss button. listErr, set
// only by the Try again step, makes the history unreadable; the page reads it off-thread.
type ixCtl struct {
	*fake.Controller
	now     time.Time
	listErr atomic.Bool
}

const (
	ixDeleteRefused = "history: read-only file system"
	ixListRefused   = "history: permission denied"
)

func (c *ixCtl) Conversations() ([]core.ConversationInfo, error) {
	if c.listErr.Load() {
		return nil, errors.New(ixListRefused)
	}
	out := make([]core.ConversationInfo, len(ixConvs))
	for i, cv := range ixConvs {
		at := c.now.Add(-time.Duration(i) * time.Hour)
		out[i] = core.ConversationInfo{ID: cv.id, Title: cv.title, Started: at, Updated: at, Turns: 1}
	}
	return out, nil
}

func (c *ixCtl) LoadConversation(id string) (core.Conversation, error) {
	for i, cv := range ixConvs {
		if cv.id != id {
			continue
		}
		at := c.now.Add(-time.Duration(i) * time.Hour)
		return core.Conversation{ID: cv.id, Title: cv.title, Started: at, Updated: at, Messages: []core.Message{
			{Role: core.RoleUser, Text: cv.title, At: at},
			{Role: core.RoleAssistant, Text: "Done.", At: at},
		}}, nil
	}
	return core.Conversation{}, errors.New("ix: no such conversation")
}

func (c *ixCtl) DeleteConversation(string) error { return errors.New(ixDeleteRefused) }

// ixStepFailed unwinds a failed step to its runner; nothing else panics with it.
type ixStepFailed struct{}

// ix drives the real window with the real pages on the private sway.
type ix struct {
	t       *testing.T
	env     uitest.OutputEnv
	out     desktop.Output
	display *gdk.Display
	in      *wayland.Input
	park    desktop.Point // where the pointer rests: on the focused output, under no window

	win  *window.Window
	gwin *gtk.Window
	conv *conversations.Page
	set  *settings.Page
	stp  *setup.Page

	mu     sync.Mutex
	closed bool // the pages' post gate

	ctl *ixCtl

	step  string
	pngs  int
	pngsB int

	// keepFor names the frame the last PNG slot and ixKeepB bytes are kept for, until it is
	// written; priority marks that frame while it is captured.
	keepFor  string
	priority bool

	// What GTK did since the last chord was sent (lastKey), in order: every key press and
	// release the window saw in its capture phase (keyval, keycode, state), every focus
	// change and every focus-visible change, each with ms since the chord. recent keeps the
	// last ixRecent focus changes across chords, so a grab after an earlier key shows too.
	trace     []string
	recent    []string
	lastKey   time.Time
	lastFocus string

	// Tab and ISO_Left_Tab presses and releases GTK saw, ever.
	tabPress, tabRelease int
}

// TestLiveInteraction proves keyboard and focus behavior of the window and its pages with
// real input. Run on Boat only:
//
//	scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-outputs.sh interaction
func TestLiveInteraction(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	out := env.Layout[env.Focus]
	if out.Scale != ixScale {
		t.Fatalf("focused output %s is @%v, the ring probes are written for @%d", env.Focus, out.Scale, ixScale)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	x := &ix{
		t: t, env: env, out: out, display: gdk.DisplayGetDefault(), in: wayland.NewInput(),
		// The window maps centered with screenMargin around it; the corner is never under it.
		park: desktop.Point{X: out.Logical.X + 4, Y: out.Logical.Y + 4},
	}
	gs := coreglib.BaseObject(gtk.SettingsGetForDisplay(x.display))
	gs.SetObjectProperty("gtk-theme-name", "Adwaita")
	// A blinking caret or a press animation never gives two identical frames.
	gs.SetObjectProperty("gtk-cursor-blink", false)
	gs.SetObjectProperty("gtk-enable-animations", false)
	x.warm()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// Never leave a key or button held in the session.
		if err := x.in.ReleaseAll(ctx); err != nil {
			t.Errorf("release the virtual keys and buttons: %v", err)
		}
	})

	app := gtk.NewApplication(ixAppID, gio.ApplicationNonUnique)
	ctx, cancel := context.WithTimeout(t.Context(), ixOff)
	defer cancel()
	if err := app.Register(ctx); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	display := x.display
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()

	ctl := &ixCtl{Controller: fake.New(), now: time.Now()}
	x.ctl = ctl
	win, err := window.New(app, coord, window.Factories{
		Conversations: func() window.Page { x.conv = conversations.New(ctl, x.post); return x.conv },
		Settings: func() window.Page {
			x.set = settings.New(ctl, x.post, func(core.Settings) {}, func() { x.win.OpenSetup() })
			return x.set
		},
		Setup: func() window.Page { x.stp = setup.New(ctl, x.post); return x.stp },
	})
	if err != nil {
		t.Fatalf("window.New: %v", err)
	}
	x.win = win
	defer win.Close()
	defer x.closeGate() // runs before Close: work posted late never touches a closed page

	events, stop := ctl.Subscribe()
	defer stop()
	go func() {
		for ev := range events {
			if windowEvent(ev.Kind) { // the host's own filter (window.go)
				x.post(func() { win.Apply(ev) })
			}
		}
	}()

	win.Present()
	x.findWindow(app)
	x.watchInput()
	x.waitOwnFocus()
	x.keepFor = "the focused bindings label (G7)"

	x.run("arrow-from-cold-shows-ring", x.arrowFromCold)
	x.run("tab-order", x.tabOrder)
	x.run("shift-tab-moves-back", x.shiftTab)
	x.run("nav-keys", x.navKeys)
	x.run("nav-select-on-press", x.navPress)
	x.run("conversations-compact-keys", x.compactKeys)
	x.run("conversations-tab-through-transcript", x.transcriptTab)
	x.run("conversations-select-on-press", x.rowPress)
	x.run("settings-discard-keeps-focus", func() { x.settingsHeaderFocus(copybook.SettingsDiscard) })
	x.run("settings-save-keeps-focus", func() { x.settingsHeaderFocus(copybook.SettingsSave) })
	x.run("settings-model-search-keyboard", x.settingsModelSearchKeyboard)
	x.run("settings-notice-dismiss-keeps-focus", x.settingsNoticeFocus)
	x.run("conversations-dismiss-keeps-focus", x.dismissFocus)
	x.run("conversations-dismiss-space-keeps-focus", x.dismissSpace)
	x.run("conversations-retry-keeps-focus", x.retryFocus)
	x.run("conversations-retry-space-keeps-focus", x.retrySpace)
	x.run("setup-tab-stops-show-focus", x.setupTabStops)

	if x.pngs == 0 {
		t.Error("no capture was written; live-outputs.sh needs at least one")
	}
}

// ---- steps ----

// tabOrder: Tab walks the page buttons in order and then into the page. Every stop shows
// the ring, the current page's button (selected fill) included; Up reaches that one with a
// real key. Its ring is reported without ending the step (arrow-from-cold-shows-ring is
// that finding's own step), so the Tab walk is still proven. Shift+Tab is its own step.
func (x *ix) tabOrder() {
	nav := x.openPage(window.PageConversations)
	x.grab(nav[1])
	x.key("up")
	x.waitFocus("the Conversations page button after Up", x.is(nav[0]))
	if err := x.ringErr("current page button", nav[0], true); err != nil {
		x.errorf("%v; %s", err, x.keyDiag())
	}
	x.key("tab")
	x.waitFocus("the Settings page button after Tab", x.is(nav[1]))
	x.ring("other page button", nav[1], false)
	x.key("tab")
	x.waitFocus("the Setup page button after Tab", x.is(nav[2]))
	x.key("tab")
	x.waitFocus("the first Conversations stop after Tab", x.inside(x.conv.Root()))
	x.ring("first conversations stop", x.focus(), false)
}

// shiftTab: Shift+Tab from the first page stop goes back to the last page button. The
// failure carries every press and release GTK received for the chord, so a keymap that
// sends Tab with Shift instead of ISO_Left_Tab shows as such.
func (x *ix) shiftTab() {
	nav := x.openPage(window.PageConversations)
	x.grab(nav[2])
	x.key("tab")
	x.waitFocus("the first Conversations stop after Tab", x.inside(x.conv.Root()))
	x.key("shift", "tab")
	x.waitFocus("the Setup page button after Shift+Tab", x.is(nav[2]))
	x.logf("Shift+Tab as GTK saw it: %s", x.traceSince())
}

// navKeys: arrows move focus between page buttons without changing the page; Space and
// Enter select the focused one, and focus stays on it.
func (x *ix) navKeys() {
	nav := x.openPage(window.PageConversations)
	x.grab(nav[0])
	x.key("down")
	x.waitFocus("the Settings page button after Down", x.is(nav[1]))
	x.quiet()
	if !nav[0].Active() || nav[1].Active() {
		x.fail("Down changed the page: conversations active %v, settings active %v", nav[0].Active(), nav[1].Active())
	}
	x.key("space")
	x.waitState("Settings selected by Space", func() bool { return nav[1].Active() && x.set != nil && x.shown(x.set.Root()) })
	x.requireFocus("the Settings page button after Space", nav[1])
	x.ring("settings page button selected from the keyboard", nav[1], false)
	x.key("down")
	x.waitFocus("the Setup page button after Down", x.is(nav[2]))
	x.key("return")
	x.waitState("Setup selected by Enter", func() bool { return nav[2].Active() && x.stp != nil && x.shown(x.stp.Root()) })
	x.requireFocus("the Setup page button after Enter", nav[2])
	x.key("up")
	x.waitFocus("the Settings page button after Up", x.is(nav[1]))
	if !nav[2].Active() {
		x.fail("Up changed the page")
	}
}

// navPress: a press on a page button selects it before any release. The drag releases
// away from the button, so no click ever happens: only the press can have selected.
func (x *ix) navPress() {
	nav := x.openPage(window.PageConversations)
	side := x.sidebarBox()
	sb := x.bounds(side)
	last := x.bounds(nav[2])
	empty := desktop.Point{X: sb.x + sb.w/2, Y: last.y + last.h + (sb.y+sb.h-last.y-last.h)/2}
	x.drag(x.center(nav[1]), x.at(empty))
	x.waitState("Settings selected on press", func() bool { return nav[1].Active() && x.set != nil && x.shown(x.set.Root()) })
	x.parkPointer()
}

// compactKeys: the window's width is compact for Conversations. Tab reaches the rows,
// Down moves the selection with focus, Enter opens the transcript with focus on Back,
// Escape and Space on Back return to the list with focus on the selected row.
func (x *ix) compactKeys() {
	nav := x.openPage(window.PageConversations)
	x.requireCompact()
	rows := x.rows()
	x.grab(nav[2])
	x.tabTo("a conversation row", func(f gtk.Widgetter) bool { return x.indexOf(rows, f) >= 0 }, rows[0])
	at := x.indexOf(rows, x.focus())
	if at+1 >= len(rows) {
		x.fail("Tab reached row %d of %d; the step needs one below it", at, len(rows))
	}
	next := rows[at+1]
	x.key("down")
	x.waitFocus("the next row after Down", x.is(next))
	x.waitState("the next row selected", func() bool { return next.HasCSSClass(style.ClassSelected) })
	x.ring("focused selected row", next, false)

	back := x.button(x.conv.Root(), copybook.ConversationsBack, false)
	x.key("return")
	x.waitState("the transcript open on Enter", back.Mapped)
	x.settle() // Back was just shown: let it be allocated and drawn before it is probed
	x.waitFocus("Back after Enter", x.is(back))
	x.ring("compact Back", back, true)
	x.key("escape")
	x.waitState("the list back on Escape", func() bool { return !back.Mapped() && next.Mapped() })
	x.waitFocus("the selected row after Escape", x.is(next))
	x.key("return")
	x.waitFocus("Back after Enter again", x.is(back))
	x.key("space")
	x.waitState("the list back on Space on Back", func() bool { return !back.Mapped() && next.Mapped() })
	x.waitFocus("the selected row after Back", x.is(next))
}

// transcriptTab (regression for the G3/G4 stall): Tab walks out of an open compact
// transcript, whose messages are selectable text, without stopping: every Tab moves focus,
// and within ixMaxTabs focus leaves the page. The text stays selectable.
func (x *ix) transcriptTab() {
	x.openPage(window.PageConversations)
	x.requireCompact()
	root := x.conv.Root()
	var sel *gtk.Button
	for _, r := range x.rows() {
		if r.HasCSSClass(style.ClassSelected) {
			sel = r
		}
	}
	back := x.button(root, copybook.ConversationsBack, false)
	x.grab(sel)
	x.key("return")
	x.waitState("the transcript open on Enter", back.Mapped)
	x.waitFocus("Back after Enter", x.is(back))
	x.waitState("the transcript's messages shown as selectable text", func() bool {
		for _, w := range ixWidgets(root) {
			if l, ok := w.(*gtk.Label); ok && l.Mapped() && l.Selectable() && l.Label() == "Done." {
				return true
			}
		}
		return false
	})
	x.settle()
	x.tabTo("out of the open transcript", func(f gtk.Widgetter) bool { return f != nil && !x.within(f, root) }, nil)
}

// rowPress: a press on a row selects it before any release; with no click the compact
// transcript stays closed.
func (x *ix) rowPress() {
	x.openPage(window.PageConversations)
	x.requireCompact()
	rows := x.rows()
	target := rows[len(rows)-1]
	if target.HasCSSClass(style.ClassSelected) {
		x.fail("the last row is already selected; the press would prove nothing")
	}
	head := x.headline(x.conv.Root())
	x.drag(x.center(target), x.center(head))
	x.waitState("the last row selected on press", func() bool { return target.HasCSSClass(style.ClassSelected) })
	x.quiet()
	if back := x.button(x.conv.Root(), copybook.ConversationsBack, false); back.Mapped() {
		x.fail("a press without a click opened the transcript")
	}
	x.parkPointer()
}

// settingsHeaderFocus (finding G1): a valid language edit typed with real keys turns
// Discard and Save on; Tab from the Settings page button reaches the header button (the
// first page stops once enabled), Space uses it, which turns both off. Focus must stay in
// the page, and the next Tab must not leave it for the sidebar or the window controls. The
// finding is only asserted once the button was reached and used from the keyboard. The
// first entry is the model search now, and searching is not a draft edit, so the language
// field carries this proof.
func (x *ix) settingsHeaderFocus(which copybook.Key) {
	nav := x.openPage(window.PageSettings)
	root := x.set.Root()
	discard := x.button(root, copybook.SettingsDiscard, true)
	save := x.button(root, copybook.SettingsSave, true)
	if save.Sensitive() { // a draft left by an earlier step; not under test
		if !discard.Activate() {
			x.fail("reset: Discard did not activate")
		}
		x.waitState("reset: a clean form", func() bool { return !save.Sensitive() })
	}
	x.waitState("the form hydrated", func() bool {
		e := x.entryByPlaceholder(root, copybook.SettingsLanguagePlaceholder)
		return e != nil && e.IsSensitive()
	})
	entry := x.entryByPlaceholder(root, copybook.SettingsLanguagePlaceholder)
	x.grab(nav[1])
	x.tabTo("the language field", x.inside(entry), entry)
	x.typeKeys("en")
	x.waitState("Save and Discard on after an edit", func() bool { return save.Sensitive() && discard.Sensitive() })
	target := save
	if which == copybook.SettingsDiscard {
		target = discard
	}
	x.grab(nav[1])
	x.tabTo(copybook.Text(which), x.is(target), target)
	x.ring(copybook.Text(which), target, false)
	x.key("space")
	x.waitState(copybook.Text(which)+" done", func() bool { return !save.Sensitive() && !discard.Sensitive() })
	x.quiet()
	x.requireStaysIn(root, "after "+copybook.Text(which)+" turned itself off")
}

// settingsModelSearchKeyboard: the fake Claude catalog answers through the ordinary event
// route with sonnet as a returned non-default model. Typing the search filters it without
// dirtying the draft and keeps focus in the search; Tab and Space select the row by keyboard,
// which turns Save and Discard on without moving focus. Discard is then reached and used from
// the keyboard, and the G1 focus proof still holds after it turns itself off.
func (x *ix) settingsModelSearchKeyboard() {
	nav := x.openPage(window.PageSettings)
	root := x.set.Root()
	discard := x.button(root, copybook.SettingsDiscard, true)
	save := x.button(root, copybook.SettingsSave, true)
	if save.Sensitive() { // a draft left by an earlier step; not under test
		if !discard.Activate() {
			x.fail("reset: Discard did not activate")
		}
		x.waitState("reset: a clean form", func() bool { return !save.Sensitive() })
	}
	x.waitState("the form hydrated", func() bool {
		e := x.entryByPlaceholder(root, copybook.SettingsModelSearch)
		return e != nil && e.IsSensitive()
	})
	search := x.entryByPlaceholder(root, copybook.SettingsModelSearch)
	x.waitState("sonnet returned through the model event route", func() bool {
		return x.modelRow(root, "sonnet") != nil
	})
	x.grab(nav[1])
	x.tabTo("the model search field", x.inside(search), search)
	x.typeKeys("sonnet")
	x.waitState("the model search filtered", func() bool {
		return search.Text() == "sonnet" && x.modelRow(root, "sonnet") != nil && x.modelRow(root, "haiku") == nil
	})
	x.quiet()
	if f := x.focus(); !x.within(f, search) {
		x.fail("the search field after filtering: focus is on %s; %s", x.describe(f), x.keyDiag())
	}
	if save.Sensitive() || discard.Sensitive() {
		x.fail("searching dirtied the draft: Save sensitive %v, Discard sensitive %v", save.Sensitive(), discard.Sensitive())
	}
	row := x.modelRow(root, "sonnet")
	if row == nil || !row.Mapped() {
		x.fail("the filtered sonnet row is not shown")
	}
	x.tabTo("the sonnet model row", x.is(row), row)
	x.key("space")
	x.waitState("sonnet selected from the keyboard", func() bool {
		return row.Active() && row.HasCSSClass(style.ClassSelected) && save.Sensitive() && discard.Sensitive()
	})
	x.quiet()
	x.requireFocus("the sonnet row after selecting it", row)
	x.grab(nav[1])
	x.tabTo(copybook.Text(copybook.SettingsDiscard), x.is(discard), discard)
	x.key("space")
	x.waitState("the model draft discarded", func() bool {
		current := x.modelRow(root, "sonnet")
		return !save.Sensitive() && !discard.Sensitive() && current != nil && !current.Active() && !current.HasCSSClass(style.ClassSelected)
	})
	x.quiet()
	x.requireStaysIn(root, "after Discard reverted the model choice")
}

// dismissFocus (finding G3): a refused delete raises the inline notice; Space on Dismiss
// hides it. Focus must stay in the page, and the next Tab must stay in it.
func (x *ix) dismissFocus() {
	nav := x.openPage(window.PageConversations)
	root := x.conv.Root()
	rows := x.rows()
	x.grab(nav[2])
	x.tabTo("a conversation row", func(f gtk.Widgetter) bool { return x.indexOf(rows, f) >= 0 }, rows[0])
	x.key("delete")
	cancel := x.button(root, copybook.ConversationsCancel, false)
	x.waitFocus("Cancel after Delete", x.is(cancel))
	confirm := x.confirmDelete(root)
	x.key("tab")
	x.waitFocus("the confirming Delete after Tab", x.is(confirm))
	x.key("space")
	dismiss := x.button(root, copybook.ConversationsDismiss, false)
	x.waitState("the refusal notice", dismiss.Mapped)
	x.settle() // the notice arrived from a worker: let it be allocated before Tab looks for it
	x.tabTo("Dismiss", x.is(dismiss), dismiss)
	x.ring("notice Dismiss", dismiss, false)
	x.key("space")
	x.waitState("the notice gone", func() bool { return !dismiss.Mapped() })
	x.quiet()
	x.requireStaysIn(root, "after Dismiss hid itself")
}

// arrowFromCold: with GTK's focus-visible off (set off and read back, so the start is
// known), one real arrow key that moves focus between page buttons must show the ring on
// the button it reached. A user who starts with the arrows sees where they are.
func (x *ix) arrowFromCold() {
	nav := x.openPage(window.PageConversations)
	x.grab(nav[1])
	x.gwin.SetFocusVisible(false)
	x.quiet()
	if x.gwin.FocusVisible() || gtk.BaseWidget(nav[1]).StateFlags().Has(gtk.StateFlagFocusVisible) {
		x.fail("could not start cold: focus-visible window %v, Settings page button %v", x.gwin.FocusVisible(),
			gtk.BaseWidget(nav[1]).StateFlags().Has(gtk.StateFlagFocusVisible))
	}
	x.key("up")
	x.waitFocus("the Conversations page button after Up", x.is(nav[0]))
	if err := x.ringErr("page button reached by an arrow from cold", nav[0], false); err != nil {
		x.fail("%v; %s", err, x.keyDiag())
	}
}

// settingsNoticeFocus (finding G2): a notice shows its strip with Dismiss above the form;
// Tab from the Settings page button reaches it, Space hides the strip. Focus must stay in
// the page, and the next Tab must not leave it for the sidebar or the window controls.
func (x *ix) settingsNoticeFocus() {
	nav := x.openPage(window.PageSettings)
	root := x.set.Root()
	x.waitState("the form hydrated", func() bool { e := x.firstEntry(root); return e != nil && e.IsSensitive() })
	dismiss := x.button(root, copybook.SettingsDismiss, false)
	x.win.Apply(core.Event{Kind: core.EvNotice, Text: "Hex stopped; dictation is off until it is back."})
	x.waitState("the settings notice", dismiss.Mapped)
	x.settle()
	x.grab(nav[1])
	x.tabTo("the notice Dismiss", x.is(dismiss), dismiss)
	x.ring("settings notice Dismiss", dismiss, false)
	x.key("space")
	x.waitState("the settings notice gone", func() bool { return !dismiss.Mapped() })
	x.quiet()
	x.requireStaysIn(root, "after Dismiss hid the settings notice")
}

// retryFocus (finding G4): the history fails to load, so the list shows Try again; Tab
// reaches it, and with the store readable again Space reloads the rows, which hides Try
// again. Focus must stay in the page, and the next Tab must stay in it. The failure is
// armed only here; resetAll disarms it whatever happens.
func (x *ix) retryFocus() {
	nav := x.openPageSel(window.PageConversations, false)
	root := x.conv.Root()
	retry := x.button(root, copybook.ConversationsRetry, false)
	x.ctl.listErr.Store(true)
	x.conv.Open()
	x.waitState("the list failure with Try again", func() bool { return retry.Mapped() && len(x.mappedRows()) == 0 })
	x.settle()
	x.grab(nav[2])
	x.tabTo("Try again", x.is(retry), retry)
	x.ring("list Try again", retry, false)
	x.ctl.listErr.Store(false)
	x.key("space")
	x.waitState("the rows back and Try again gone", func() bool {
		return !retry.Mapped() && len(x.mappedRows()) == len(ixConvs)
	})
	x.quiet()
	x.requireStaysIn(root, "after Try again hid itself")
}

// dismissSpace (finding G3, apart from the Tab path): the refusal notice is raised the same
// way, Dismiss gets focus directly (a starting point, not under test), and a real Space
// hides the notice. Focus must stay in the page, and the next Tab must stay in it.
func (x *ix) dismissSpace() {
	x.openPage(window.PageConversations)
	root := x.conv.Root()
	rows := x.rows()
	x.grab(rows[0])
	x.key("delete")
	cancel := x.button(root, copybook.ConversationsCancel, false)
	x.waitFocus("Cancel after Delete", x.is(cancel))
	confirm := x.confirmDelete(root)
	x.grab(confirm)
	x.key("space")
	dismiss := x.button(root, copybook.ConversationsDismiss, false)
	x.waitState("the refusal notice", dismiss.Mapped)
	x.settle()
	x.grab(dismiss)
	x.key("space")
	x.waitState("the notice gone", func() bool { return !dismiss.Mapped() })
	x.quiet()
	x.requireStaysIn(root, "after Dismiss (focused directly) hid itself")
}

// retrySpace (finding G4, apart from the Tab path): the list fails the same way, Try again
// gets focus directly, and with the store readable again a real Space reloads the rows.
// Focus must stay in the page, and the next Tab must stay in it.
func (x *ix) retrySpace() {
	x.openPageSel(window.PageConversations, false)
	root := x.conv.Root()
	retry := x.button(root, copybook.ConversationsRetry, false)
	x.ctl.listErr.Store(true)
	x.conv.Open()
	x.waitState("the list failure with Try again", func() bool { return retry.Mapped() && len(x.mappedRows()) == 0 })
	x.settle()
	x.grab(retry)
	x.ctl.listErr.Store(false)
	x.key("space")
	x.waitState("the rows back and Try again gone", func() bool {
		return !retry.Mapped() && len(x.mappedRows()) == len(ixConvs)
	})
	x.quiet()
	x.requireStaysIn(root, "after Try again (focused directly) hid itself")
}

// resetAll runs after every step, whatever its outcome: it disarms the list failure and
// takes back what a step may leave shown (a settings draft or notice, a delete question, a
// compact transcript, a Conversations notice). It never ends a step; a reset that does not
// take is reported as an error of its own.
func (x *ix) resetAll() {
	x.t.Helper()
	bad := func(what string) { x.errorf("reset after the step: %s did not take", what) }
	if x.ctl.listErr.Swap(false) && x.conv != nil {
		x.conv.Open()
		if !x.until(ixKeyWait, func() bool { return x.rowCount() == len(ixConvs) }) {
			bad("reloading the history")
		}
	}
	if x.set != nil {
		root := x.set.Root()
		if save, discard := x.findButton(root, copybook.SettingsSave), x.findButton(root, copybook.SettingsDiscard); save != nil && discard != nil && save.Sensitive() {
			if !discard.Activate() || !x.until(ixKeyWait, func() bool { return !save.Sensitive() }) {
				bad("discarding the settings draft")
			}
		}
		if d := x.findButton(root, copybook.SettingsDismiss); d != nil && d.IsVisible() {
			if !d.Activate() || !x.until(ixKeyWait, func() bool { return !d.IsVisible() }) {
				bad("dismissing the settings notice")
			}
		}
		// The model search is filter state, not a draft. Clear it directly after a step so
		// one failure cannot narrow the rows another step sees.
		if search := x.entryByPlaceholder(root, copybook.SettingsModelSearch); search != nil && search.Text() != "" {
			search.SetText("")
		}
	}
	if x.conv != nil {
		root := x.conv.Root()
		for _, k := range []copybook.Key{copybook.ConversationsCancel, copybook.ConversationsBack, copybook.ConversationsDismiss} {
			b := x.findButton(root, k)
			if b == nil || !b.IsVisible() {
				continue
			}
			if !b.Activate() || !x.until(ixKeyWait, func() bool { return !b.IsVisible() }) {
				bad(copybook.Text(k))
			}
		}
	}
}

// rowCount is the number of conversation rows built, shown or not.
func (x *ix) rowCount() int {
	n := 0
	for _, w := range ixWidgets(x.conv.Root()) {
		if b, ok := w.(*gtk.Button); ok && b.HasCSSClass(style.ClassRow) {
			n++
		}
	}
	return n
}

// setupTabStops (finding G7): every Tab stop in Setup shows the keyboard ring.
// The walk must pass Check again and Copy bindings, so it can never pass on an empty page.
func (x *ix) setupTabStops() {
	nav := x.openPage(window.PageSetup)
	root := x.stp.Root()
	required := []*gtk.Button{
		x.button(root, copybook.SetupRecheck, true),
		x.button(root, copybook.SetupBindsCopy, true),
	}
	seen := make([]bool, len(required))
	x.grab(nav[2])
	var stops []string
	bad, labels, labelShown := 0, 0, false
	for i := 0; i < ixMaxTabs; i++ {
		before := x.focus()
		x.key("tab")
		x.waitFocus("Tab to move focus", func(f gtk.Widgetter) bool { return f != nil && !x.same(f, before) })
		f := x.focus()
		if !x.within(f, root) {
			x.logf("Setup has %d Tab stops: %s; Tab then went to %s", len(stops), strings.Join(stops, ", "), x.describe(f))
			for j, b := range required {
				if !seen[j] {
					x.errorf("the Tab walk skipped %s", x.describe(b))
				}
			}
			if labels == 0 {
				x.errorf("no selectable label was a Tab stop: the G7 ring proof has nothing to prove")
			}
			if x.keepFor != "" {
				x.errorf("no frame was written for %s", x.keepFor)
			}
			if bad > 0 {
				x.fail("%d of %d Setup Tab stops show no ring (G7: give selectable text a ring, or keep it out of the Tab order)", bad, len(stops))
			}
			return
		}
		for j, b := range required {
			seen[j] = seen[j] || x.same(f, b)
		}
		stops = append(stops, x.describe(f))
		_, isLabel := f.(*gtk.Label)
		if isLabel {
			labels++
		}
		// The bindings label (the first monospace one, flush with the scroller's end) always
		// leaves its frame, in the slot kept for it; otherwise the first label that passes
		// leaves its frame as the G7 proof.
		bindings := isLabel && x.keepFor != "" && gtk.BaseWidget(f).HasCSSClass(style.ClassMono)
		x.priority = bindings
		err := x.ringErr("setup stop "+x.describe(f), f, bindings || (isLabel && !labelShown))
		x.priority = false
		if err != nil {
			bad++
			x.errorf("%v", err)
		} else if isLabel {
			labelShown = true
		}
	}
	x.fail("Tab never left Setup in %d presses: %s", ixMaxTabs, strings.Join(stops, ", "))
}

// ---- step runner ----

// run runs one step on this thread. A step that fails (fail) is reported under its name
// and unwinds here, so the next step still runs. A guard failure (t.Fatal, runtime.Goexit)
// is not recovered: it ends the test.
func (x *ix) run(name string, fn func()) {
	x.t.Helper()
	x.step = name
	x.t.Logf("STEP %s", name)
	defer func() {
		r := recover()
		if r != nil {
			if _, ok := r.(ixStepFailed); !ok {
				panic(r)
			}
		}
		x.resetAll()
		x.step = ""
	}()
	fn()
}

func (x *ix) errorf(format string, args ...any) {
	x.t.Helper()
	x.t.Errorf("[%s] %s", x.step, fmt.Sprintf(format, args...))
}

func (x *ix) logf(format string, args ...any) {
	x.t.Helper()
	x.t.Logf("[%s] %s", x.step, fmt.Sprintf(format, args...))
}

// fail reports and ends the current step.
func (x *ix) fail(format string, args ...any) {
	x.t.Helper()
	x.errorf(format, args...)
	panic(ixStepFailed{})
}

// ---- setup and guards ----

// warm creates the virtual keyboard and pointer before any window exists: one inert Shift
// tap and one motion to the park spot, on the connection every later action reuses, then
// waits until GTK's seat has both. Headless sway has no input devices of its own, so until
// then no client gets a wl_keyboard or wl_pointer.
func (x *ix) warm() {
	x.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		x.t.Fatalf("refusing to send input: %v", err)
	}
	x.offFatal("warm the virtual keyboard", func(ctx context.Context) error { return x.in.Keys(ctx, []string{"shift"}) })
	x.offFatal("warm the virtual pointer", func(ctx context.Context) error { return x.in.Move(ctx, x.park) })
	seat := x.display.DefaultSeat()
	if seat == nil {
		x.t.Fatal("the display has no seat")
	}
	x.untilFatal("the seat to have a keyboard and a pointer", func() bool {
		caps := gdk.BaseSeat(seat).Capabilities()
		return caps&gdk.SeatCapabilityKeyboard != 0 && caps&gdk.SeatCapabilityPointer != 0
	})
}

// findWindow picks the window's toplevel: the application's one window, with the title.
func (x *ix) findWindow(app *gtk.Application) {
	x.t.Helper()
	x.untilFatal("the window mapped", func() bool {
		for _, w := range app.Windows() {
			if w.Title() == copybook.Text(copybook.WindowTitle) && w.Mapped() {
				x.gwin = w
				return true
			}
		}
		return false
	})
	if n := len(app.Windows()); n != 1 {
		x.t.Fatalf("the application has %d windows, want 1", n)
	}
}

// waitOwnFocus waits until sway focuses this window and GTK holds it active.
func (x *ix) waitOwnFocus() {
	x.t.Helper()
	deadline := time.Now().Add(ixBudget)
	for {
		n := x.sway()
		if n.found && n.focused && x.gwin.IsActive() {
			return
		}
		if time.Now().After(deadline) {
			x.t.Fatalf("the window never held focus: sway %+v, GTK active %v", n, x.gwin.IsActive())
		}
		x.iterate(50 * time.Millisecond)
	}
}

// armed is the guard before every input: still the private session, sway's focused
// window is this process's window, GTK holds it active. It ends the test on failure.
func (x *ix) armed(what string) ixNode {
	x.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		x.t.Fatalf("%s: refusing to send input: %v", what, err)
	}
	n := x.sway()
	if !n.found || !n.focused || n.otherFocused != "" {
		x.t.Fatalf("%s: refusing to send input: sway does not focus this window (%+v)", what, n)
	}
	if !x.gwin.Mapped() || !x.gwin.IsActive() {
		x.t.Fatalf("%s: refusing to send input: GTK window mapped %v, active %v", what, x.gwin.Mapped(), x.gwin.IsActive())
	}
	return n
}

// key sends one chord through the virtual keyboard, after the guard.
func (x *ix) key(keys ...string) {
	x.t.Helper()
	what := "key " + strings.Join(keys, "+")
	x.armed(what)
	x.trace, x.lastKey = x.trace[:0], time.Now()
	p0, r0 := x.tabPress, x.tabRelease
	x.offFatal(what, func(ctx context.Context) error { return x.in.Keys(ctx, keys) })
	if slices.Contains(keys, "tab") {
		x.tabDelivered(what, p0, r0)
	}
}

// typeKeys types one lowercase ASCII word as individual real key chords. Input.Type is not
// used here: it may commit through the input method, while these steps prove key delivery.
func (x *ix) typeKeys(text string) {
	x.t.Helper()
	for _, r := range text {
		if r < 'a' || r > 'z' {
			x.fail("typeKeys types lowercase ASCII letters only, got %q", text)
		}
		x.key(string(r))
	}
}

// tabDelivered: GTK saw the chord's Tab pressed and released, and one frame was drawn after
// the release, before anything reads its effect or sends another key. A Tab GTK never saw
// is a lost key and ends the step as such: it is never sent again, so a lost key can't
// pass for a stall, and a stall can't hide behind a retry.
func (x *ix) tabDelivered(what string, p0, r0 int) {
	x.t.Helper()
	if !x.until(ixKeyWait, func() bool { return x.tabPress > p0 && x.tabRelease > r0 }) {
		x.fail("%s: GTK did not see Tab pressed and released within %v (a lost key, not retried); %s",
			what, ixKeyWait, x.keyDiag())
	}
	x.nextFrame(what)
}

// nextFrame waits for one frame of the window drawn after now (it asks for one, so a frame
// comes even when nothing changed).
func (x *ix) nextFrame(what string) {
	x.t.Helper()
	fc := gdk.BaseFrameClock(x.gwin.FrameClock())
	n := fc.FrameCounter()
	x.gwin.QueueDraw()
	if !x.until(ixKeyWait, func() bool { return fc.FrameCounter() > n }) {
		x.fail("%s: no frame drawn within %v", what, ixKeyWait)
	}
}

// watchInput traces, without handling anything, what GTK does with the input: key presses
// and releases in the window's capture phase, and every change of the focus widget and of
// focus-visible, the way the window property notifies them.
func (x *ix) watchInput() {
	kc := gtk.NewEventControllerKey()
	kc.SetPropagationPhase(gtk.PhaseCapture)
	isTab := func(keyval uint) bool { return keyval == gdk.KEY_Tab || keyval == gdk.KEY_ISO_Left_Tab }
	kc.ConnectKeyPressed(func(keyval, keycode uint, state gdk.ModifierType) bool {
		x.note(fmt.Sprintf("press %s(keycode %d, state %v)", gdk.KeyvalName(keyval), keycode, state))
		if isTab(keyval) {
			x.tabPress++
		}
		return false
	})
	kc.ConnectKeyReleased(func(keyval, keycode uint, state gdk.ModifierType) {
		x.note(fmt.Sprintf("release %s(keycode %d, state %v)", gdk.KeyvalName(keyval), keycode, state))
		if isTab(keyval) {
			x.tabRelease++
		}
	})
	x.gwin.AddController(kc)
	x.lastKey, x.lastFocus = time.Now(), x.describe(x.focus())
	obj := coreglib.BaseObject(x.gwin)
	obj.NotifyProperty("focus-widget", func() {
		to := x.describe(x.focus())
		e := fmt.Sprintf("focus %s -> %s", x.lastFocus, to)
		x.lastFocus = to
		x.note(e)
		x.recent = append(x.recent, fmt.Sprintf("[%s] %s", x.step, x.stamp(e)))
		if len(x.recent) > ixRecent {
			x.recent = x.recent[len(x.recent)-ixRecent:]
		}
	})
	obj.NotifyProperty("focus-visible", func() {
		x.note(fmt.Sprintf("focus-visible %v", x.gwin.FocusVisible()))
	})
}

func (x *ix) stamp(e string) string {
	return fmt.Sprintf("+%dms %s", time.Since(x.lastKey).Milliseconds(), e)
}

func (x *ix) note(e string) { x.trace = append(x.trace, x.stamp(e)) }

// traceSince is what GTK did since the last chord was sent.
func (x *ix) traceSince() string {
	if len(x.trace) == 0 {
		return "nothing"
	}
	return strings.Join(x.trace, "; ")
}

// keyDiag describes the input state for a failure: what GTK did since the last chord, how
// long ago it was sent, whether the window is active and shows focus, and the last focus
// changes.
func (x *ix) keyDiag() string {
	return fmt.Sprintf("since the last chord GTK did [%s], %v ago; window active %v, focus-visible %v; last focus changes [%s]",
		x.traceSince(), time.Since(x.lastKey).Round(time.Millisecond), x.gwin.IsActive(), x.gwin.FocusVisible(),
		strings.Join(x.recent, "; "))
}

// drag presses at from and releases at to, both inside this window, after the guard.
func (x *ix) drag(from, to desktop.Point) {
	x.t.Helper()
	n := x.armed("drag")
	for _, p := range []desktop.Point{from, to} {
		if !n.contains(p) {
			x.t.Fatalf("refusing to drag: %v is outside the window %+v", p, n)
		}
	}
	x.offFatal("drag", func(ctx context.Context) error { return x.in.Drag(ctx, from, to) })
}

// parkPointer moves the pointer back to the park spot, off the window, so no hover wash
// is left in a capture.
func (x *ix) parkPointer() {
	x.t.Helper()
	n := x.armed("park the pointer")
	if n.contains(x.park) {
		x.t.Fatalf("the park spot %v is under the window %+v", x.park, n)
	}
	x.offFatal("park the pointer", func(ctx context.Context) error { return x.in.Move(ctx, x.park) })
}

// ---- page state ----

// openPage shows id (setup, not under test) and returns the page buttons in order. A
// compact transcript or a delete question left by an earlier step is closed first.
func (x *ix) openPage(id window.PageID) [3]*gtk.ToggleButton {
	x.t.Helper()
	return x.openPageSel(id, true)
}

// openPageSel is openPage; on Conversations, selectRow says whether a step needs one row
// selected (the Try again steps don't: a failed list has no rows to select).
func (x *ix) openPageSel(id window.PageID, selectRow bool) [3]*gtk.ToggleButton {
	x.t.Helper()
	nav := x.nav()
	nav[id].SetActive(true)
	x.waitState("the page shown", func() bool {
		var root gtk.Widgetter
		switch id {
		case window.PageConversations:
			if x.conv != nil {
				root = x.conv.Root()
			}
		case window.PageSettings:
			if x.set != nil {
				root = x.set.Root()
			}
		case window.PageSetup:
			if x.stp != nil {
				root = x.stp.Root()
			}
		}
		return root != nil && x.shown(root)
	})
	if id == window.PageConversations {
		// Left over by an earlier step: a delete question, a compact transcript, a notice.
		root := x.conv.Root()
		for _, k := range []copybook.Key{copybook.ConversationsCancel, copybook.ConversationsBack, copybook.ConversationsDismiss} {
			b := x.findButton(root, k)
			if b == nil || !b.Mapped() {
				continue
			}
			if !b.Activate() {
				x.fail("reset: %q did not activate", copybook.Text(k))
			}
			x.waitState("reset: "+copybook.Text(k)+" done", func() bool { return !b.Mapped() })
		}
		selected := func() int {
			n := 0
			for _, r := range x.mappedRows() {
				if r.HasCSSClass(style.ClassSelected) {
					n++
				}
			}
			return n
		}
		x.waitState("three conversations listed", func() bool { return len(x.mappedRows()) == len(ixConvs) })
		// A reload (Try again) keeps no selection; the user picks one with a press, which
		// selects without opening the transcript. The rows are pressed where they are drawn.
		if selectRow && selected() == 0 {
			x.settle()
			rows := x.mappedRows()
			x.drag(x.center(rows[0]), x.center(x.headline(root)))
			x.parkPointer()
		}
		if selectRow {
			x.waitState("one conversation selected", func() bool { return selected() == 1 })
		} else if selected() > 1 {
			x.fail("%d conversations selected", selected())
		}
	}
	x.settle()
	return nav
}

func (x *ix) nav() [3]*gtk.ToggleButton {
	x.t.Helper()
	var out [3]*gtk.ToggleButton
	n := 0
	for _, w := range ixWidgets(x.gwin.Child()) {
		if b, ok := w.(*gtk.ToggleButton); ok && b.HasCSSClass(style.ClassNav) {
			if n < len(out) {
				out[n] = b
			}
			n++
		}
	}
	if n != len(out) {
		x.t.Fatalf("%d page buttons, want %d", n, len(out))
	}
	return out
}

func (x *ix) sidebarBox() gtk.Widgetter {
	x.t.Helper()
	for _, w := range ixWidgets(x.gwin.Child()) {
		if gtk.BaseWidget(w).HasCSSClass(style.ClassSidebar) {
			return w
		}
	}
	x.t.Fatal("no sidebar")
	return nil
}

// requireCompact proves the compact layout from what is on screen: with a conversation
// selected, the list shows while its transcript (the header Delete marks it) and Back do
// not. The split layout would show the transcript beside the list.
func (x *ix) requireCompact() {
	x.t.Helper()
	root := x.conv.Root()
	rows := x.rows()
	selected := false
	for _, r := range rows {
		selected = selected || r.HasCSSClass(style.ClassSelected)
	}
	back := x.button(root, copybook.ConversationsBack, false)
	del := x.button(root, copybook.ConversationsDelete, false) // the header one: findButton prefers it
	if !selected || back.Mapped() || del.Mapped() {
		x.fail("not the compact list: a row selected %v, Back shown %v, transcript Delete shown %v (page %d wide)",
			selected, back.Mapped(), del.Mapped(), gtk.BaseWidget(root).Width())
	}
}

func (x *ix) mappedRows() []*gtk.Button {
	var out []*gtk.Button
	for _, w := range ixWidgets(x.conv.Root()) {
		if b, ok := w.(*gtk.Button); ok && b.HasCSSClass(style.ClassRow) && b.Mapped() {
			out = append(out, b)
		}
	}
	return out
}

func (x *ix) rows() []*gtk.Button {
	x.t.Helper()
	rows := x.mappedRows()
	if len(rows) != len(ixConvs) {
		x.fail("%d conversation rows shown, want %d", len(rows), len(ixConvs))
	}
	return rows
}

func (x *ix) indexOf(rows []*gtk.Button, f gtk.Widgetter) int {
	for i, r := range rows {
		if x.same(f, r) {
			return i
		}
	}
	return -1
}

// findButton is the button under root labeled with k's text, or nil.
func (x *ix) findButton(root gtk.Widgetter, k copybook.Key) *gtk.Button {
	text := copybook.Text(k)
	for _, w := range ixWidgets(root) {
		if b, ok := w.(*gtk.Button); ok && b.Label() == text && !x.inCard(b) {
			return b
		}
	}
	for _, w := range ixWidgets(root) {
		if b, ok := w.(*gtk.Button); ok && b.Label() == text {
			return b
		}
	}
	return nil
}

// button is findButton that fails the step when there is none, or when mapped and the
// button is not on screen.
func (x *ix) button(root gtk.Widgetter, k copybook.Key, mapped bool) *gtk.Button {
	x.t.Helper()
	b := x.findButton(root, k)
	if b == nil {
		x.fail("no %q button", copybook.Text(k))
	}
	if mapped && !b.Mapped() {
		x.fail("the %q button is not shown", copybook.Text(k))
	}
	return b
}

// confirmDelete is the Delete button inside the question card (the other Delete is in the
// transcript header).
func (x *ix) confirmDelete(root gtk.Widgetter) *gtk.Button {
	x.t.Helper()
	text := copybook.Text(copybook.ConversationsDelete)
	for _, w := range ixWidgets(root) {
		if b, ok := w.(*gtk.Button); ok && b.Label() == text && x.inCard(b) && b.Mapped() {
			return b
		}
	}
	x.fail("no confirming Delete in the question card")
	return nil
}

func (x *ix) inCard(w gtk.Widgetter) bool {
	for p := gtk.BaseWidget(w).Parent(); p != nil; p = gtk.BaseWidget(p).Parent() {
		if gtk.BaseWidget(p).HasCSSClass(style.ClassCard) {
			return true
		}
	}
	return false
}

func (x *ix) headline(root gtk.Widgetter) *gtk.Label {
	x.t.Helper()
	for _, w := range ixWidgets(root) {
		if l, ok := w.(*gtk.Label); ok && l.HasCSSClass(style.ClassHeadline) && l.Mapped() {
			return l
		}
	}
	x.fail("no headline shown")
	return nil
}

func (x *ix) firstEntry(root gtk.Widgetter) *gtk.Entry {
	for _, w := range ixWidgets(root) {
		if e, ok := w.(*gtk.Entry); ok && e.Mapped() {
			return e
		}
	}
	return nil
}

// entryByPlaceholder is the shown entry whose placeholder is k's text, or nil. The
// placeholder property remains set while the entry holds text, so it identifies the field
// before and after the edit.
func (x *ix) entryByPlaceholder(root gtk.Widgetter, k copybook.Key) *gtk.Entry {
	text := copybook.Text(k)
	for _, w := range ixWidgets(root) {
		if e, ok := w.(*gtk.Entry); ok && e.Mapped() && e.PlaceholderText() == text {
			return e
		}
	}
	return nil
}

// modelRow is the shown picker row whose exact-ID meta label is id, or nil. The exact ID
// is matched because display names need not be unique; a model the agent itself marks as
// default carries a decorated meta instead, which is why this test selects non-default
// sonnet.
func (x *ix) modelRow(root gtk.Widgetter, id string) *gtk.ToggleButton {
	for _, w := range ixWidgets(root) {
		b, ok := w.(*gtk.ToggleButton)
		if !ok || !b.Mapped() || !b.HasCSSClass(style.ClassRow) {
			continue
		}
		for _, d := range ixWidgets(b) {
			if l, ok := d.(*gtk.Label); ok && l.HasCSSClass(style.ClassMono) && l.Text() == id {
				return b
			}
		}
	}
	return nil
}

// shown: w is mapped, so the page is the one on screen.
func (x *ix) shown(w gtk.Widgetter) bool { return gtk.BaseWidget(w).Mapped() }

// ---- focus ----

func (x *ix) focus() gtk.Widgetter { return x.gwin.Focus() }

func (x *ix) same(a, b gtk.Widgetter) bool {
	if a == nil || b == nil {
		return false
	}
	return coreglib.BaseObject(a).Native() == coreglib.BaseObject(b).Native()
}

func (x *ix) within(f, root gtk.Widgetter) bool {
	return f != nil && (x.same(f, root) || gtk.BaseWidget(f).IsAncestor(root))
}

func (x *ix) is(w gtk.Widgetter) func(gtk.Widgetter) bool {
	return func(f gtk.Widgetter) bool { return x.same(f, w) }
}

func (x *ix) inside(root gtk.Widgetter) func(gtk.Widgetter) bool {
	return func(f gtk.Widgetter) bool { return x.within(f, root) }
}

// grab puts focus on w programmatically: a starting point, not under test.
func (x *ix) grab(w gtk.Widgetter) {
	x.t.Helper()
	if !gtk.BaseWidget(w).GrabFocus() {
		x.fail("could not start from %s", x.describe(w))
	}
	x.waitFocus("the starting point", x.is(w))
}

// waitFocus waits until the focus satisfies ok, failing the step with where it is and what
// GTK received.
func (x *ix) waitFocus(what string, ok func(gtk.Widgetter) bool) {
	x.t.Helper()
	if !x.until(ixKeyWait, func() bool { return ok(x.focus()) }) {
		x.fail("%s: focus is on %s; %s", what, x.describe(x.focus()), x.keyDiag())
	}
}

func (x *ix) requireFocus(what string, w gtk.Widgetter) {
	x.t.Helper()
	if !x.same(x.focus(), w) {
		x.fail("%s: focus is on %s; %s", what, x.describe(x.focus()), x.keyDiag())
	}
}

func (x *ix) waitState(what string, ok func() bool) {
	x.t.Helper()
	if !x.until(ixKeyWait, ok) {
		x.fail("%s: not within %v; focus on %s; %s", what, ixKeyWait, x.describe(x.focus()), x.keyDiag())
	}
}

// tabTo presses Tab until ok holds, failing the step after ixMaxTabs with the stops seen,
// or at once when a Tab leaves focus where it was. target, when known, is described in a
// failure: whether it can take focus at all, and where it is.
func (x *ix) tabTo(what string, ok func(gtk.Widgetter) bool, target gtk.Widgetter) {
	x.t.Helper()
	var seen []string
	for i := 0; i < ixMaxTabs; i++ {
		if ok(x.focus()) {
			return
		}
		before := x.focus()
		x.key("tab")
		if !x.until(ixKeyWait, func() bool { f := x.focus(); return f != nil && !x.same(f, before) }) {
			x.fail("Tab toward %s stalled on %s after [%s]; %s; target %s; focus candidates in tree order [%s]; "+
				"selectable labels that can't take focus [%s]", what, x.describe(x.focus()), strings.Join(seen, " > "),
				x.keyDiag(), x.widgetDiag(target), x.candidates(), x.traps())
		}
		seen = append(seen, x.describe(x.focus()))
	}
	x.fail("Tab never reached %s in %d presses: %s; target %s", what, ixMaxTabs, strings.Join(seen, " > "), x.widgetDiag(target))
}

// candidates lists, in tree order, the window's widgets that could take focus now (mapped,
// sensitive, focusable, can-focus) with their boxes, at most ixCands of them.
func (x *ix) candidates() string {
	var out []string
	root := x.gwin.Child()
	for _, w := range ixWidgets(root) {
		b := gtk.BaseWidget(w)
		if !b.Mapped() || !b.IsSensitive() || !b.Focusable() || !b.CanFocus() {
			continue
		}
		if len(out) == ixCands {
			out = append(out, "…")
			break
		}
		box := "no bounds"
		if r, ok := b.ComputeBounds(root); ok {
			box = fmt.Sprintf("%.0f,%.0f %.0fx%.0f", r.X(), r.Y(), r.Width(), r.Height())
		}
		out = append(out, x.describe(w)+" at "+box)
	}
	return strings.Join(out, ", ")
}

// traps lists the shown selectable labels that are not focusable, with their boxes, at most
// ixCands. GTK's label focus handler claims Tab for a selectable label even when it can't
// grab focus, so such a label ahead of a control stops Tab short of it.
func (x *ix) traps() string {
	var out []string
	root := x.gwin.Child()
	for _, w := range ixWidgets(root) {
		l, ok := w.(*gtk.Label)
		if !ok || !l.Mapped() || !l.Selectable() || l.Focusable() {
			continue
		}
		if len(out) == ixCands {
			out = append(out, "…")
			break
		}
		box := "no bounds"
		if r, ok := l.ComputeBounds(root); ok {
			box = fmt.Sprintf("%.0f,%.0f %.0fx%.0f", r.X(), r.Y(), r.Width(), r.Height())
		}
		out = append(out, x.describe(w)+" at "+box)
	}
	return strings.Join(out, ", ")
}

// widgetDiag says whether w can take focus and where it is laid out.
func (x *ix) widgetDiag(w gtk.Widgetter) string {
	if w == nil {
		return "not named"
	}
	b := gtk.BaseWidget(w)
	r, ok := b.ComputeBounds(x.gwin.Child())
	box := "no bounds"
	if ok {
		box = fmt.Sprintf("%.0f,%.0f %.0fx%.0f", r.X(), r.Y(), r.Width(), r.Height())
	}
	return fmt.Sprintf("%s mapped %v visible %v sensitive %v focusable %v can-focus %v at %s",
		x.describe(w), b.Mapped(), b.Visible(), b.IsSensitive(), b.Focusable(), b.CanFocus(), box)
}

// requireStaysIn is the focus-return proof: focus is still inside root now, and one real
// Tab keeps it inside root, never in the sidebar or the window controls.
func (x *ix) requireStaysIn(root gtk.Widgetter, when string) {
	x.t.Helper()
	before := x.focus()
	if !x.within(before, root) {
		x.errorf("%s focus is not usable in the page: on %s, outside it", when, x.describe(before))
	} else if b := gtk.BaseWidget(before); !b.Mapped() || !b.IsSensitive() || !b.Focusable() || !b.CanFocus() {
		// In the page is not enough: a hidden Dismiss or a disabled row is in it too.
		x.errorf("%s focus is not usable in the page: on %s (mapped %v, sensitive %v, focusable %v, can-focus %v)",
			when, x.describe(before), b.Mapped(), b.IsSensitive(), b.Focusable(), b.CanFocus())
	}
	x.key("tab")
	if !x.until(ixKeyWait, func() bool { f := x.focus(); return f != nil && !x.same(f, before) }) {
		x.fail("%s the next Tab did not move focus from %s; %s", when, x.describe(before), x.keyDiag())
	}
	x.quiet()
	f := x.focus()
	switch {
	case x.inControls(f):
		x.fail("%s the next Tab went to the window controls (%s)", when, x.describe(f))
	case x.inSidebar(f):
		x.fail("%s the next Tab went to the sidebar (%s)", when, x.describe(f))
	case !x.within(f, root):
		x.fail("%s the next Tab left the page for %s", when, x.describe(f))
	}
}

func (x *ix) inControls(f gtk.Widgetter) bool {
	for w := f; w != nil; w = gtk.BaseWidget(w).Parent() {
		if _, ok := w.(*gtk.WindowControls); ok {
			return true
		}
	}
	return false
}

func (x *ix) inSidebar(f gtk.Widgetter) bool {
	for w := f; w != nil; w = gtk.BaseWidget(w).Parent() {
		if gtk.BaseWidget(w).HasCSSClass(style.ClassSidebar) {
			return true
		}
	}
	return false
}

// describe names a widget for a failure: type, label and classes.
func (x *ix) describe(w gtk.Widgetter) string {
	if w == nil {
		return "nothing"
	}
	var text string
	switch v := w.(type) {
	case *gtk.ToggleButton:
		text = v.Label()
	case *gtk.Button:
		text = v.Label()
	case *gtk.Label:
		text = v.Label()
	}
	if len(text) > 32 {
		text = text[:32] + "…"
	}
	return fmt.Sprintf("%T%q%v", w, text, gtk.BaseWidget(w).CSSClasses())
}

// ---- rings in pixels ----

type ixRect struct{ x, y, w, h float64 }

// bounds is w's box in the window root's coordinates, which are sway's window geometry.
func (x *ix) bounds(w gtk.Widgetter) ixRect {
	x.t.Helper()
	r, ok := gtk.BaseWidget(w).ComputeBounds(x.gwin.Child())
	if !ok {
		x.fail("no bounds for %s", x.describe(w))
	}
	return ixRect{float64(r.X()), float64(r.Y()), float64(r.Width()), float64(r.Height())}
}

// at maps a point in root coordinates to the desktop.
func (x *ix) at(p desktop.Point) desktop.Point {
	n := x.sway()
	return desktop.Point{X: float64(n.x) + p.X, Y: float64(n.y) + p.Y}
}

func (x *ix) center(w gtk.Widgetter) desktop.Point {
	b := x.bounds(w)
	return x.at(desktop.Point{X: b.x + b.w/2, Y: b.y + b.h/2})
}

// ring fails the step unless w shows the keyboard ring. A key proof (export) leaves its
// passing frame as a PNG; a failing frame is always exported, within ixMaxPNGs.
func (x *ix) ring(what string, w gtk.Widgetter, export bool) {
	x.t.Helper()
	if err := x.ringErr(what, w, export); err != nil {
		x.fail("%v", err)
	}
}

// ringErr proves the focus ring of the focused widget w in a settled full-size capture.
// GTK must mark w focus-visible (it does only after real keyboard input, and hides it again
// a few seconds later, so every frame rechecks it and reports how long after the key it
// was taken). The window stylesheet draws a 2px @fazai_window_focus outline: inset (offset
// -2) on buttons, page buttons, entries (whose focus sits on the inner text) and selectable
// labels (inside their padding), outside (offset 2) on switches. An inset ring is probed
// in the middle of its left side; a label's and an outside ring on all four sides, since a
// scroller or a parent can clip any of them. Each fill probe, just inside (or outside) the ring, is the surface the ring
// must reach 3:1 against. The geometry is taken again for every frame, after it settled: a
// widget just shown or scrolled to is sampled where it is drawn, and only once it (with an
// outside ring and its fill probes) is whole inside the window and its scrolled views. A
// pass logs the measured rings, fills and ratios.
func (x *ix) ringErr(what string, w gtk.Widgetter, export bool) error {
	x.t.Helper()
	f := x.focus()
	if !x.same(f, w) {
		return fmt.Errorf("%s: not focused (focus on %s)", what, x.describe(f))
	}
	// GTK has ixQuiet to show focus after the key; a user sees no difference.
	if !x.until(ixQuiet, func() bool { return x.focusVisible(f) == nil }) {
		return fmt.Errorf("%s: %v", what, x.focusVisible(f))
	}
	target := w
	for p := gtk.BaseWidget(w).Parent(); p != nil; p = gtk.BaseWidget(p).Parent() {
		if e, ok := p.(*gtk.Entry); ok {
			target = e
			break
		}
	}
	// Switches carry the ring outside their box (offset 2). Selectable labels carry it
	// inset inside their padding, clear of the text and its selection, which a scroller
	// can't clip; it is checked on all four sides like an outside ring.
	_, outside := target.(*gtk.Switch)
	l, isLabel := target.(*gtk.Label)
	if isLabel && !l.Selectable() {
		return fmt.Errorf("%s: %s takes focus but is not selectable text", what, x.describe(target))
	}
	want := color.RGBA{style.HUDFocus.R, style.HUDFocus.G, style.HUDFocus.B, 255}
	var measured string
	check := func(c desktop.Capture) error {
		if err := x.focusVisible(f); err != nil {
			return err
		}
		grow := 0.0
		if outside {
			grow = 6 // the outside fill probes
		}
		b, err := x.drawnBounds(target, grow)
		if err != nil {
			return err
		}
		midX, midY := b.x+b.w/2, b.y+b.h/2
		type probe struct {
			side       string
			ring, fill desktop.Point
		}
		// Device px 2 of the 0..3 ring band at @2, and the fill just past it.
		probes := []probe{{"left", desktop.Point{X: b.x + 1, Y: midY}, desktop.Point{X: b.x + 5, Y: midY}}}
		if isLabel { // the fill is the 2px gap between the ring and the text
			probes = []probe{
				{"left", desktop.Point{X: b.x + 1, Y: midY}, desktop.Point{X: b.x + 3, Y: midY}},
				{"right", desktop.Point{X: b.x + b.w - 1, Y: midY}, desktop.Point{X: b.x + b.w - 3, Y: midY}},
				{"top", desktop.Point{X: midX, Y: b.y + 1}, desktop.Point{X: midX, Y: b.y + 3}},
				{"bottom", desktop.Point{X: midX, Y: b.y + b.h - 1}, desktop.Point{X: midX, Y: b.y + b.h - 3}},
			}
		}
		if outside {
			probes = []probe{
				{"left", desktop.Point{X: b.x - 3, Y: midY}, desktop.Point{X: b.x - 6, Y: midY}},
				{"right", desktop.Point{X: b.x + b.w + 3, Y: midY}, desktop.Point{X: b.x + b.w + 6, Y: midY}},
				{"top", desktop.Point{X: midX, Y: b.y - 3}, desktop.Point{X: midX, Y: b.y - 6}},
				{"bottom", desktop.Point{X: midX, Y: b.y + b.h + 3}, desktop.Point{X: midX, Y: b.y + b.h + 6}},
			}
		}
		n := x.sway()
		var got []string
		for _, pr := range probes {
			ringAt := desktop.Point{X: float64(n.x) + pr.ring.X, Y: float64(n.y) + pr.ring.Y}
			fillAt := desktop.Point{X: float64(n.x) + pr.fill.X, Y: float64(n.y) + pr.fill.Y}
			rp, err := uitest.CapturePixel(c, ringAt)
			if err != nil {
				return fmt.Errorf("%s side: %v", pr.side, err)
			}
			fp, err := uitest.CapturePixel(c, fillAt)
			if err != nil {
				return fmt.Errorf("%s side: %v", pr.side, err)
			}
			ring, fill := c.Image.RGBAAt(rp.X, rp.Y), c.Image.RGBAAt(fp.X, fp.Y)
			cr := uitest.ContrastRatio(color.NRGBA{ring.R, ring.G, ring.B, 255}, color.NRGBA{fill.R, fill.G, fill.B, 255})
			m := fmt.Sprintf("%s ring %v at %v, adjacent fill %v at %v, %.2f:1", pr.side, ring, ringAt, fill, fillAt, cr)
			got = append(got, m)
			if !uitest.Near(ring, want, ixRingTol) {
				return fmt.Errorf("no ring: %s; want ring %s; %v after the key", m, style.HUDFocus.Hex(),
					time.Since(x.lastKey).Round(time.Millisecond))
			}
			if cr < uitest.MinComponentContrast {
				return fmt.Errorf("ring under %.1f:1: %s; %v after the key", uitest.MinComponentContrast, m,
					time.Since(x.lastKey).Round(time.Millisecond))
			}
		}
		measured = fmt.Sprintf("%s, %v after the key", strings.Join(got, "; "), time.Since(x.lastKey).Round(time.Millisecond))
		return nil
	}
	scene, err := x.captureStable(what, check, export)
	if err != nil {
		return fmt.Errorf("%s (%s), frame %q: %v", what, x.describe(target), scene, err)
	}
	x.logf("ring ok: %s (%s): %s; frame %q", what, x.describe(target), measured, scene)
	return nil
}

// focusVisible: GTK shows f's focus as visible, on the widget and the window.
func (x *ix) focusVisible(f gtk.Widgetter) error {
	if gtk.BaseWidget(f).StateFlags().Has(gtk.StateFlagFocusVisible) && x.gwin.FocusVisible() {
		return nil
	}
	return fmt.Errorf("GTK does not show focus as visible %v after the key (widget %v, window %v)",
		time.Since(x.lastKey).Round(time.Millisecond), gtk.BaseWidget(f).StateFlags().Has(gtk.StateFlagFocusVisible),
		x.gwin.FocusVisible())
}

// drawnBounds is w's box in the window root's coordinates, as laid out now, provided the box
// grown by grow on every side (an outside ring and its fill probes) is whole inside the root
// and inside every scrolled view that holds it; otherwise what is probed is not all shown
// yet, or is clipped.
func (x *ix) drawnBounds(w gtk.Widgetter, grow float64) (ixRect, error) {
	root := x.gwin.Child()
	in := func(wd gtk.Widgetter) (ixRect, bool) {
		r, ok := gtk.BaseWidget(wd).ComputeBounds(root)
		if !ok {
			return ixRect{}, false
		}
		return ixRect{float64(r.X()), float64(r.Y()), float64(r.Width()), float64(r.Height())}, true
	}
	b, ok := in(w)
	if !ok || b.w <= 0 || b.h <= 0 {
		return b, fmt.Errorf("%s has no laid-out box yet", x.describe(w))
	}
	g := ixRect{b.x - grow, b.y - grow, b.w + 2*grow, b.h + 2*grow}
	contains := func(outer ixRect) bool {
		return g.x >= outer.x && g.y >= outer.y && g.x+g.w <= outer.x+outer.w && g.y+g.h <= outer.y+outer.h
	}
	if rb, ok := in(root); !ok || !contains(rb) {
		return b, fmt.Errorf("%s at %+v (probed %+v) is not inside the window %+v", x.describe(w), b, g, rb)
	}
	for p := gtk.BaseWidget(w).Parent(); p != nil; p = gtk.BaseWidget(p).Parent() {
		if sw, ok := p.(*gtk.ScrolledWindow); ok {
			if vb, ok := in(sw); !ok || !contains(vb) {
				return b, fmt.Errorf("%s at %+v (probed %+v) is not inside its scrolled view %+v (clipped or not scrolled to)",
					x.describe(w), b, g, vb)
			}
		}
	}
	return b, nil
}

// validCapture: the frame is of the focused output as the harness laid it out, at its
// full native size. Nothing is sampled from any other frame.
func (x *ix) validCapture(c desktop.Capture) error {
	if c.Output.Name != x.env.Focus || c.Output.Logical != x.out.Logical || c.Output.Scale != x.out.Scale {
		return fmt.Errorf("capture of %s %+v @%v, want %s %+v @%v", c.Output.Name, c.Output.Logical, c.Output.Scale,
			x.env.Focus, x.out.Logical, x.out.Scale)
	}
	return uitest.CheckFullSize(c)
}

// captureStable grabs the focused output until two identical, valid, settled frames pass
// check, within ixCapWait. Each frame is checked once. The last frame is exported when it
// failed or when export asks for the passing proof, within ixMaxPNGs; it returns the scene
// name written, or "".
func (x *ix) captureStable(what string, check func(desktop.Capture) error, export bool) (string, error) {
	x.t.Helper()
	deadline := time.Now().Add(ixCapWait)
	var prev desktop.Capture // the last valid frame that passed check
	for {
		x.settle()
		var c desktop.Capture
		x.offFatal("capture", func(ctx context.Context) error {
			var err error
			c, err = (&wayland.Screen{}).Capture(ctx, x.env.Focus)
			return err
		})
		err := x.validCapture(c)
		if err == nil {
			err = check(c) // sampled only from a valid frame, once
		}
		switch {
		case err != nil:
			prev = desktop.Capture{}
		case prev.Image == nil:
			err = errors.New("waiting for a second matching frame")
			prev = c
		default:
			n, derr := uitest.DiffPixels(prev.Image, c.Image, c.Image.Bounds(), 0)
			if derr != nil {
				err = derr
			} else if n > 0 {
				err = fmt.Errorf("%d pixels still changing", n)
			}
			prev = c
		}
		if err == nil {
			if export {
				return x.write(what, c), nil
			}
			return "", nil
		}
		if time.Now().After(deadline) {
			return x.write(what, c), err
		}
	}
}

// write exports c as ix-<n>-<step>, at most ixMaxPNGs and ixMaxPNGb bytes per run.
func (x *ix) write(what string, c desktop.Capture) string {
	x.t.Helper()
	if c.Image == nil {
		return ""
	}
	maxN, maxB := ixMaxPNGs, ixMaxPNGb
	if x.keepFor != "" && !x.priority {
		maxN, maxB = maxN-1, maxB-ixKeepB
	}
	if x.pngs >= maxN {
		x.logf("export budget spent: frame for %q not written", what)
		return ""
	}
	// The byte budget is checked on the encoded size before anything is written.
	var size int
	x.offFatal("measure the PNG for "+what, func(context.Context) error {
		var buf bytes.Buffer
		err := png.Encode(&buf, c.Image)
		size = buf.Len()
		return err
	})
	if x.pngsB+size > maxB {
		x.logf("export byte budget: frame for %q (%d bytes) not written, %d of %d used", what, size, x.pngsB, maxB)
		return ""
	}
	if x.priority {
		x.keepFor = ""
	}
	scene := fmt.Sprintf("ix-%d-%s", x.pngs, x.step)
	x.pngs++
	x.pngsB += size
	dir := x.env.Dir
	x.offFatal("write "+scene, func(context.Context) error { return uitest.WriteCapture(dir, scene, c) })
	return scene
}

// ---- main loop ----

// until turns the main loop until done or d passes; it reports whether done held.
func (x *ix) until(d time.Duration, done func() bool) bool {
	wake := coreglib.TimeoutAdd(20, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(d)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		ctx.Iteration(true)
	}
	return true
}

func (x *ix) untilFatal(what string, done func() bool) {
	x.t.Helper()
	if !x.until(ixBudget, done) {
		x.t.Fatalf("%s: not within %v", what, ixBudget)
	}
}

func (x *ix) iterate(d time.Duration) {
	end := time.Now().Add(d)
	x.until(d+time.Second, func() bool { return time.Now().After(end) })
}

// quiet gives a key that should change nothing (or a deferred idle) its chance to act.
func (x *ix) quiet() { x.iterate(ixQuiet) }

// settle waits until the window has painted twice after a redraw request.
func (x *ix) settle() {
	x.t.Helper()
	fc := gdk.BaseFrameClock(x.gwin.FrameClock())
	painted := 0
	h := fc.ConnectAfterPaint(func() {
		painted++
		if painted < 2 {
			x.gwin.QueueDraw()
		}
	})
	defer fc.HandlerDisconnect(h)
	x.gwin.QueueDraw()
	x.untilFatal("the window to paint", func() bool { return painted >= 2 })
}

// offFatal runs fn on a goroutine with a bounded context while the main loop turns. An
// error ends the test: input, captures and writes failing mean the harness is broken.
func (x *ix) offFatal(what string, fn func(ctx context.Context) error) {
	x.t.Helper()
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(x.t.Context(), ixOff)
	go func() {
		defer cancel()
		done <- fn(ctx)
	}()
	var err error
	x.untilFatal(what, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	})
	if err != nil {
		x.t.Fatalf("%s: %v", what, err)
	}
}

// post is the pages' main-loop dispatch. After closeGate it refuses work, and work queued
// before is dropped when its turn comes.
func (x *ix) post(fn func()) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.closed || fn == nil {
		return false
	}
	coreglib.IdleAdd(func() {
		x.mu.Lock()
		open := !x.closed
		x.mu.Unlock()
		if open {
			fn()
		}
	})
	return true
}

func (x *ix) closeGate() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.closed = true
}

func ixWidgets(root gtk.Widgetter) []gtk.Widgetter {
	var out []gtk.Widgetter
	for c := gtk.BaseWidget(root).FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
		out = append(out, c)
		out = append(out, ixWidgets(c)...)
	}
	return out
}

// ---- sway ----

// ixNode is this window in sway's tree: whether it is there and focused, its content box
// in layout coordinates, and any other focused view.
type ixNode struct {
	found, focused bool
	x, y, w, h     int
	otherFocused   string
}

func (n ixNode) contains(p desktop.Point) bool {
	return p.X >= float64(n.x) && p.Y >= float64(n.y) && p.X < float64(n.x+n.w) && p.Y < float64(n.y+n.h)
}

func (x *ix) sway() ixNode {
	x.t.Helper()
	var n ixNode
	sock := x.env.SwaySock
	x.offFatal("sway's tree", func(ctx context.Context) error {
		var err error
		n, err = ixQuerySway(ctx, sock)
		return err
	})
	return n
}

type ixTreeNode struct {
	Name       string       `json:"name"`
	PID        int          `json:"pid"`
	Focused    bool         `json:"focused"`
	Rect       ixRectJSON   `json:"rect"`
	WindowRect ixRectJSON   `json:"window_rect"`
	Nodes      []ixTreeNode `json:"nodes"`
	Floating   []ixTreeNode `json:"floating_nodes"`
}

type ixRectJSON struct{ X, Y, Width, Height int }

// ixQuerySway finds this process's window by pid and exact title, and notes any other
// focused view.
func ixQuerySway(ctx context.Context, sock string) (ixNode, error) {
	if sock == "" {
		return ixNode{}, errors.New("no SWAYSOCK of the private sway")
	}
	cmd := exec.CommandContext(ctx, "swaymsg", "-s", sock, "-r", "-t", "get_tree")
	cmd.Env = append(os.Environ(), "SWAYSOCK="+sock)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return ixNode{}, fmt.Errorf("swaymsg get_tree: %w: %s", err, stderr.String())
	}
	var root ixTreeNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return ixNode{}, fmt.Errorf("read sway's tree: %w", err)
	}
	pid, title := os.Getpid(), copybook.Text(copybook.WindowTitle)
	var n ixNode
	count := 0
	var walk func(t ixTreeNode)
	walk = func(t ixTreeNode) {
		if t.PID == pid && t.Name == title {
			count++
			n.found, n.focused = true, t.Focused
			n.x, n.y = t.Rect.X+t.WindowRect.X, t.Rect.Y+t.WindowRect.Y
			n.w, n.h = t.WindowRect.Width, t.WindowRect.Height
		} else if t.Focused && t.PID > 0 {
			n.otherFocused = fmt.Sprintf("pid %d %q", t.PID, t.Name)
		}
		for _, c := range t.Nodes {
			walk(c)
		}
		for _, c := range t.Floating {
			walk(c)
		}
	}
	walk(root)
	if count > 1 {
		return ixNode{}, fmt.Errorf("sway has %d windows of pid %d titled %q, want one", count, pid, title)
	}
	return n, nil
}
