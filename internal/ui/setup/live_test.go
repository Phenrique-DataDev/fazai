//go:build linux

package setup

import (
	"fmt"
	"image"
	"image/color"
	"testing"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
	"github.com/nathabonfim59/fazai/internal/ui/uitest/pagetest"
)

// liveCtl is the controller the live page sees. Every call happens on the GTK thread. The
// embedded nil interface makes any other Controller call panic: Setup must make none.
type liveCtl struct {
	core.Controller
	status   core.Status
	settings core.Settings
	statuses int
	rechecks int
	reads    int // Settings() reads
}

func (c *liveCtl) Status() core.Status { c.statuses++; return c.status }
func (c *liveCtl) Recheck()            { c.rechecks++ }
func (c *liveCtl) Settings() core.Settings {
	c.reads++
	return c.settings
}

// Long fixes, as a backend may phrase them: one unbroken path, and markup-like text that
// must show literally.
var liveFailing = core.Health{
	Hex: "Hex isn't running. Start Hex from your applications menu, then press Check again. " +
		"If it still fails, turn on the Hex API in Hex's settings.",
	Takeover: "Can't read the keyboard or mouse at /dev/input/by-path/" +
		"platform-i8042-serio-0-event-kbd-with-a-very-long-device-name-and-no-spaces. " +
		"Add yourself to the input group: sudo usermod -aG input $USER, then log in again.",
	Input:   "compositor has no virtual input (<b>zwlr_virtual_pointer_v1</b> & zwp_virtual_keyboard_v1)",
	A11y:    "accessibility bus unavailable. Install at-spi2-core so fazai can read widget names.",
	Browser: "the fazai browser extension isn't connected. Install it in your browser, then check again.",
}

// TestLiveSetup is the page's live suite: the harness's anchored regex matches the parent,
// so every chapter is a subtest — each with its own page and window on the one private
// compositor, run in order.
func TestLiveSetup(t *testing.T) {
	t.Run("Checks", testLiveChecks)
	t.Run("Agent", testLiveAgent)
	t.Run("Browser", testLiveBrowser)
	t.Run("Updates", testLiveUpdates)
}

// testLiveChecks shows the page with failing checks, at full and narrow width, rechecks to
// a healthy report, then copies the bindings: dark and light frames at 2x with pixel checks.
func testLiveChecks(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)
	ctl := &liveCtl{status: core.Status{Health: liveFailing}}
	p := New(ctl, w.Post)
	t.Cleanup(p.Close) // before the window goes: cleanups run last-in first-out

	healthy := core.Health{}
	p.Apply(core.Event{Kind: core.EvHealth, Health: &healthy})
	if ctl.statuses != 0 || p.model != nil {
		t.Fatalf("before the first Open: %d Status reads, model %v; want none", ctl.statuses, p.model)
	}
	p.Open()
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)
	w.Until("the failing checks laid out", func() bool {
		return p.rows[CheckA11y].detail.Mapped() && p.rows[CheckA11y].detail.Height() > 0
	})
	if ctl.statuses != 1 {
		t.Fatalf("first Open read Status %d times, want 1", ctl.statuses)
	}

	checkStructure(t, p)
	checkFailing(t, p)
	// The panel pagetest gives the page: the output less the sidebar, measured.
	panelW := gtk.BaseWidget(p.root.Parent()).Width()
	checkFits(t, p, panelW)
	c := w.Capture("setup-failing-dark")
	if want := int(c.Output.Logical.W) - style.SidebarW; panelW != want {
		t.Fatalf("panel is %d wide, want the output's %v less the %d sidebar", panelW, c.Output.Logical.W, style.SidebarW)
	}
	checkFailingPixels(t, p, c, style.Dark)

	// Long fixes at a narrow width: the page keeps to its allocation and wraps.
	const narrow = 360
	// GTK's measure includes the widget's own margins, so the page's natural minimum is
	// taken before the test narrows it with a margin.
	if minW, _, _, _ := p.root.Measure(gtk.OrientationHorizontal, -1); minW > narrow {
		t.Errorf("page minimum width %d exceeds the narrow %d", minW, narrow)
	}
	p.root.SetMarginEnd(panelW - narrow)
	w.Style(style.WindowCSS(true))
	w.Until("the narrow layout", func() bool { return p.root.Width() == narrow })
	checkFits(t, p, narrow)
	for id, lines := range map[CheckID]int{CheckTakeover: 4, CheckHex: 3} {
		if n := p.rows[id].detail.Layout().LineCount(); n < lines {
			t.Errorf("row %d detail at %d px wraps to %d lines, want at least %d", id, narrow, n, lines)
		}
	}
	if n := p.binds.Layout().LineCount(); n < 4 {
		t.Errorf("bindings at %d px wrap to %d lines, want at least 4", narrow, n)
	}
	// The wrapped fixes push the last rows down: scroll to the optional one.
	scrollTo(t, w, p, p.rows[CheckA11y].box)
	c = w.Capture("setup-narrow-light")
	checkNarrowPixels(t, p, c, style.Light)
	checkBlankRight(t, p, c, style.Light, panelW)
	p.root.SetMarginEnd(0)
	p.scroll.VAdjustment().SetValue(0)

	// Check again: one Recheck per activation, keyboard and pointer path alike. The
	// healthy report reaches the page as the window would route it.
	if !p.recheck.GrabFocus() {
		t.Fatal("Check again does not take keyboard focus")
	}
	// What Enter or Space does on the focused button: GTK shows the press, then emits
	// clicked from a short timeout.
	if !p.recheck.Activate() {
		t.Fatal("Check again did not activate")
	}
	w.Until("Check again activated", func() bool { return ctl.rechecks > 0 })
	w.Settle()
	if ctl.rechecks != 1 {
		t.Fatalf("one activation made %d Recheck calls, want 1", ctl.rechecks)
	}
	p.recheck.Emit("clicked") // a pointer press releases into clicked
	if ctl.rechecks != 2 {
		t.Fatalf("a second press made %d Recheck calls in all, want 2", ctl.rechecks)
	}
	if !w.Post(func() { p.Apply(core.Event{Kind: core.EvHealth, Health: &healthy}) }) {
		t.Fatal("post refused the health event")
	}
	w.Until("the healthy report", func() bool { return p.summary.Text() == copybook.Text(copybook.SetupHealthy) })
	p.Apply(core.Event{Kind: core.EvLevel, Level: 0.5})
	p.Open()
	if ctl.statuses != 1 || ctl.rechecks != 2 {
		t.Fatalf("Open and EvLevel: %d Status reads and %d Rechecks, want 1 and 2", ctl.statuses, ctl.rechecks)
	}
	checkHealthy(t, p)
	c = w.Capture("setup-healthy-light")
	checkHealthyPixels(t, p, c, style.Light)

	// Copy bindings: exact bytes on the (private) clipboard, visible and spoken feedback.
	w.Style(style.WindowCSS(false))
	scrollTo(t, w, p, p.copy)
	if _, by, _, _ := bounds(t, p.binds, p.scroll); by < 0 {
		t.Fatalf("bindings scrolled out at the top (y=%v)", by)
	}
	if p.copied.Visible() {
		t.Fatal("copy feedback shown before any copy")
	}
	if !gtk.TestAccessibleHasProperty(p.copy, gtk.AccessiblePropertyLabel) {
		t.Error("Copy bindings has no accessible label")
	}
	if got := p.copy.Label(); got != copybook.Text(copybook.SetupBindsCopy) {
		t.Errorf("copy button reads %q, want %q", got, copybook.Text(copybook.SetupBindsCopy))
	}
	if !p.copy.Activate() {
		t.Fatal("Copy bindings did not activate")
	}
	w.Until("Copy bindings activated", p.copied.Visible)
	if got := readClipboard(t, w, p); got != Binds {
		t.Errorf("clipboard holds %q, want setup.Binds %q", got, Binds)
	}
	if !p.copied.Visible() || p.copied.Text() != copybook.Text(copybook.SetupBindsCopied) {
		t.Errorf("copy feedback visible=%v text=%q, want %q", p.copied.Visible(), p.copied.Text(),
			copybook.Text(copybook.SetupBindsCopied))
	}
	w.Until("the copy feedback drawn", func() bool { return p.copied.Mapped() && p.copied.Width() > 0 })
	c = w.Capture("setup-binds-dark")
	checkBindsPixels(t, p, c, style.Dark)

	// Navigating back clears the feedback without another Status read.
	p.Open()
	if p.copied.Visible() || ctl.statuses != 1 {
		t.Errorf("after Open: feedback visible=%v, %d Status reads; want hidden and 1", p.copied.Visible(), ctl.statuses)
	}

	// Close is final: buttons and events no longer reach the controller or the widgets.
	p.Close()
	// Probe handlers, connected after Close, prove the presses really happened.
	pressed := 0
	p.recheck.ConnectClicked(func() { pressed++ })
	p.copy.ConnectClicked(func() { pressed++ })
	if !p.recheck.Activate() || !p.copy.Activate() {
		t.Fatal("the buttons did not activate after Close")
	}
	w.Until("both presses after Close", func() bool { return pressed == 2 })
	failing := liveFailing
	p.Apply(core.Event{Kind: core.EvHealth, Health: &failing})
	p.Open()
	if ctl.rechecks != 2 || ctl.statuses != 1 || p.copied.Visible() {
		t.Errorf("after Close: %d Rechecks, %d Status reads, feedback %v; want 2, 1, hidden",
			ctl.rechecks, ctl.statuses, p.copied.Visible())
	}
	if p.summary.Text() != copybook.Text(copybook.SetupHealthy) {
		t.Errorf("an event after Close changed the summary to %q", p.summary.Text())
	}
}

// testLiveAgent switches the saved agent under an open page: the row retitles and
// goes unchecked until the next health report, the page never probes itself, and a
// required failure elsewhere still counts. Dark and light frames at 2x with pixel checks.
func testLiveAgent(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)
	seed := core.Health{
		Claude: "claude isn't logged in. Run claude and log in.",
		Hex:    "Hex isn't running. Start Hex.",
	}
	ctl := &liveCtl{
		status:   core.Status{Health: seed, Settings: core.Settings{Agent: core.AgentClaude}},
		settings: core.Settings{Agent: core.AgentClaude},
	}
	p := New(ctl, w.Post)
	t.Cleanup(p.Close)
	p.Open()
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)
	w.Until("the failing rows", func() bool {
		return p.rows[CheckHex].detail.Mapped() && p.rows[CheckHex].detail.Height() > 0
	})
	if got := p.rows[CheckClaude].title.Text(); got != copybook.Text(copybook.SetupCheckClaude) {
		t.Fatalf("agent row title %q, want %q", got, copybook.Text(copybook.SetupCheckClaude))
	}

	// A settings event that doesn't touch the agent reads once and redraws nothing.
	before := p.shown
	reads := ctl.reads
	p.Apply(core.Event{Kind: core.EvSettings})
	if ctl.reads != reads+1 {
		t.Errorf("EvSettings caused %d Settings reads, want 1", ctl.reads-reads)
	}
	if p.shown != before {
		t.Error("an unchanged agent redrew the page")
	}

	// Switch the saved agent: the row retitles and goes unchecked — no stale text, no
	// false success — and the page never runs a probe itself: the settings save path
	// owns the one recheck.
	ctl.settings.Agent = core.AgentCodex
	p.Apply(core.Event{Kind: core.EvSettings})
	if ctl.rechecks != 0 {
		t.Errorf("the page probed %d times on the switch, want none", ctl.rechecks)
	}
	ar := p.rows[CheckClaude]
	if got := ar.title.Text(); got != copybook.Text(copybook.AgentNameCodex) {
		t.Errorf("agent row title %q, want %q", got, copybook.Text(copybook.AgentNameCodex))
	}
	if ar.mark.kind != markUnchecked || ar.detail.Visible() {
		t.Errorf("agent row mark %d detail visible %v, want the unchecked ring and no detail",
			ar.mark.kind, ar.detail.Visible())
	}
	// Hex still fails: its problem outranks the checking line.
	if got, want := p.summary.Text(), copybook.SetupProblems(1); got != want {
		t.Errorf("summary %q, want %q: a pending agent masks no required failure", got, want)
	}
	w.Settle()
	c := w.Capture("setup-pending-dark")
	requireMark(t, c, p, CheckClaude, style.Dark.Muted, style.Dark)
	requireMark(t, c, p, CheckHex, style.Dark.Text, style.Dark)

	// The fresh report covers the new agent: its failure lands verbatim under the new name.
	fresh := core.Health{Claude: "codex isn't logged in. Run codex login.", Hex: seed.Hex}
	if !w.Post(func() { p.Apply(core.Event{Kind: core.EvHealth, Health: &fresh}) }) {
		t.Fatal("post refused the health event")
	}
	w.Until("the codex failure", func() bool { return p.rows[CheckClaude].detail.Visible() })
	if got := p.rows[CheckClaude].detail.Text(); got != "codex isn't logged in. Run codex login." {
		t.Errorf("agent detail %q, want the fresh report verbatim", got)
	}
	if p.rows[CheckClaude].mark.kind != markFailed {
		t.Errorf("agent row mark %d, want %d (failed)", p.rows[CheckClaude].mark.kind, markFailed)
	}
	if got, want := p.summary.Text(), copybook.SetupProblems(2); got != want {
		t.Errorf("summary %q, want %q", got, want)
	}
	w.Style(style.WindowCSS(true))
	w.Settle()
	c = w.Capture("setup-agent-light")
	requireMark(t, c, p, CheckClaude, style.Light.Text, style.Light)

	// A recovery under the new agent is a plain working row.
	recovered := core.Health{}
	p.Apply(core.Event{Kind: core.EvHealth, Health: &recovered})
	if r := p.rows[CheckClaude]; r.mark.kind != markOK || r.title.Text() != copybook.Text(copybook.AgentNameCodex) {
		t.Errorf("recovered agent row: mark %d title %q, want a working Codex row", r.mark.kind, r.title.Text())
	}

	// Close is final: a settings event reaches neither the controller nor the widgets.
	p.Close()
	reads = ctl.reads
	p.Apply(core.Event{Kind: core.EvSettings})
	if ctl.reads != reads {
		t.Error("a closed page still reads settings")
	}
}

// testLiveBrowser: a disconnected extension shows its reason with the install link —
// keyboard-focusable, bound to Part W's guide — and a connected one hides it. Activation
// is proven with the launch suppressed: the test's activate-link handler answers true, so
// no browser ever opens.
func testLiveBrowser(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)
	ctl := &liveCtl{status: core.Status{Health: core.Health{Browser: liveFailing.Browser}}}
	p := New(ctl, w.Post)
	t.Cleanup(p.Close)
	p.Open()
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)

	link := p.rows[CheckBrowser].link
	if link == nil {
		t.Fatal("the browser row has no install link")
	}
	w.Until("the failing rows laid out", func() bool {
		return p.rows[CheckBrowser].detail.Mapped() && p.rows[CheckBrowser].detail.Height() > 0
	})
	scrollTo(t, w, p, link)
	w.Until("the install link", func() bool { return link.Mapped() && link.Height() > 0 })

	// Only the browser row carries a link.
	for i, r := range p.rows {
		if i != int(CheckBrowser) && r.link != nil {
			t.Errorf("row %d carries a link", i)
		}
	}
	if got, want := link.URI(), copybook.Text(copybook.SetupBrowserGuide); got != want {
		t.Errorf("link URI %q, want %q", got, want)
	}
	if got := link.URI(); got != "https://nathabonfim59.github.io/fazai/browser" {
		t.Errorf("the approved guide moved: %q", got)
	}
	if got, want := link.Label(), copybook.Text(copybook.SetupBrowserInstall); got != want {
		t.Errorf("link label %q, want %q", got, want)
	}
	if !gtk.TestAccessibleHasRole(link, gtk.AccessibleRoleLink) {
		t.Error("the install link is not announced in the link role")
	}
	if !link.GrabFocus() {
		t.Error("the install link does not take keyboard focus")
	}

	// Activation reaches activate-link; answering true keeps the launch from happening.
	activated := 0
	link.ConnectActivateLink(func() bool { activated++; return true })
	if !link.Activate() {
		t.Error("the install link did not activate")
	}
	w.Until("the link activation", func() bool { return activated == 1 })

	c := w.Capture("setup-browser-dark")
	requireNear(t, c, "the install link fill", fill(t, c, &link.Button, p), style.Dark.Button, true)
	requireText(t, c, "the install link", rect(t, c, link, p), style.Dark.Button)

	w.Style(style.WindowCSS(true))
	w.Settle()
	c = w.Capture("setup-browser-light")
	requireNear(t, c, "the install link fill", fill(t, c, &link.Button, p), style.Light.Button, true)
	requireText(t, c, "the install link", rect(t, c, link, p), style.Light.Button)

	// A connected extension hides the focused link, hands focus to Check again, and clears
	// the row.
	if !link.GrabFocus() || !link.IsFocus() {
		t.Fatal("install link does not take keyboard focus before recovery")
	}
	healthy := core.Health{}
	if !w.Post(func() { p.Apply(core.Event{Kind: core.EvHealth, Health: &healthy}) }) {
		t.Fatal("post refused the health event")
	}
	w.Until("the connected extension", func() bool { return !link.Visible() })
	if !p.recheck.IsFocus() {
		t.Error("hiding the focused install link did not hand focus to Check again")
	}
	if r := p.rows[CheckBrowser]; r.mark.kind != markOK || r.detail.Visible() {
		t.Errorf("connected browser row: mark %d detail visible %v, want a working row",
			r.mark.kind, r.detail.Visible())
	}
}

// testLiveUpdates pins the event-time widget work: initial details are hidden and
// unselectable, unchanged rows/titles/notes and repeated failure texts do no label work,
// hidden details keep their cached text but cannot be selected, changed text updates once,
// and an agent switch clears the prior agent's detail even while hidden.
func testLiveUpdates(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)
	failing := liveFailing
	failing.Claude = "claude isn't logged in. Run claude login, then press Check again."
	ctl := &liveCtl{
		status:   core.Status{Health: failing, Settings: core.Settings{Agent: core.AgentClaude}},
		settings: core.Settings{Agent: core.AgentClaude},
	}
	p := New(ctl, w.Post)
	t.Cleanup(p.Close)
	for id := CheckID(0); id < numChecks; id++ {
		d := p.rows[id].detail
		_, _, selected := d.SelectionBounds()
		if d.Visible() || d.Mapped() || selected || d.IsFocus() {
			t.Errorf("built row %d detail visible=%v mapped=%v selected=%v focused=%v; want hidden, unmapped, unselected and unfocused",
				id, d.Visible(), d.Mapped(), selected, d.IsFocus())
		}
	}
	p.Open()
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)
	w.Until("the failing details laid out", func() bool {
		return p.rows[CheckClaude].detail.Mapped() && p.rows[CheckBrowser].link.Mapped()
	})

	// Expected widget copy comes from the model's own presentation, not a mirrored table.
	view := func(h core.Health) pageView {
		return present(NewModel(core.Status{Health: h, Settings: ctl.settings}).View())
	}
	pendingView := func(agent core.AgentKind) pageView {
		m := NewModel(core.Status{Settings: core.Settings{Agent: core.AgentClaude}})
		m.SetAgent(agent)
		return present(m.View())
	}
	checkPage := func(step string, want pageView) {
		t.Helper()
		if got := p.summary.Text(); got != want.summary {
			t.Errorf("%s: summary %q, want %q", step, got, want.summary)
		}
		if p.doctor.Visible() != (want.doctor != "") || p.compositor.Visible() != (want.compositor != "") {
			t.Errorf("%s: note visible doctor=%v compositor=%v, want doctor=%v compositor=%v",
				step, p.doctor.Visible(), p.compositor.Visible(), want.doctor != "", want.compositor != "")
		}
		if want.doctor != "" && p.doctor.Text() != want.doctor {
			t.Errorf("%s: doctor text %q, want %q", step, p.doctor.Text(), want.doctor)
		}
		if want.compositor != "" && p.compositor.Text() != want.compositor {
			t.Errorf("%s: compositor text %q, want %q", step, p.compositor.Text(), want.compositor)
		}
		for id := CheckID(0); id < numChecks; id++ {
			r, w := p.rows[id], want.rows[id]
			if got := r.title.Text(); got != w.title {
				t.Errorf("%s: row %d title %q, want %q", step, id, got, w.title)
			}
			if r.tag.Visible() != w.optional {
				t.Errorf("%s: row %d optional tag visible=%v, want %v", step, id, r.tag.Visible(), w.optional)
			}
			if r.detail.Visible() != (w.detail != "") {
				t.Errorf("%s: row %d detail visible=%v, want %v", step, id, r.detail.Visible(), w.detail != "")
			}
			if r.detail.Mapped() != (w.detail != "") {
				t.Errorf("%s: row %d detail mapped=%v, want %v", step, id, r.detail.Mapped(), w.detail != "")
			}
			if w.detail != "" {
				if !r.detail.Selectable() || r.detail.Text() != w.detail {
					t.Errorf("%s: row %d detail selectable=%v text=%q, want %q", step, id, r.detail.Selectable(), r.detail.Text(), w.detail)
				}
			} else {
				_, _, selected := r.detail.SelectionBounds()
				if selected {
					t.Errorf("%s: hidden row %d detail kept a selection", step, id)
				}
				if r.detail.IsFocus() {
					t.Errorf("%s: hidden row %d detail kept keyboard focus", step, id)
				}
				if r.detail.GrabFocus() {
					t.Errorf("%s: hidden row %d detail took keyboard focus", step, id)
				}
			}
			if r.mark.kind != w.mark {
				t.Errorf("%s: row %d mark %d, want %d", step, id, r.mark.kind, w.mark)
			}
			if muted := r.mark.area.HasCSSClass(style.ClassMuted); muted != (w.mark != markFailed) {
				t.Errorf("%s: row %d mark muted=%v for mark %d", step, id, muted, w.mark)
			}
			if r.link != nil && r.link.Visible() != w.link {
				t.Errorf("%s: browser link visible=%v, want %v", step, r.link.Visible(), w.link)
			}
		}
	}
	failView, healthyView := view(failing), view(core.Health{})
	checkPage("initial", failView)
	claudeDetail := p.rows[CheckClaude].detail
	if !claudeDetail.Selectable() || !claudeDetail.GrabFocus() || !claudeDetail.IsFocus() {
		t.Fatal("failing detail is not selectable or does not take keyboard focus")
	}
	claudeDetail.SelectRegion(0, 4)
	if start, end, ok := claudeDetail.SelectionBounds(); !ok || start != 0 || end != 4 {
		t.Fatalf("failing detail selection bounds = %d,%d ok=%v, want 0,4", start, end, ok)
	}

	// Count every label text and selectable property change through public GTK signals.
	type labelNotifier interface {
		NotifyProperty(string, func()) coreglib.SignalHandle
	}
	name := func(prefix string, id CheckID) string { return fmt.Sprintf("%s-%d", prefix, id) }
	counts := map[string]*int{}
	watch := func(key string, l labelNotifier) {
		n := 0
		counts[key] = &n
		l.NotifyProperty("label", func() { n++ })
	}
	for id := CheckID(0); id < numChecks; id++ {
		watch(name("title", id), p.rows[id].title)
		watch(name("detail", id), p.rows[id].detail)
		n := 0
		counts[name("selectable", id)] = &n
		p.rows[id].detail.NotifyProperty("selectable", func() { n++ })
	}
	watch("summary", p.summary)
	watch("doctor", p.doctor)
	watch("compositor", p.compositor)
	reset := func() {
		for _, n := range counts {
			*n = 0
		}
	}
	expectOnly := func(step string, changed ...string) {
		t.Helper()
		ok := map[string]bool{}
		for _, k := range changed {
			ok[k] = true
		}
		for k, n := range counts {
			if *n != 0 && !ok[k] {
				t.Errorf("%s: %s changed %d times, want unchanged", step, k, *n)
			}
		}
	}
	expectCount := func(step, key string, want int) {
		t.Helper()
		if got := *counts[key]; got != want {
			t.Errorf("%s: %s label changed %d times, want %d", step, key, got, want)
		}
	}

	// Healthy hides details and notes without clearing their cached text.
	reset()
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}})
	checkPage("healthy", healthyView)
	expectOnly("healthy", "summary")
	expectCount("healthy", "summary", 1)
	if p.doctor.Text() != failView.doctor || p.compositor.Text() != failView.compositor ||
		claudeDetail.Text() != failView.rows[CheckClaude].detail {
		t.Error("healthy cleared hidden detail or note text instead of caching it")
	}
	if !p.recheck.IsFocus() {
		t.Error("hiding the focused detail did not hand focus to Check again")
	}

	// The same failing report reappears from the cache without label text work, and the
	// detail takes keyboard focus and selection again.
	reset()
	p.Apply(core.Event{Kind: core.EvHealth, Health: &failing})
	checkPage("failing", failView)
	expectOnly("failing", "summary")
	expectCount("failing", "summary", 1)
	if !claudeDetail.Selectable() || !claudeDetail.GrabFocus() || !claudeDetail.IsFocus() {
		t.Error("re-shown detail is not selectable or does not take keyboard focus")
	}
	claudeDetail.SelectRegion(0, 4)
	if start, end, ok := claudeDetail.SelectionBounds(); !ok || start != 0 || end != 4 {
		t.Errorf("re-shown detail selection bounds = %d,%d ok=%v, want 0,4", start, end, ok)
	}

	// A changed fix updates only that detail label.
	reset()
	changed := failing
	changed.Hex = "Hex isn't running. Start Hex, then press Check again."
	changedView := view(changed)
	p.Apply(core.Event{Kind: core.EvHealth, Health: &changed})
	checkPage("changed", changedView)
	expectOnly("changed", name("detail", CheckHex))
	expectCount("changed", name("detail", CheckHex), 1)

	// Hide again, then switch the agent while the page is healthy: the hidden cached
	// prior-agent detail is cleared, other rows keep their cached text, and no probe runs.
	reset()
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}})
	checkPage("healthy again", healthyView)
	expectOnly("healthy again", "summary")
	reset()
	ctl.settings.Agent = core.AgentCodex
	p.Apply(core.Event{Kind: core.EvSettings})
	checkPage("pending hidden", pendingView(core.AgentCodex))
	if ctl.rechecks != 0 {
		t.Errorf("pending switch probed %d times, want none", ctl.rechecks)
	}
	expectOnly("pending hidden", "summary", name("title", CheckClaude), name("detail", CheckClaude))
	expectCount("pending hidden", name("detail", CheckClaude), 1)
	if r := p.rows[CheckClaude]; r.detail.Text() != "" || r.detail.Visible() || r.detail.Mapped() || r.detail.IsFocus() {
		t.Errorf("pending hidden agent detail text=%q visible=%v mapped=%v focused=%v; want cleared, hidden, unmapped and unfocused",
			r.detail.Text(), r.detail.Visible(), r.detail.Mapped(), r.detail.IsFocus())
	}
	if _, _, selected := p.rows[CheckClaude].detail.SelectionBounds(); selected {
		t.Error("pending hidden agent detail kept a selection")
	}
	for id := CheckID(1); id < numChecks; id++ {
		if got, want := p.rows[id].detail.Text(), changedView.rows[id].detail; got != want {
			t.Errorf("pending switch changed cached row %d detail to %q, want %q", id, got, want)
		}
	}

	// The fresh agent report shows its failure and reuses the cached doctor note.
	reset()
	codexFail := core.Health{Claude: "codex isn't logged in. Run codex login."}
	p.Apply(core.Event{Kind: core.EvHealth, Health: &codexFail})
	checkPage("codex", view(codexFail))
	expectOnly("codex", "summary", name("detail", CheckClaude))
	expectCount("codex", name("detail", CheckClaude), 1)
	if p.doctor.Text() != failView.doctor || !p.doctor.Visible() {
		t.Error("codex failure did not show the cached doctor note")
	}

	// Switching while the prior agent's failure is visible hides and clears it too.
	reset()
	ctl.settings.Agent = core.AgentOpenCode
	p.Apply(core.Event{Kind: core.EvSettings})
	checkPage("pending visible", pendingView(core.AgentOpenCode))
	if ctl.rechecks != 0 {
		t.Errorf("second pending switch probed %d times, want none", ctl.rechecks)
	}
	expectOnly("pending visible", "summary", name("title", CheckClaude), name("detail", CheckClaude))
	expectCount("pending visible", name("detail", CheckClaude), 1)
	if r := p.rows[CheckClaude]; r.detail.Text() != "" || r.detail.Visible() || r.detail.Mapped() || r.detail.IsFocus() {
		t.Errorf("pending visible agent detail text=%q visible=%v mapped=%v focused=%v; want cleared, hidden, unmapped and unfocused",
			r.detail.Text(), r.detail.Visible(), r.detail.Mapped(), r.detail.IsFocus())
	}
	if _, _, selected := p.rows[CheckClaude].detail.SelectionBounds(); selected {
		t.Error("pending visible agent detail kept a selection")
	}
}

// checkStructure: fixed row order with aligned marks, header and scroll metrics, one
// primary action, literal labels and selectable monospaced code.
func checkStructure(t *testing.T, p *Page) {
	t.Helper()
	titles := []copybook.Key{copybook.SetupCheckClaude, copybook.SetupCheckHex, copybook.SetupCheckTakeover,
		copybook.SetupCheckInput, copybook.SetupCheckCapture, copybook.SetupCheckA11y, copybook.SetupCheckBrowser}
	var markX, lastY float64
	for i, r := range p.rows {
		if got := r.title.Text(); got != copybook.Text(titles[i]) {
			t.Errorf("row %d title %q, want %q", i, got, copybook.Text(titles[i]))
		}
		x, y, _, _ := bounds(t, r.mark.area, p.root)
		if i == 0 {
			markX = x
		} else if x != markX {
			t.Errorf("row %d mark at x=%v, row 0 at x=%v: marks not aligned", i, x, markX)
		}
		if i > 0 && y <= lastY {
			t.Errorf("row %d mark at y=%v, not below row %d at %v", i, y, i-1, lastY)
		}
		lastY = y
		if r.mark.area.Width() != style.IconSize || r.mark.area.Height() != style.IconSize {
			t.Errorf("row %d mark is %dx%d, want %d", i, r.mark.area.Width(), r.mark.area.Height(), style.IconSize)
		}
		if !gtk.TestAccessibleHasProperty(r.mark.area, gtk.AccessiblePropertyLabel) {
			t.Errorf("row %d mark has no accessible name", i)
		}
	}
	if h := p.root.FirstChild(); h == nil || gtk.BaseWidget(h).Height() != style.HeaderH {
		t.Errorf("header missing or not %d high", style.HeaderH)
	}
	if got, want := p.scroll.Height(), p.root.Height()-style.HeaderH; got != want {
		t.Errorf("scroll area is %d high, want %d below the header", got, want)
	}
	primaries, labels := 0, 0
	walk(p.root, func(w gtk.Widgetter) {
		b := gtk.BaseWidget(w)
		if b.HasCSSClass(style.ClassPrimary) {
			primaries++
		}
		if l, ok := w.(*gtk.Label); ok {
			labels++
			if l.UseMarkup() {
				t.Errorf("label %q uses markup", l.Text())
			}
		}
	})
	if primaries != 1 {
		t.Errorf("%d primary actions on the page, want 1", primaries)
	}
	if labels < 20 {
		t.Errorf("walked %d labels, want at least 20: the tree walk missed the page", labels)
	}
	for _, code := range []*gtk.Label{p.binds, p.command} {
		if !code.HasCSSClass(style.ClassMono) || !code.Selectable() || !code.Wrap() {
			t.Errorf("code %q: mono=%v selectable=%v wrap=%v, want all", code.Text(),
				code.HasCSSClass(style.ClassMono), code.Selectable(), code.Wrap())
		}
	}
	if got := p.binds.Text(); got+"\n" != Binds {
		t.Errorf("bindings shown as %q, want setup.Binds %q", got, Binds)
	}
	if got := p.command.Text(); got != copybook.Text(copybook.SetupStartupCommand) {
		t.Errorf("startup command shown as %q", got)
	}
}

func checkFailing(t *testing.T, p *Page) {
	t.Helper()
	if got, want := p.summary.Text(), copybook.SetupProblems(3); got != want {
		t.Errorf("summary %q, want %q", got, want)
	}
	want := map[CheckID]struct {
		detail string
		kind   markKind
	}{
		CheckClaude:   {"", markOK},
		CheckHex:      {liveFailing.Hex, markFailed},
		CheckTakeover: {liveFailing.Takeover, markFailed},
		CheckInput:    {liveFailing.Input, markFailed},
		CheckCapture:  {"", markOK},
		CheckA11y:     {liveFailing.A11y, markOptional},
		CheckBrowser:  {liveFailing.Browser, markOptional},
	}
	for id, wr := range want {
		r := p.rows[id]
		if r.mark.kind != wr.kind {
			t.Errorf("row %d mark %d, want %d", id, r.mark.kind, wr.kind)
		}
		if r.detail.Visible() != (wr.detail != "") || r.detail.Text() != wr.detail {
			t.Errorf("row %d detail visible=%v %q, want %q", id, r.detail.Visible(), r.detail.Text(), wr.detail)
		}
		if wr.detail != "" && (!r.detail.Wrap() || !r.detail.Selectable()) {
			t.Errorf("row %d detail wrap=%v selectable=%v, want both", id, r.detail.Wrap(), r.detail.Selectable())
		}
		if r.tag.Visible() != (id == CheckA11y || id == CheckBrowser) {
			t.Errorf("row %d optional tag visible=%v", id, r.tag.Visible())
		}
	}
	for _, n := range []struct {
		l    *gtk.Label
		want copybook.Key
	}{{p.compositor, copybook.SetupCompositorNote}, {p.doctor, copybook.SetupDoctorNote}} {
		if !n.l.Visible() || n.l.Text() != copybook.Text(n.want) {
			t.Errorf("note visible=%v %q, want %q", n.l.Visible(), n.l.Text(), copybook.Text(n.want))
		}
	}
}

func checkHealthy(t *testing.T, p *Page) {
	t.Helper()
	for i, r := range p.rows {
		if r.mark.kind != markOK || r.detail.Visible() {
			t.Errorf("healthy row %d: mark %d, detail visible %v", i, r.mark.kind, r.detail.Visible())
		}
	}
	if p.rows[CheckBrowser].link.Visible() {
		t.Error("the install link shows on a connected extension")
	}
	if p.compositor.Visible() || p.doctor.Visible() {
		t.Error("a note stays visible on a healthy report")
	}
	// The healthy state is said once, never as a status on each row.
	shown := 0
	walk(p.root, func(w gtk.Widgetter) {
		if l, ok := w.(*gtk.Label); ok && l.Visible() {
			switch l.Text() {
			case copybook.Text(copybook.SetupMarkOK), copybook.Text(copybook.SetupMarkFailed):
				t.Errorf("a visible label reads %q", l.Text())
			case copybook.Text(copybook.SetupHealthy):
				shown++
			}
		}
	})
	if shown != 1 {
		t.Errorf("the healthy summary shows %d times, want once", shown)
	}
}

// checkFits: nothing visible inside the page reaches past its allocation, which must be
// width wide.
func checkFits(t *testing.T, p *Page, width int) {
	t.Helper()
	if p.root.Width() != width {
		t.Errorf("page is %d wide, want %d", p.root.Width(), width)
	}
	walk(p.root, func(w gtk.Widgetter) {
		b := gtk.BaseWidget(w)
		if !b.Mapped() || b.Width() == 0 {
			return
		}
		x, _, wd, _ := bounds(t, w, p.root)
		if x < 0 || x+wd > float64(width)+0.5 {
			name := fmt.Sprintf("%T", w)
			if l, ok := w.(*gtk.Label); ok {
				name = fmt.Sprintf("label %q", l.Text())
			}
			t.Errorf("%s spans x %v..%v outside the page's %d", name, x, x+wd, width)
		}
	})
}

func scrollTo(t *testing.T, w *pagetest.Window, p *Page, target gtk.Widgetter) {
	t.Helper()
	adj := p.scroll.VAdjustment()
	_, y, _, h := bounds(t, target, p.scroll)
	y += adj.Value() // content coordinates
	adj.SetValue(max(0, min(y+h-adj.PageSize()+float64(style.Gutter), adj.Upper()-adj.PageSize())))
	w.Until(fmt.Sprintf("the page scrolled to show %T", target), func() bool {
		_, sy, _, sh := bounds(t, target, p.scroll)
		return sy >= 0 && sy+sh <= float64(p.scroll.Height())
	})
}

// readClipboard reads back what the page put on the private compositor's clipboard. Only
// this guarded live test ever reads a clipboard.
func readClipboard(t *testing.T, w *pagetest.Window, p *Page) string {
	t.Helper()
	cb := p.copy.Clipboard()
	if !cb.IsLocal() {
		t.Fatal("the clipboard is not the page's own after copying")
	}
	var (
		got  string
		err  error
		done bool
	)
	cb.ReadTextAsync(t.Context(), func(res gio.AsyncResulter) {
		got, err = cb.ReadTextFinish(res)
		done = true
	})
	w.Until("the clipboard read", func() bool { return done })
	if err != nil {
		t.Fatalf("read the clipboard: %v", err)
	}
	return got
}

// ---- Pixels ----

const nearTol = 6

func checkFailingPixels(t *testing.T, p *Page, c desktop.Capture, pal style.Palette) {
	t.Helper()
	requireNear(t, c, "the primary button fill", fill(t, c, p.recheck, p), pal.Text, true)
	requireMark(t, c, p, CheckHex, pal.Text, pal)
	requireMark(t, c, p, CheckClaude, pal.Muted, pal)
	requireText(t, c, "the takeover fix", rect(t, c, p.rows[CheckTakeover].detail, p), pal.Base)
	requireText(t, c, "the summary", rect(t, c, p.summary, p), pal.Panel)
}

// checkNarrowPixels: the narrow frame, scrolled to the optional row, which keeps its
// reason; the header with the primary action stays put above the scrolled content.
func checkNarrowPixels(t *testing.T, p *Page, c desktop.Capture, pal style.Palette) {
	t.Helper()
	requireNear(t, c, "the primary button fill", fill(t, c, p.recheck, p), pal.Text, true)
	requireMark(t, c, p, CheckInput, pal.Text, pal)
	requireMark(t, c, p, CheckA11y, pal.Muted, pal)
	requireText(t, c, "the optional reason", rect(t, c, p.rows[CheckA11y].detail, p), pal.Base)
}

func checkHealthyPixels(t *testing.T, p *Page, c desktop.Capture, pal style.Palette) {
	t.Helper()
	for id := range p.rows {
		requireMark(t, c, p, CheckID(id), pal.Muted, pal)
	}
	requireText(t, c, "the healthy summary", rect(t, c, p.summary, p), pal.Panel)
}

func checkBindsPixels(t *testing.T, p *Page, c desktop.Capture, pal style.Palette) {
	t.Helper()
	requireText(t, c, "the bindings", rect(t, c, p.binds, p), pal.Base)
	requireText(t, c, "the copy feedback", rect(t, c, p.copied, p), pal.Panel)
	requireNear(t, c, "the copy button fill", fill(t, c, p.copy, p), pal.Button, true)
}

// checkBlankRight: right of the narrowed page the panel is bare, so nothing overflowed.
func checkBlankRight(t *testing.T, p *Page, c desktop.Capture, pal style.Palette, panelW int) {
	t.Helper()
	x, y, wd, h := bounds(t, p.root, native(t, p))
	r := uitest.CaptureRect(c, desktop.Rect{X: c.Output.Logical.X + x + wd + 1, Y: c.Output.Logical.Y + y + 8,
		W: float64(panelW-p.root.Width()) - 10, H: h - 16})
	if r.Empty() {
		t.Fatal("no panel right of the narrowed page")
	}
	want := rgba(pal.Panel)
	for py := r.Min.Y; py < r.Max.Y; py++ {
		for px := r.Min.X; px < r.Max.X; px++ {
			if got := c.Image.RGBAAt(px, py); !uitest.Near(got, want, 2) {
				t.Fatalf("pixel %v right of the page is %v, want the bare panel %v", image.Pt(px, py), got, want)
			}
		}
	}
}

// requireMark: the row's mark has solid pixels of col, and its strongest pixel reaches
// component contrast against the row background sampled beside it in the same frame.
func requireMark(t *testing.T, c desktop.Capture, p *Page, id CheckID, col style.RGB, pal style.Palette) {
	t.Helper()
	what := fmt.Sprintf("row %d mark", id)
	mr := rect(t, c, p.rows[id].mark.area, p)
	requireNear(t, c, what, mr, col, false)
	// The row's own background: inside the row inset, left of the mark, clear of the
	// card's border.
	x, y, _, h := bounds(t, p.rows[id].mark.area, native(t, p))
	o := c.Output.Logical
	br := uitest.CaptureRect(c, desktop.Rect{X: o.X + x - 10, Y: o.Y + y + h/2 - 2, W: 4, H: 4})
	if br.Empty() || mr.Empty() {
		t.Errorf("%s: no pixels to sample (mark %v, background %v)", what, mr, br)
		return
	}
	bg := average(c, br)
	if !uitest.Near(rgba(nrgb(bg)), rgba(pal.Base), nearTol) {
		t.Errorf("%s: row background sampled %v, want the card %v", what, bg, pal.Base)
	}
	best := 1.0
	for py := mr.Min.Y; py < mr.Max.Y; py++ {
		for px := mr.Min.X; px < mr.Max.X; px++ {
			q := c.Image.RGBAAt(px, py)
			best = max(best, uitest.ContrastRatio(color.NRGBA{R: q.R, G: q.G, B: q.B, A: 255}, bg))
		}
	}
	if best < uitest.MinComponentContrast {
		t.Errorf("%s: best contrast %.2f against its row background %v, want %.1f", what, best, bg,
			uitest.MinComponentContrast)
	}
	// A muted mark never reaches the text color, so the failing mark is the one that does.
	if col == pal.Muted && hasNear(c, rect(t, c, p.rows[id].mark.area, p), pal.Text) {
		t.Errorf("%s has pixels of the text color %v, want muted only", what, pal.Text)
	}
}

// requireNear: some pixel (or, with all, every pixel) of r is col.
func requireNear(t *testing.T, c desktop.Capture, what string, r image.Rectangle, col style.RGB, all bool) {
	t.Helper()
	if r.Empty() {
		t.Errorf("%s: empty region", what)
		return
	}
	want := rgba(col)
	for py := r.Min.Y; py < r.Max.Y; py++ {
		for px := r.Min.X; px < r.Max.X; px++ {
			near := uitest.Near(c.Image.RGBAAt(px, py), want, nearTol)
			if all && !near {
				t.Errorf("%s: pixel %v is %v, want %v", what, image.Pt(px, py), c.Image.RGBAAt(px, py), want)
				return
			}
			if !all && near {
				return
			}
		}
	}
	if !all {
		t.Errorf("%s: no pixel of %v in %v", what, want, r)
	}
}

func hasNear(c desktop.Capture, r image.Rectangle, col style.RGB) bool {
	want := rgba(col)
	for py := r.Min.Y; py < r.Max.Y; py++ {
		for px := r.Min.X; px < r.Max.X; px++ {
			if uitest.Near(c.Image.RGBAAt(px, py), want, nearTol) {
				return true
			}
		}
	}
	return false
}

// requireText: the region shows its fill and glyph pixels at text contrast to that fill.
func requireText(t *testing.T, c desktop.Capture, what string, r image.Rectangle, fill style.RGB) {
	t.Helper()
	if r.Empty() {
		t.Errorf("%s: empty region", what)
		return
	}
	bg := nrgba(fill)
	best, sawFill := 1.0, false
	for py := r.Min.Y; py < r.Max.Y; py++ {
		for px := r.Min.X; px < r.Max.X; px++ {
			p := c.Image.RGBAAt(px, py)
			if uitest.Near(p, rgba(fill), 2) {
				sawFill = true
			}
			best = max(best, uitest.ContrastRatio(color.NRGBA{R: p.R, G: p.G, B: p.B, A: 255}, bg))
		}
	}
	if !sawFill {
		t.Errorf("%s: no pixel of its fill %v", what, bg)
	}
	if best < uitest.MinTextContrast {
		t.Errorf("%s: best text contrast %.2f, want %.1f", what, best, uitest.MinTextContrast)
	}
}

// average is the mean opaque color over r.
func average(c desktop.Capture, r image.Rectangle) color.NRGBA {
	var sr, sg, sb, n int
	for py := r.Min.Y; py < r.Max.Y; py++ {
		for px := r.Min.X; px < r.Max.X; px++ {
			q := c.Image.RGBAAt(px, py)
			sr, sg, sb, n = sr+int(q.R), sg+int(q.G), sb+int(q.B), n+1
		}
	}
	return color.NRGBA{R: uint8(sr / n), G: uint8(sg / n), B: uint8(sb / n), A: 255}
}

func nrgb(c color.NRGBA) style.RGB { return style.RGB{R: c.R, G: c.G, B: c.B} }

// ---- Geometry ----

// native is the page's surface widget; widget boxes relative to it are output-relative.
func native(t *testing.T, p *Page) gtk.Widgetter {
	t.Helper()
	n := p.root.Widget.Native()
	if n == nil {
		t.Fatal("the page has no native surface")
	}
	return n
}

// bounds is w's box relative to target in logical px.
func bounds(t *testing.T, w, target gtk.Widgetter) (x, y, width, height float64) {
	t.Helper()
	r, ok := gtk.BaseWidget(w).ComputeBounds(target)
	if !ok {
		t.Fatalf("no bounds of %T relative to %T", w, target)
	}
	return float64(r.X()), float64(r.Y()), float64(r.Width()), float64(r.Height())
}

// rect maps a widget's box to the capture's pixels. The undecorated window fills the output
// from its origin (pagetest checks), so surface coordinates are output-relative.
func rect(t *testing.T, c desktop.Capture, w gtk.Widgetter, p *Page) image.Rectangle {
	t.Helper()
	x, y, wd, h := bounds(t, w, native(t, p))
	o := c.Output.Logical
	return uitest.CaptureRect(c, desktop.Rect{X: o.X + x, Y: o.Y + y, W: wd, H: h})
}

// fill is a patch of a button's own fill: inside its left padding, clear of label and
// rounded corners.
func fill(t *testing.T, c desktop.Capture, b *gtk.Button, p *Page) image.Rectangle {
	t.Helper()
	x, y, _, h := bounds(t, b, native(t, p))
	o := c.Output.Logical
	return uitest.CaptureRect(c, desktop.Rect{X: o.X + x + 3, Y: o.Y + y + h/2 - 4, W: 6, H: 8})
}

func walk(w gtk.Widgetter, fn func(gtk.Widgetter)) {
	fn(w)
	for ch := gtk.BaseWidget(w).FirstChild(); ch != nil; ch = gtk.BaseWidget(ch).NextSibling() {
		walk(ch, fn)
	}
}

func rgba(c style.RGB) color.RGBA   { return color.RGBA{R: c.R, G: c.G, B: c.B, A: 255} }
func nrgba(c style.RGB) color.NRGBA { return color.NRGBA{R: c.R, G: c.G, B: c.B, A: 255} }
