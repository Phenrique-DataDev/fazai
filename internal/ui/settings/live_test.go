//go:build !windows

package settings

import (
	"errors"
	"image/color"
	"strings"
	"testing"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
	"github.com/nathabonfim59/fazai/internal/ui/uitest/pagetest"
)

// maxPageMinW is the narrowest the window gives a page: the page's minimum width must fit.
const maxPageMinW = 540

// fillTol absorbs rounding in the software renderer on solid fills.
const fillTol = 2

// TestLiveSettings drives the real page through its widgets in the private sway of
// live-outputs.sh settings: hydration without a write, select on press (gesture signal) and
// by keyboard with exactly one segment pressed, a refused draft kept across a
// reopen, a refused controller write, the retry applying once, overlay and HUD edge saved
// with Enter, the Setup link, notices, a 540 wide page under a very long notice and the
// close. Five frames are captured across both appearances, each with positive pixel
// checks; every other state is asserted on widgets.
func TestLiveSettings(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)

	base := core.DefaultSettings()
	base.Effort = "high"
	base.Language = "pt-BR"
	base.SpeakReplies = true
	ctl := newStub(t, base)
	var log appliedLog
	setups := 0
	p := New(ctl, w.Post, log.fn, func() { setups++ })
	t.Cleanup(p.Close)
	p.Open()
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)

	// ---- hydrated, nothing written ----
	if ctl.updates != 0 || len(log.got) != 0 {
		t.Fatalf("load wrote: %d updates, %d applied", ctl.updates, len(log.got))
	}
	if p.model.Text() != "" || p.language.Text() != "pt-BR" || p.followUp.Text() != "3m0s" {
		t.Errorf("entries %q %q %q, want \"\" pt-BR 3m0s", p.model.Text(), p.language.Text(), p.followUp.Text())
	}
	requirePressed(t, "effort", p.effort, "high")
	requirePressed(t, "approvals", p.approvals, string(core.ApproveConsequential))
	requirePressed(t, "edge", p.edge, "top")
	if !p.takeover.Active() || !p.overlay.Active() {
		t.Error("switches do not mirror the settings")
	}
	if p.save.Sensitive() || p.discard.Sensitive() || p.status.Visible() || p.failure.Visible() || p.notice.Visible() {
		t.Error("a clean page offers Save or shows feedback")
	}
	if minW, _, _, _ := p.root.Measure(gtk.OrientationHorizontal, -1); minW > maxPageMinW {
		t.Errorf("page minimum width %d, want at most %d", minW, maxPageMinW)
	}
	adj := p.scroll.VAdjustment()
	if !(adj.Upper() > adj.PageSize()) {
		t.Errorf("controls %v tall fit a %v viewport: the scroller is not exercised", adj.Upper(), adj.PageSize())
	}
	headerY := boundsIn(t, p, p.save).Y

	// ---- a pointer press selects at once; its release (clicked) changes nothing ----
	// No input is injected: the segment's own capture-phase press gesture gets the
	// "pressed" signal a press would bring, then the button the "clicked" its release would.
	low := segment(t, p.effort, "low")
	pressGesture(t, low).Emit("pressed", int32(1), 4.0, 4.0)
	if !low.Active() || p.st.form.Effort != "low" || !p.save.Sensitive() {
		t.Fatalf("select on press: after the press, segment pressed %v, effort draft %q, Save on %v",
			low.Active(), p.st.form.Effort, p.save.Sensitive())
	}
	requirePressed(t, "effort on press", p.effort, "low")
	low.Emit("clicked")
	requirePressed(t, "effort after release", p.effort, "low")
	pressGesture(t, low).Emit("pressed", int32(1), 4.0, 4.0) // pressing the pressed one again
	low.Emit("clicked")
	requirePressed(t, "effort after a second press", p.effort, "low")
	high := segment(t, p.effort, "high")
	pressGesture(t, high).Emit("pressed", int32(1), 4.0, 4.0)
	high.Emit("clicked")
	requirePressed(t, "effort pressed back", p.effort, "high")
	if p.save.Sensitive() {
		t.Error("pressed back to the snapshot, the page is still dirty")
	}

	c := w.Capture("settings-dark")
	requireFill(t, c, "panel margin", panelPoint(p), style.Dark.Panel)
	requireSegment(t, c, p, p.effort, "high", style.Dark)
	requireButton(t, c, p, "disabled Save", p.save, false) // clean: both disabled
	requireButton(t, c, p, "disabled Discard", p.discard, false)

	// ---- segments by keyboard: a repeat keeps the one pressed, a switch moves it ----
	every := string(core.ApproveEverything)
	press(t, w, "approvals every change", p.approvals, every)
	requirePressed(t, "approvals", p.approvals, every)
	press(t, w, "approvals every change again", p.approvals, every)
	requirePressed(t, "approvals after a repeat", p.approvals, every)
	if p.st.form.Approvals != core.ApproveEverything || !p.save.Sensitive() {
		t.Errorf("approvals draft %q, Save on %v", p.st.form.Approvals, p.save.Sensitive())
	}
	for _, v := range []string{"low", "medium", "", "max", "max", "high"} {
		press(t, w, "effort "+v, p.effort, v)
		requirePressed(t, "effort", p.effort, v)
	}
	press(t, w, "approvals back", p.approvals, string(core.ApproveConsequential))
	requirePressed(t, "approvals back", p.approvals, string(core.ApproveConsequential))
	if p.save.Sensitive() || p.discard.Sensitive() || ctl.updates != 0 {
		t.Errorf("choices pressed back to the snapshot: Save %v Discard %v updates %d",
			p.save.Sensitive(), p.discard.Sensitive(), ctl.updates)
	}

	// ---- a refused draft ----
	p.model.SetText("two words")
	press(t, w, "effort max", p.effort, "max")
	if !p.save.Sensitive() || !p.discard.Sensitive() {
		t.Fatal("an edit did not offer Save")
	}
	activate(t, w, "save the refused draft", p.save)
	if !p.failure.Visible() {
		t.Fatal("the refused save is not shown")
	}
	if ctl.updates != 0 {
		t.Fatalf("an invalid model reached UpdateSettings %d times", ctl.updates)
	}
	if got := p.failure.Text(); !strings.HasPrefix(got, copybook.SettingsSaveFailed("config:")) {
		t.Errorf("failure %q, want the config.Validate error after our sentence", got)
	}
	notice := "Couldn't save your settings, so they last only until fazai restarts: disk full"
	p.Apply(core.Event{Kind: core.EvNotice, Text: notice})
	if !p.notice.Visible() || p.noticeMsg.Text() != notice {
		t.Fatalf("notice %q visible %v", p.noticeMsg.Text(), p.notice.Visible())
	}
	c = w.Capture("settings-error-dark")
	requireText(t, c, p, "failure line", p.failure, style.Dark.Panel)
	requireButton(t, c, p, "Save", p.save, true) // dirty: both enabled
	requireButton(t, c, p, "Discard", p.discard, true)
	requireText(t, c, p, "notice", p.noticeMsg, style.Dark.Base) // the card is the sunken fill

	// ---- reopen keeps drafts and error ----
	p.Open()
	w.Settle()
	if p.model.Text() != "two words" || !p.failure.Visible() || !p.notice.Visible() {
		t.Fatalf("reopen lost work: model %q failure %v notice %v", p.model.Text(), p.failure.Visible(), p.notice.Visible())
	}
	requirePressed(t, "effort after reopen", p.effort, "max")

	// ---- edited back to the snapshot: the refusal goes with the drafts ----
	p.model.SetText("")
	press(t, w, "effort back", p.effort, "high")
	if p.failure.Visible() || p.save.Sensitive() || p.discard.Sensitive() {
		t.Errorf("clean form: failure %v Save %v Discard %v", p.failure.Visible(), p.save.Sensitive(), p.discard.Sensitive())
	}
	press(t, w, "effort max again", p.effort, "max")

	// ---- a refused write, then the retry ----
	p.model.SetText("claude-opus-4-7")
	ctl.fail = errors.New("settings are locked")
	p.model.Emit("activate") // Enter in the field
	w.Until("the refused write", func() bool { return ctl.updates == 1 })
	if got, want := p.failure.Text(), copybook.SettingsSaveFailed("settings are locked"); got != want || len(log.got) != 0 {
		t.Errorf("refused write: failure %q (want %q), %d applied", got, want, len(log.got))
	}
	ctl.fail = nil
	activate(t, w, "the retry", p.save)
	if ctl.updates != 2 {
		t.Fatalf("the retry made %d updates in all, want 2", ctl.updates)
	}
	want := base
	want.Model = "claude-opus-4-7"
	want.Effort = "max"
	if len(log.got) != 1 || log.got[0] != want || ctl.Controller.Settings() != want {
		t.Fatalf("retry applied %+v, stored %+v; want once %+v", log.got, ctl.Controller.Settings(), want)
	}
	if !p.status.Visible() || p.failure.Visible() || p.save.Sensitive() {
		t.Error("after the retry: want Applied, no failure, Save off")
	}
	// The disk-failure notice stays verbatim beside the feedback, which claims only Applied.
	if !p.notice.Visible() || p.noticeMsg.Text() != notice {
		t.Errorf("after the retry the notice is %q (visible %v), want %q", p.noticeMsg.Text(), p.notice.Visible(), notice)
	}
	if got := p.status.Text(); got != "Applied" || got != copybook.Text(copybook.SettingsApplied) {
		t.Errorf("save feedback %q beside the store notice, want Applied", got)
	}

	// ---- overlay and HUD edge, saved with Enter ----
	p.overlay.Activate()
	w.Until("overlay off", func() bool { return !p.overlay.Active() })
	press(t, w, "edge bottom", p.edge, "bottom")
	if p.status.Visible() {
		t.Error("an edit kept Applied")
	}
	p.followUp.Emit("activate")
	w.Until("overlay and edge saved", func() bool { return ctl.updates == 3 })
	want.ShowOverlay = false
	want.HUDEdge = "bottom"
	if len(log.got) != 2 || log.got[1] != want {
		t.Fatalf("applied %+v, want second %+v", log.got, want)
	}

	// ---- Setup link and Hex hint ----
	activate(t, w, "the Setup link", p.setup)
	if setups != 1 {
		t.Fatalf("Setup opened %d times, want 1", setups)
	}
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: "Hex isn't running"}})
	if p.setupHint.Text() != "Hex isn't running" {
		t.Errorf("setup hint %q, want the Hex status", p.setupHint.Text())
	}

	// ---- light: the bottom of the page, then a refused draft at the top ----
	w.Style(style.WindowCSS(true))
	adj.SetValue(adj.Upper() - adj.PageSize())
	w.Settle()
	if y := boundsIn(t, p, p.save).Y; y != headerY {
		t.Errorf("header moved from %v to %v with the controls scrolled", headerY, y)
	}
	c = w.Capture("settings-bottom-light")
	requireSegment(t, c, p, p.edge, "bottom", style.Light)
	requireText(t, c, p, "Setup hint", p.setupHint, style.Light.Base)
	requireButton(t, c, p, "disabled Save", p.save, false) // saved and clean: both disabled
	requireButton(t, c, p, "disabled Discard", p.discard, false)

	adj.SetValue(0)
	p.followUp.SetText("soon")
	p.followUp.Emit("activate")
	w.Until("the refused duration", p.failure.Visible)
	if ctl.updates != 3 {
		t.Errorf("an unparseable duration wrote: %d updates", ctl.updates)
	}
	c = w.Capture("settings-light")
	requireFill(t, c, "panel margin", panelPoint(p), style.Light.Panel)
	requireSegment(t, c, p, p.effort, "max", style.Light)
	requireText(t, c, p, "failure line", p.failure, style.Light.Panel)
	requireButton(t, c, p, "Save", p.save, true) // dirty: both enabled
	requireButton(t, c, p, "Discard", p.discard, true)

	activate(t, w, "discard", p.discard)
	if p.failure.Visible() {
		t.Error("Discard kept the refusal")
	}
	if p.followUp.Text() != base.ContinueWithin.String() || p.save.Sensitive() {
		t.Errorf("discard left follow-up %q, Save on %v", p.followUp.Text(), p.save.Sensitive())
	}
	activate(t, w, "dismiss", p.dismiss)
	if p.notice.Visible() {
		t.Error("Dismiss kept the notice")
	}

	// ---- 540 wide under a very long notice ----
	p.root.SetMarginEnd(p.root.Width() - maxPageMinW)
	long := strings.Repeat("The settings store reported a long problem. ", 60) + strings.Repeat("x", 400)
	p.Apply(core.Event{Kind: core.EvNotice, Text: long})
	adj.SetValue(0)
	w.Settle()
	if p.root.Width() != maxPageMinW {
		t.Fatalf("page is %d wide, want %d", p.root.Width(), maxPageMinW)
	}
	for _, ch := range []*choice{p.effort, p.approvals, p.edge} {
		for i, b := range ch.buttons {
			if segmentText(t, b).Layout().IsEllipsized() {
				t.Errorf("segment %q is cut short at %d wide", ch.values[i], maxPageMinW)
			}
		}
	}
	if h := p.strips.Height(); h > stripsMaxH {
		t.Errorf("feedback strips %d tall, want at most %d", h, stripsMaxH)
	}
	if h, want := p.scroll.Height(), p.root.Height()-style.HeaderH-stripsMaxH; h < want {
		t.Errorf("controls get %d of the height, want at least %d", h, want)
	}
	if sa := p.strips.VAdjustment(); !(sa.Upper() > sa.PageSize()) {
		t.Errorf("the long notice (%v tall) cannot scroll in its %v strip", sa.Upper(), sa.PageSize())
	}
	if db, sb := boundsIn(t, p, p.dismiss), boundsIn(t, p, p.strips); db.Y < sb.Y || db.Y+db.H > sb.Y+sb.H {
		t.Errorf("Dismiss %+v is outside the visible strip %+v", db, sb)
	}
	if minH, _, _, _ := p.root.Measure(gtk.OrientationVertical, maxPageMinW); minH > p.root.Height() {
		t.Errorf("page needs %d of height, the window gives %d", minH, p.root.Height())
	}
	c = w.Capture("settings-narrow-light")
	requireFill(t, c, "panel margin", panelPoint(p), style.Light.Panel)
	requireSegment(t, c, p, p.effort, "max", style.Light)
	activate(t, w, "dismiss the long notice", p.dismiss)
	p.root.SetMarginEnd(0)

	// ---- close is permanent ----
	reads := ctl.reads
	p.Close()
	p.Open()
	p.Apply(core.Event{Kind: core.EvNotice, Text: "late"})
	p.setup.Activate()
	p.save.Activate()
	w.Settle()
	if ctl.reads != reads || p.notice.Visible() || setups != 1 || ctl.updates != 3 || len(log.got) != 2 {
		t.Errorf("closed page still works: reads %d→%d notice %v setups %d updates %d applied %d",
			reads, ctl.reads, p.notice.Visible(), setups, ctl.updates, len(log.got))
	}
}

// activate is Space or Enter on a button: GTK animates the press and emits clicked when
// it ends, so this waits for that clicked (the button's own handler has run by then).
func activate(t *testing.T, w *pagetest.Window, what string, b *gtk.Button) {
	t.Helper()
	clicks := 0
	h := b.ConnectClicked(func() { clicks++ })
	defer b.HandlerDisconnect(h)
	if !b.Activate() {
		t.Fatalf("%s: the button did not activate", what)
	}
	w.Until(what, func() bool { return clicks == 1 })
}

// press activates the segment holding v by keyboard, also when it is already pressed.
func press(t *testing.T, w *pagetest.Window, what string, c *choice, v string) {
	t.Helper()
	activate(t, w, what, &segment(t, c, v).Button)
}

// segment is the button of c holding v.
func segment(t *testing.T, c *choice, v string) *gtk.ToggleButton {
	t.Helper()
	for i, b := range c.buttons {
		if c.values[i] == v {
			return b
		}
	}
	t.Fatalf("no segment %q", v)
	return nil
}

// pressGesture is the segment's select-on-press gesture: the capture-phase click gesture
// named selectOnPress. GtkButton's built-in click gesture is capture-phase too, unnamed.
func pressGesture(t *testing.T, b *gtk.ToggleButton) *gtk.GestureClick {
	t.Helper()
	var found []*gtk.GestureClick
	list := b.ObserveControllers()
	for i := uint(0); i < list.NItems(); i++ {
		g, ok := list.Item(i).Cast().(*gtk.GestureClick)
		if ok && g.Name() == selectOnPress && g.PropagationPhase() == gtk.PhaseCapture {
			found = append(found, g)
		}
	}
	if len(found) != 1 {
		t.Fatalf("segment has %d capture-phase %s gestures, want 1", len(found), selectOnPress)
	}
	return found[0]
}

// segmentText is the label a segment shows: the last child of the button's content.
func segmentText(t *testing.T, b *gtk.ToggleButton) *gtk.Label {
	t.Helper()
	inner := b.Child()
	if inner == nil {
		t.Fatal("segment has no content")
	}
	l, ok := gtk.BaseWidget(inner).LastChild().(*gtk.Label)
	if !ok {
		t.Fatalf("segment content ends in %T, want a label", gtk.BaseWidget(inner).LastChild())
	}
	return l
}

// requirePressed: exactly the segment holding v is pressed, carries the selected class and
// shows its mark; the others keep an invisible mark of the same width.
func requirePressed(t *testing.T, what string, c *choice, v string) {
	t.Helper()
	for i, b := range c.buttons {
		on := c.values[i] == v
		if b.Active() != on || b.HasCSSClass(style.ClassSelected) != on {
			t.Errorf("%s segment %q: pressed %v selected class %v, want %v", what, c.values[i], b.Active(),
				b.HasCSSClass(style.ClassSelected), on)
		}
		if op := c.marks[i].Opacity(); (op == 1) != on {
			t.Errorf("%s segment %q: mark opacity %v", what, c.values[i], op)
		}
		if c.marks[i].Width() != c.marks[0].Width() || c.marks[i].Width() == 0 {
			t.Errorf("%s segment %q: mark slot %d wide, first %d", what, c.values[i], c.marks[i].Width(), c.marks[0].Width())
		}
	}
}

// boundsIn is w's rectangle in desktop logical coordinates: the window fills the output
// from its origin, which the harness checked.
func boundsIn(t *testing.T, p *Page, w gtk.Widgetter) desktop.Rect {
	t.Helper()
	b, ok := gtk.BaseWidget(w).ComputeBounds(p.root.Widget.Native())
	if !ok {
		t.Fatal("widget bounds not computable")
	}
	return desktop.Rect{X: float64(b.X()), Y: float64(b.Y()), W: float64(b.Width()), H: float64(b.Height())}
}

// panelPoint is inside the panel's left gutter, level with the controls: bare panel fill.
func panelPoint(p *Page) desktop.Point {
	return desktop.Point{X: style.SidebarW + style.Gutter/2, Y: float64(p.root.Height()) * 3 / 4}
}

func rgba(c style.RGB) color.RGBA { return color.RGBA{R: c.R, G: c.G, B: c.B, A: 255} }

func nrgba(c color.RGBA) color.NRGBA { return color.NRGBA{R: c.R, G: c.G, B: c.B, A: 255} }

func pixelAt(t *testing.T, c desktop.Capture, at desktop.Point) color.RGBA {
	t.Helper()
	at.X += c.Output.Logical.X
	at.Y += c.Output.Logical.Y
	px, err := uitest.CapturePixel(c, at)
	if err != nil {
		t.Fatal(err)
	}
	return c.Image.RGBAAt(px.X, px.Y)
}

func requireFill(t *testing.T, c desktop.Capture, what string, at desktop.Point, want style.RGB) {
	t.Helper()
	if got := pixelAt(t, c, at); !uitest.Near(got, rgba(want), fillTol) {
		t.Errorf("%s at %v is %v, want %v", what, at, got, rgba(want))
	}
}

// strongest is the highest contrast any pixel of r reaches against bg: the ink of the
// glyphs drawn there.
func strongest(t *testing.T, c desktop.Capture, r desktop.Rect, bg color.RGBA) float64 {
	t.Helper()
	r.X += c.Output.Logical.X
	r.Y += c.Output.Logical.Y
	px := uitest.CaptureRect(c, r)
	if px.Empty() {
		t.Fatalf("rect %v is outside the capture", r)
	}
	best := 1.0
	for y := px.Min.Y; y < px.Max.Y; y++ {
		for x := px.Min.X; x < px.Max.X; x++ {
			best = max(best, uitest.ContrastRatio(nrgba(c.Image.RGBAAt(x, y)), nrgba(bg)))
		}
	}
	return best
}

// requireText: the label's ink reaches 4.5:1 against the fill it sits on, which is
// sampled at the label's left edge and must be fill.
func requireText(t *testing.T, c desktop.Capture, p *Page, what string, l *gtk.Label, fill style.RGB) {
	t.Helper()
	r := boundsIn(t, p, l)
	requireFill(t, c, what+" background", desktop.Point{X: r.X - 2, Y: r.Y + r.H/2}, fill)
	if got := strongest(t, c, r, rgba(fill)); got < 4.5 {
		t.Errorf("%s ink reaches %.2f:1 on its fill, want 4.5", what, got)
	}
}

// requireSegment checks the frame of a choice with v pressed: the pressed segment has the
// selected fill and a mark of at least 3:1 against it; every other segment has the button
// fill and an empty mark slot.
func requireSegment(t *testing.T, c desktop.Capture, p *Page, ch *choice, v string, pal style.Palette) {
	t.Helper()
	for i, b := range ch.buttons {
		on := ch.values[i] == v
		fill := pal.Button
		if on {
			fill = pal.Selected
		}
		br := boundsIn(t, p, b)
		requireFill(t, c, "segment "+ch.values[i]+" fill", desktop.Point{X: br.X + 4, Y: br.Y + br.H/2}, fill)
		mark := strongest(t, c, boundsIn(t, p, ch.marks[i]), rgba(fill))
		switch {
		case on && mark < 3:
			t.Errorf("segment %q mark reaches %.2f:1 on the selected fill, want 3", ch.values[i], mark)
		case !on && mark > 1.1:
			t.Errorf("segment %q is not pressed but its mark slot shows ink (%.2f:1)", ch.values[i], mark)
		}
	}
}

// buttonContrast is the strongest contrast the button's label ink reaches against the
// button's own fill, sampled inside its left padding.
func buttonContrast(t *testing.T, c desktop.Capture, p *Page, b *gtk.Button) float64 {
	t.Helper()
	l, ok := b.Child().(*gtk.Label)
	if !ok {
		t.Fatalf("button content is %T, want a label", b.Child())
	}
	br := boundsIn(t, p, b)
	fill := pixelAt(t, c, desktop.Point{X: br.X + 3, Y: br.Y + br.H/2})
	return strongest(t, c, boundsIn(t, p, l), fill)
}

// requireButton: the button is enabled or disabled as stated, and in either state its
// label reaches 4.5:1 on its own fill.
func requireButton(t *testing.T, c desktop.Capture, p *Page, what string, b *gtk.Button, enabled bool) {
	t.Helper()
	if b.IsSensitive() != enabled {
		t.Fatalf("%s: enabled %v, want %v", what, b.IsSensitive(), enabled)
	}
	got := buttonContrast(t, c, p, b)
	t.Logf("%s label %.2f:1 on its fill", what, got)
	if got < 4.5 {
		t.Errorf("%s label reaches %.2f:1 on its fill, want 4.5", what, got)
	}
}
