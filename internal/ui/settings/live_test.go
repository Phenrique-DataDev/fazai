//go:build linux

package settings

import (
	"errors"
	"image/color"
	"reflect"
	"strings"
	"testing"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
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

// pickerCtl counts model requests and holds every answer: the test publishes each EvModels
// itself, so loading, retry, paging and out-of-band agent answers are exact.
type pickerCtl struct {
	*stubCtl
	requests []core.AgentKind
}

func newPickerCtl(t *testing.T, set core.Settings) *pickerCtl {
	t.Helper()
	return &pickerCtl{stubCtl: newStub(t, set)}
}

func (c *pickerCtl) ListModels(agent core.AgentKind) {
	c.requests = append(c.requests, agent)
}

func applyModels(p *Page, agent core.AgentKind, err string, models ...core.ModelInfo) {
	list := core.ModelList{Agent: agent, Models: models, Err: err}
	p.Apply(core.Event{Kind: core.EvModels, Models: &list})
}

func claudeModels() []core.ModelInfo {
	return []core.ModelInfo{
		{ID: "opus", Name: "Opus", Default: true},
		{ID: "sonnet", Name: "Sonnet"},
		{ID: "haiku", Name: "Haiku"},
	}
}

// TestLiveSettings drives the real page through its widgets in the private sway of
// live-outputs.sh settings: hydration without a write, select on press (gesture signal) and
// by keyboard with exactly one segment pressed, a refused draft kept across a
// reopen, a refused controller write, the retry applying once, overlay and HUD edge saved
// with Enter, the Setup link, notices, a Yolo save refused during a turn, a 540 wide page
// under a very long notice and the close. Frames are captured across both appearances, each
// with positive pixel checks; every other state is asserted on widgets.
func TestLiveSettings(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)

	base := core.DefaultSettings()
	base.Effort = "high"
	base.Language = "pt-BR"
	base.SpeakReplies = true
	ctl := newPickerCtl(t, base)
	var log appliedLog
	setups := 0
	p := New(ctl, w.Post, log.fn, func() { setups++ })
	t.Cleanup(p.Close)
	p.Open()
	if len(ctl.requests) != 1 || ctl.requests[0] != core.AgentClaude {
		t.Fatalf("opening requested models %v, want once for Claude", ctl.requests)
	}
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)
	applyModels(p, core.AgentClaude, "", claudeModels()...)
	w.Settle()
	requireRowCount(t, p, len(claudeModels()))

	// The returned models are not hidden behind a collapsed scroll viewport: the default
	// model and a complete named option are visible before any scrolling.
	requirePickerViewportShowsOption(t, w, p)

	// ---- hydrated, nothing written ----
	if ctl.updates != 0 || len(log.got) != 0 {
		t.Fatalf("load wrote: %d updates, %d applied", ctl.updates, len(log.got))
	}
	if p.picker.search.Text() != "" || p.language.Text() != "pt-BR" || p.followUp.Text() != "3m0s" {
		t.Errorf("search and entries %q %q %q, want \"\" pt-BR 3m0s", p.picker.search.Text(), p.language.Text(), p.followUp.Text())
	}
	requirePressed(t, "agent", p.agent, string(core.AgentClaude))
	requireModelPressed(t, p, "")
	requirePressed(t, "effort", p.effort, "high")
	requirePressed(t, "approvals", p.approvals, string(core.ApproveConsequential))
	requireChoiceValues(t, p.approvals,
		string(core.ApproveConsequential), string(core.ApproveEverything), string(core.ApproveNothing), string(core.ApproveYolo))
	if p.approvalWarning.Visible() {
		t.Error("the Yolo warning is visible before Yolo is chosen")
	}
	for i, b := range p.approvals.buttons {
		if !gtk.TestAccessibleHasProperty(b, gtk.AccessiblePropertyLabel) ||
			!gtk.TestAccessibleHasProperty(b, gtk.AccessiblePropertyDescription) {
			t.Errorf("approval segment %q is missing an accessible label or description", p.approvals.values[i])
		}
		if !gtk.TestAccessibleHasState(b, gtk.AccessibleStatePressed) {
			t.Errorf("approval segment %q does not expose its pressed state", p.approvals.values[i])
		}
	}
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

	agentChoice := &segment(t, p.agent, string(core.AgentClaude)).Button
	effortChoice := &segment(t, p.effort, "high").Button
	optionRow := p.picker.rows[0]
	requireInside(t, p, "agent selector", agentChoice, p.scroll)
	requireInside(t, p, "default option", p.picker.defaultRow.btn, p.scroll, p.picker.scroll)
	requireInside(t, p, "named option", optionRow.btn, p.scroll, p.picker.scroll)
	c := w.Capture("settings-dark")
	requireFill(t, c, "panel margin", panelPoint(p), style.Dark.Panel)
	requireSegment(t, c, p, p.agent, string(core.AgentClaude), style.Dark)
	requireText(t, c, p, "named model option", optionRow.title, style.Dark.Base)
	requireButton(t, c, p, "disabled Save", p.save, false) // clean: both disabled
	requireButton(t, c, p, "disabled Discard", p.discard, false)
	requireMarkContrast(t, c, p, p.picker.defaultRow, style.Dark.Selected)
	// Fitting the agent selector and the effort row in one 500-tall scene is impossible once
	// the model list shows rows; scroll to the effort segment and prove it in its own frame.
	scrollIntoView(t, w, p, effortChoice)
	requireInside(t, p, "effort segment", effortChoice, p.scroll)
	c = w.Capture("settings-effort-dark")
	requireSegment(t, c, p, p.effort, "high", style.Dark)

	// ---- segments by keyboard: a repeat keeps the one pressed, a switch moves it ----
	every := string(core.ApproveEverything)
	commandsOnly := string(core.ApproveNothing)
	yolo := string(core.ApproveYolo)
	press(t, w, "approvals every change", p.approvals, every)
	requirePressed(t, "approvals", p.approvals, every)
	press(t, w, "approvals every change again", p.approvals, every)
	requirePressed(t, "approvals after a repeat", p.approvals, every)
	if p.st.form.Approvals != core.ApproveEverything || !p.save.Sensitive() {
		t.Errorf("approvals draft %q, Save on %v", p.st.form.Approvals, p.save.Sensitive())
	}
	press(t, w, "approvals commands only", p.approvals, commandsOnly)
	requirePressed(t, "approvals commands only", p.approvals, commandsOnly)
	if p.approvalWarning.Visible() {
		t.Error("Commands only shows the Yolo warning even though shell commands still ask")
	}

	yoloButton := tabToSegment(t, p, p.approvals, yolo)
	activate(t, w, "activate the tabbed Yolo segment", &yoloButton.Button)
	requirePressed(t, "approvals yolo", p.approvals, yolo)
	if got := copybook.Text(copybook.SettingsYoloWarning); !p.approvalWarning.Visible() || p.approvalWarning.Text() != got {
		t.Errorf("Yolo warning visible %v text %q, want %q", p.approvalWarning.Visible(), p.approvalWarning.Text(), got)
	}
	if got := ctl.Controller.Settings().Approvals; got != core.ApproveConsequential {
		t.Errorf("the Yolo draft changed live approvals to %q before Save", got)
	}
	if len(log.got) != 0 {
		t.Errorf("the Yolo draft applied %d times before Save", len(log.got))
	}
	if !p.takeover.Active() || !p.st.form.NeedTakeover || !ctl.Controller.Settings().NeedTakeover {
		t.Error("choosing Yolo changed takeover detection")
	}
	activate(t, w, "activate the pressed Yolo segment again", &yoloButton.Button)
	requirePressed(t, "approvals yolo after a repeat", p.approvals, yolo)
	scrollIntoView(t, w, p, &yoloButton.Button, p.approvalWarning)
	c = w.Capture("settings-yolo-dark")
	requireSegment(t, c, p, p.approvals, yolo, style.Dark)
	requireText(t, c, p, "dark Yolo warning", p.approvalWarning, style.Dark.Base)

	for _, v := range []string{"low", "medium", "", "max", "max", "high"} {
		press(t, w, "effort "+v, p.effort, v)
		requirePressed(t, "effort", p.effort, v)
	}
	press(t, w, "approvals back", p.approvals, string(core.ApproveConsequential))
	requirePressed(t, "approvals back", p.approvals, string(core.ApproveConsequential))
	if p.approvalWarning.Visible() {
		t.Error("returning to consequential kept the Yolo warning")
	}
	if p.save.Sensitive() || p.discard.Sensitive() || ctl.updates != 0 {
		t.Errorf("choices pressed back to the snapshot: Save %v Discard %v updates %d",
			p.save.Sensitive(), p.discard.Sensitive(), ctl.updates)
	}

	// ---- a refused draft ----
	p.followUp.SetText("soon")
	press(t, w, "effort max", p.effort, "max")
	if !p.save.Sensitive() || !p.discard.Sensitive() {
		t.Fatal("an edit did not offer Save")
	}
	activate(t, w, "save the refused draft", p.save)
	if !p.failure.Visible() {
		t.Fatal("the refused save is not shown")
	}
	if ctl.updates != 0 {
		t.Fatalf("an invalid duration reached UpdateSettings %d times", ctl.updates)
	}
	if got := p.failure.Text(); !strings.Contains(got, "follow-up duration") {
		t.Errorf("failure %q, want the duration error after our sentence", got)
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
	if p.followUp.Text() != "soon" || !p.failure.Visible() || !p.notice.Visible() {
		t.Fatalf("reopen lost work: follow-up %q failure %v notice %v", p.followUp.Text(), p.failure.Visible(), p.notice.Visible())
	}
	requirePressed(t, "effort after reopen", p.effort, "max")

	// ---- edited back to the snapshot: the refusal goes with the drafts ----
	p.followUp.SetText(base.ContinueWithin.String())
	press(t, w, "effort back", p.effort, "high")
	if p.failure.Visible() || p.save.Sensitive() || p.discard.Sensitive() {
		t.Errorf("clean form: failure %v Save %v Discard %v", p.failure.Visible(), p.save.Sensitive(), p.discard.Sensitive())
	}
	press(t, w, "effort max again", p.effort, "max")

	// ---- a refused write, then the retry ----
	selectModel(t, w, p, "sonnet")
	ctl.fail = errors.New("settings are locked")
	p.followUp.Emit("activate") // Enter in the field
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
	want.Model = "sonnet"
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
	requireInside(t, p, "bottom HUD edge", &segment(t, p.edge, "bottom").Button, p.scroll)
	requireInside(t, p, "Setup hint", p.setupHint, p.scroll)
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
	if !p.failure.Visible() || !strings.Contains(p.failure.Text(), "follow-up duration") {
		t.Fatalf("refusal evidence missing: visible %v text %q", p.failure.Visible(), p.failure.Text())
	}
	// The picker makes the Agent card taller than the 500-tall window at the top of the
	// scroller; bring the effort segment into view by its actual GTK bounds before
	// measuring it. The header, refusal strip and panel margin stay fixed in view.
	scrollIntoView(t, w, p, &segment(t, p.effort, "max").Button)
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

	// ---- Yolo changes live approvals only through a successful Save ----
	press(t, w, "approvals yolo for save", p.approvals, yolo)
	requirePressed(t, "approvals yolo for save", p.approvals, yolo)
	if got := ctl.Controller.Settings().Approvals; got != core.ApproveConsequential {
		t.Fatalf("the second Yolo draft changed live approvals to %q before Save", got)
	}
	beforeRefusals := ctl.updates
	requireYoloRefusal(t, w, p, ctl, &log)
	updates := ctl.updates           // before the retry
	if updates != beforeRefusals+3 { // English, pt-BR and de-DE
		t.Fatalf("the refused Yolo saves made %d attempts, want 3", updates-beforeRefusals)
	}
	applied := len(log.got)
	activate(t, w, "save Yolo", p.save)
	if ctl.updates != updates+1 {
		t.Fatalf("saving Yolo made %d updates, want %d", ctl.updates, updates+1)
	}
	stored := ctl.Controller.Settings()
	if stored.Approvals != core.ApproveYolo {
		t.Errorf("saved approvals %q, want yolo", stored.Approvals)
	}
	if !stored.NeedTakeover || !p.takeover.Active() || !p.st.form.NeedTakeover {
		t.Error("saving Yolo changed takeover detection")
	}
	if len(log.got) != applied+1 || log.got[len(log.got)-1].Approvals != core.ApproveYolo {
		t.Errorf("Yolo applied %d entries total, want one new yolo entry", len(log.got))
	}
	if !p.status.Visible() || p.failure.Visible() || p.save.Sensitive() || p.st.dirty() {
		t.Errorf("after saving Yolo: Applied %v failure %v Save %v dirty %v",
			p.status.Visible(), p.failure.Visible(), p.save.Sensitive(), p.st.dirty())
	}
	if !p.approvalWarning.Visible() {
		t.Error("a saved Yolo approval hid its warning")
	}
	yoloButton = segment(t, p.approvals, yolo)
	scrollIntoView(t, w, p, &yoloButton.Button, p.approvalWarning)
	c = w.Capture("settings-yolo-light")
	requireSegment(t, c, p, p.approvals, yolo, style.Light)
	requireText(t, c, p, "light Yolo warning", p.approvalWarning, style.Light.Base)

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
	requireApprovalWidths(t, p, maxPageMinW)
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
	scrollIntoView(t, w, p, &yoloButton.Button, p.approvalWarning)
	c = w.Capture("settings-yolo-540-light")
	requireSegment(t, c, p, p.approvals, yolo, style.Light)
	requireText(t, c, p, "540-wide Yolo warning", p.approvalWarning, style.Light.Base)
	scrollIntoView(t, w, p, &segment(t, p.effort, "max").Button)
	c = w.Capture("settings-narrow-light")
	requireFill(t, c, "panel margin", panelPoint(p), style.Light.Panel)
	requireSegment(t, c, p, p.effort, "max", style.Light)
	activate(t, w, "dismiss the long notice", p.dismiss)
	p.root.SetMarginEnd(0)

	// ---- notice-only updates leave unrelated widgets alone ----
	// Sentinels on widgets the notice does not own: a full repaint on EvNotice would reset
	// them, while the scoped notice update changes only the notice and strip visibility.
	p.status.SetVisible(true)
	p.save.SetSensitive(true)
	p.picker.catalogStatus.SetText("sentinel catalog")
	p.Apply(core.Event{Kind: core.EvNotice, Text: "notice A"})
	if p.noticeMsg.Text() != "notice A" || !p.notice.Visible() || !p.strips.Visible() {
		t.Errorf("notice A not shown: text %q notice %v strips %v",
			p.noticeMsg.Text(), p.notice.Visible(), p.strips.Visible())
	}
	if !p.status.Visible() || !p.save.Sensitive() {
		t.Errorf("notice update refreshed the header: Applied visible %v Save sensitive %v",
			p.status.Visible(), p.save.Sensitive())
	}
	if got := p.picker.catalogStatus.Text(); got != "sentinel catalog" {
		t.Errorf("notice update refreshed the picker status to %q", got)
	}
	if !p.dismiss.GrabFocus() {
		t.Fatal("Dismiss did not take focus")
	}
	p.Apply(core.Event{Kind: core.EvNotice, Text: "notice B"})
	if p.noticeMsg.Text() != "notice B" || !p.notice.Visible() {
		t.Errorf("notice B not shown: text %q notice %v", p.noticeMsg.Text(), p.notice.Visible())
	}
	if !p.dismiss.IsFocus() {
		t.Error("a notice text change moved focus off Dismiss")
	}
	activate(t, w, "dismiss the notice-only probe", p.dismiss)
	if p.notice.Visible() {
		t.Error("Dismiss kept the notice-only probe")
	}
	if p.dismiss.IsFocus() {
		t.Error("dismissing left focus on the hidden Dismiss button")
	}
	if f := p.root.Widget.Root().Focus(); f == nil || !gtk.BaseWidget(f).IsAncestor(p.content) {
		t.Errorf("dismissing did not hand focus back to the form (focus %T)", f)
	}
	p.render() // restore the sentinel widgets before the close checks

	// ---- close is permanent ----
	reads := ctl.reads
	p.Close()
	p.Open()
	p.Apply(core.Event{Kind: core.EvNotice, Text: "late"})
	p.setup.Activate()
	p.save.Activate()
	w.Settle()
	if ctl.reads != reads || p.notice.Visible() || setups != 1 || ctl.updates != updates+1 || len(log.got) != 3 {
		t.Errorf("closed page still works: reads %d→%d notice %v setups %d updates %d (want %d) applied %d",
			reads, ctl.reads, p.notice.Visible(), setups, ctl.updates, updates+1, len(log.got))
	}
}

// TestLiveSettingsPicker drives the agent picker itself in its own settings test process:
// a held loading answer, a pure repaint, a huge catalog in bounded pages, uninterrupted
// focus, search, cross-page keyboard movement through the list's own key controller, retry,
// per-agent status, effort hiding, discard and clean reopen, a provider/model ID save with
// health updates, a light 2x frame and a narrow frame. No desktop input is injected.
func TestLiveSettingsPicker(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)

	base := core.DefaultSettings()
	base.Model = "missing-model"
	base.Effort = "high"
	ctl := newPickerCtl(t, base)
	ctl.health = core.Health{Claude: "Claude Code isn't logged in"}
	p := New(ctl, w.Post, nil, nil)
	t.Cleanup(p.Close)
	p.Open()

	requireRequests(t, ctl, core.AgentClaude)
	if got := p.picker.catalogStatus.Text(); got != copybook.Text(copybook.SettingsModelsLoading) {
		t.Errorf("while loading, catalog status %q", got)
	}
	if got, want := p.picker.setupStatus.Text(), "Claude Code isn't logged in"; got != want {
		t.Errorf("setup status %q, want the literal health reason %q", got, want)
	}

	// A repaint is pure: even with an uncached agent and no request in flight, render
	// never asks the controller for models.
	delete(p.st.cat.pending, core.AgentClaude)
	p.render()
	requireRequests(t, ctl, core.AgentClaude)
	p.st.cat.pending[core.AgentClaude] = true
	p.render()
	if got := p.picker.catalogStatus.Text(); got != copybook.Text(copybook.SettingsModelsLoading) {
		t.Errorf("restored loading status %q", got)
	}
	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)

	huge := pickerModels(23)
	applyModels(p, core.AgentClaude, "", huge...)
	w.Settle()
	requireRequests(t, ctl, core.AgentClaude)
	requireRowCount(t, p, pickerPageSize)
	requirePickerViewportShowsOption(t, w, p)
	requireNoModelPressed(t, p) // missing-model selects no visible row
	requireSelectionSlots(t, w, p)
	if p.picker.rows[0].id != "vision-00" {
		t.Fatalf("first page starts at %q, want vision-00", p.picker.rows[0].id)
	}
	if got, want := p.picker.pageLabel.Text(), copybook.SettingsModelsPage(1, 3); got != want {
		t.Errorf("page label %q, want %q", got, want)
	}
	if got, want := p.picker.catalogStatus.Text(), copybook.SettingsModelsCount(len(huge)); got != want {
		t.Errorf("catalog status %q, want %q", got, want)
	}
	if got, want := p.picker.setupStatus.Text(), "Claude Code isn't logged in"; got != want {
		t.Errorf("catalog availability changed the setup status: %q, want %q", got, want)
	}
	if got, want := p.picker.selectionNote.Text(), copybook.SettingsModelUnavailable("missing-model"); !p.picker.selectionNote.Visible() || got != want {
		t.Errorf("unavailable note %q visible %v, want %q", got, p.picker.selectionNote.Visible(), want)
	}
	first := p.picker.rows[0]
	if !gtk.TestAccessibleHasProperty(p.picker.search, gtk.AccessiblePropertyLabel) ||
		!gtk.TestAccessibleHasProperty(p.picker.prev, gtk.AccessiblePropertyLabel) ||
		!gtk.TestAccessibleHasProperty(p.picker.next, gtk.AccessiblePropertyLabel) ||
		!gtk.TestAccessibleHasProperty(p.picker.defaultRow.btn, gtk.AccessiblePropertyLabel) ||
		!gtk.TestAccessibleHasProperty(first.btn, gtk.AccessiblePropertyLabel) {
		t.Error("picker controls are missing accessible names")
	}
	if h := p.picker.scroll.Height(); h > pickerListMaxH {
		t.Errorf("model list is %d tall, want at most %d", h, pickerListMaxH)
	}
	scrollIntoView(t, w, p, p.picker.setupStatus, p.picker.catalogStatus)
	requireInside(t, p, "dark default row", p.picker.defaultRow.btn, p.scroll, p.picker.scroll)
	c := w.Capture("settings-picker-dark")
	requireText(t, c, p, "picker setup status", p.picker.setupStatus, style.Dark.Base)
	requireText(t, c, p, "picker catalog status", p.picker.catalogStatus, style.Dark.Base)

	// A catalog that shrinks while the selection has no listed ID still clamps paging into
	// the new page range instead of keeping a stale page index.
	activate(t, w, "next model page", p.picker.next)
	activate(t, w, "next model page", p.picker.next)
	if p.picker.page != 2 {
		t.Fatalf("paging before the catalog shrink left page %d, want 2", p.picker.page)
	}
	small := pickerModels(3)
	p.st.cat.pending[core.AgentClaude] = true
	applyModels(p, core.AgentClaude, "", small...)
	w.Settle()
	if p.picker.page != 0 {
		t.Errorf("catalog shrink kept stale page %d, want clamped 0", p.picker.page)
	}
	requireRowCount(t, p, len(small))
	if got, want := p.picker.pageLabel.Text(), copybook.SettingsModelsPage(1, 1); got != want {
		t.Errorf("shrunk catalog page label %q, want %q", got, want)
	}
	// An empty returned list still offers the default row with no nil-widget panic.
	p.st.cat.pending[core.AgentClaude] = true
	applyModels(p, core.AgentClaude, "")
	w.Settle()
	requireRowCount(t, p, 0)
	if got := p.picker.catalogStatus.Text(); got != copybook.Text(copybook.SettingsModelsNone) {
		t.Errorf("empty catalog status %q, want %q", got, copybook.Text(copybook.SettingsModelsNone))
	}
	requirePickerViewportShowsOption(t, w, p)
	p.st.cat.pending[core.AgentClaude] = true
	applyModels(p, core.AgentClaude, "", huge...)
	w.Settle()
	if p.picker.page != 0 {
		t.Errorf("restored catalog page %d, want 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if got, want := p.picker.catalogStatus.Text(), copybook.SettingsModelsCount(len(huge)); got != want {
		t.Errorf("restored catalog status %q, want %q", got, want)
	}

	// A saved model absent from the returned vision list stays until another choice; picking
	// a listed row replaces it by ID, enables Save, reuses the row widget and keeps focus.
	row := modelRow(t, p, "vision-02")
	if !row.btn.GrabFocus() {
		t.Fatal("the vision-02 row did not take focus")
	}
	activate(t, w, "select the focused vision-02 row", &row.btn.Button)
	if p.st.form.Model != "vision-02" || !p.save.Sensitive() {
		t.Fatalf("selected model %q, Save on %v", p.st.form.Model, p.save.Sensitive())
	}
	if got := modelRow(t, p, "vision-02"); got != row {
		t.Error("selecting recreated the row widget")
	}
	if !row.btn.IsFocus() {
		t.Error("selecting the row moved focus off it")
	}
	if p.picker.selectionNote.Visible() {
		t.Error("a listed selection kept the unavailable note")
	}
	requireModelPressed(t, p, "vision-02")
	requireSelectionSlots(t, w, p)
	// Re-pressing the selected toggle leaves the ID, pressed state and mark in place.
	activate(t, w, "re-press the selected vision-02 row", &row.btn.Button)
	if p.st.form.Model != "vision-02" {
		t.Errorf("re-pressing the selected row changed model to %q", p.st.form.Model)
	}
	requireModelPressed(t, p, "vision-02")

	// A repaint and an unrelated health update leave the rows and focus alone.
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: "Hex isn't running", Claude: "Claude Code isn't logged in"}})
	if got := p.setupHint.Text(); got != "Hex isn't running" {
		t.Errorf("setup hint %q, want the Hex status", got)
	}
	if got := modelRow(t, p, "vision-02"); got != row {
		t.Error("an unrelated health update recreated the selected row")
	}
	if !row.btn.IsFocus() {
		t.Error("an unrelated health update moved focus off the row")
	}
	p.render()
	if got := modelRow(t, p, "vision-02"); got != row || !row.btn.IsFocus() {
		t.Error("a repaint replaced the selected row or moved focus")
	}
	pageBefore, viewBefore := p.picker.page, p.picker.view
	p.st.form.Model = "vision-03"
	p.render()
	if p.picker.page != pageBefore || !reflect.DeepEqual(p.picker.view, viewBefore) {
		t.Error("a pure repaint rewrote the picker page or cached view")
	}
	requireModelPressed(t, p, "vision-02")
	p.st.form.Model = "vision-02"

	// Paint reads cached widget values only: cached picker data that diverges without an
	// event-time row sync must not be reconciled by a repaint. Row widgets, their list order
	// and the cached page label stay untouched until the event path syncs them.
	listBefore := modelListChildren(p)
	rowsBefore := append([]*modelPickerRow(nil), p.picker.rows...)
	labelBefore := p.picker.pageLabel.Text()
	p.picker.page = 1
	p.render()
	if got := modelListChildren(p); len(got) != len(listBefore) {
		t.Errorf("a pure repaint changed the model list children %d→%d", len(listBefore), len(got))
	} else {
		for i := range listBefore {
			if got[i] != listBefore[i] {
				t.Errorf("a pure repaint rebuilt model list child %d", i)
				break
			}
		}
	}
	if len(p.picker.rows) != len(rowsBefore) {
		t.Errorf("a pure repaint changed picker rows %d→%d", len(rowsBefore), len(p.picker.rows))
	} else {
		for i := range rowsBefore {
			if p.picker.rows[i] != rowsBefore[i] {
				t.Errorf("a pure repaint replaced picker row widget %d", i)
				break
			}
		}
	}
	if got := p.picker.pageLabel.Text(); got != labelBefore {
		t.Errorf("a pure repaint rewrote the page label %q, want cached %q", got, labelBefore)
	}
	p.picker.page = 0
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Claude: "Claude Code isn't logged in"}})
	requireRequests(t, ctl, core.AgentClaude)

	// Search narrows the cached catalog, resets to page one and never creates extra rows.
	p.picker.search.SetText("vision-1")
	w.Settle()
	if got := p.st.catalogView(p.st.agent()).Query; got != "vision-1" {
		t.Fatalf("model query %q, want vision-1", got)
	}
	requireRowCount(t, p, pickerPageSize)
	requireModelMarks(t, p)
	if p.picker.rows[0].id != "vision-10" {
		t.Errorf("search page rows %v, want first vision-10", pickerRowIDs(p))
	}
	if got, want := p.picker.pageLabel.Text(), copybook.SettingsModelsPage(1, 2); got != want {
		t.Errorf("search page label %q, want %q", got, want)
	}

	p.picker.search.SetText("zzzz")
	w.Settle()
	requireRowCount(t, p, 0)
	requireModelMarks(t, p)
	if !p.picker.matchNote.Visible() {
		t.Error("a no-match search hid its note")
	}
	if got := p.picker.selectionNote.Text(); !p.picker.selectionNote.Visible() || got != copybook.Text(copybook.SettingsModelHiddenBySearch) {
		t.Errorf("filtered selection note %q visible %v", got, p.picker.selectionNote.Visible())
	}
	if p.st.form.Model != "vision-02" {
		t.Errorf("a search changed the selected model to %q", p.st.form.Model)
	}

	p.picker.search.SetText("")
	w.Settle()
	requireRowCount(t, p, pickerPageSize)
	if p.picker.page != 0 {
		t.Fatalf("cleared search left page %d, want 0", p.picker.page)
	}
	requireModelPressed(t, p, "vision-02")
	requireRequests(t, ctl, core.AgentClaude)

	// Arrow keys cross page boundaries without losing the ID selection; Home/End and Page
	// Up/Down cover the whole filtered list while only pickerPageSize rows exist at once.
	lastRow := p.picker.rows[pickerPageSize-1]
	if !lastRow.btn.GrabFocus() {
		t.Fatal("the last visible model row did not take focus")
	}
	pickerDispatchKey(t, p, gdk.KEY_Down, 0)
	if p.picker.page != 1 {
		t.Fatalf("Down at the page end went to page %d, want 1", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	requireModelMarks(t, p)
	if !p.picker.rows[0].btn.IsFocus() {
		t.Error("Down at the page end did not focus the first row of the next page")
	}
	pickerDispatchKey(t, p, gdk.KEY_Up, 0)
	if p.picker.page != 0 {
		t.Fatalf("Up at the page start went to page %d, want 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if !p.picker.rows[pickerPageSize-1].btn.IsFocus() {
		t.Error("Up at the page start did not focus the last row of the previous page")
	}
	requireModelPressed(t, p, "vision-02")
	pickerDispatchKey(t, p, gdk.KEY_End, 0)
	if p.picker.page != 2 {
		t.Fatalf("End went to page %d, want the last page 2", p.picker.page)
	}
	requireRowCount(t, p, 7)
	requireModelMarks(t, p)
	if !p.picker.rows[6].btn.IsFocus() {
		t.Error("End did not focus the last row")
	}
	pickerDispatchKey(t, p, gdk.KEY_Home, 0)
	if p.picker.page != 0 {
		t.Fatalf("Home went to page %d, want 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if !p.picker.rows[0].btn.IsFocus() {
		t.Error("Home did not focus the first row")
	}
	firstRow, secondRow := p.picker.rows[0], p.picker.rows[1]
	keysView := p.picker.view
	keysLabel := p.picker.pageLabel.Text()
	keysRows := modelListChildren(p)
	pickerDispatchKey(t, p, gdk.KEY_Down, 0)
	if p.picker.page != 0 {
		t.Fatalf("within-page Down went to page %d, want 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if p.picker.rows[0] != firstRow || p.picker.rows[1] != secondRow || !secondRow.btn.IsFocus() {
		t.Error("within-page Down moved more than focus")
	}
	if !reflect.DeepEqual(p.picker.view, keysView) || p.picker.pageLabel.Text() != keysLabel {
		t.Error("within-page Down rewrote cached view or page label")
	}
	if got := modelListChildren(p); len(got) != len(keysRows) {
		t.Errorf("within-page Down changed list children %d→%d", len(keysRows), len(got))
	} else {
		for i := range keysRows {
			if got[i] != keysRows[i] {
				t.Errorf("within-page Down recreated list child %d", i)
				break
			}
		}
	}
	pickerDispatchKey(t, p, gdk.KEY_Up, 0)
	if p.picker.page != 0 {
		t.Fatalf("within-page Up went to page %d, want 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if p.picker.rows[0] != firstRow || p.picker.rows[1] != secondRow || !firstRow.btn.IsFocus() {
		t.Error("within-page Up moved more than focus")
	}
	if !reflect.DeepEqual(p.picker.view, keysView) || p.picker.pageLabel.Text() != keysLabel {
		t.Error("within-page Up rewrote cached view or page label")
	}
	pickerDispatchKey(t, p, gdk.KEY_Page_Down, 0)
	if p.picker.page != 1 {
		t.Fatalf("Page Down went to page %d, want 1", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if !p.picker.rows[0].btn.IsFocus() {
		t.Error("Page Down did not keep the row position on the next page")
	}
	requireModelMarks(t, p)
	pickerDispatchKey(t, p, gdk.KEY_Page_Up, 0)
	if p.picker.page != 0 {
		t.Fatalf("Page Up went to page %d, want 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if !p.picker.rows[0].btn.IsFocus() {
		t.Error("Page Up did not keep the row position on the previous page")
	}
	requireModelPressed(t, p, "vision-02")
	pickerDispatchKey(t, p, gdk.KEY_Down, gdk.ShiftMask)
	if p.picker.key(gdk.KEY_Down, gdk.ShiftMask) {
		t.Error("Shift+Down was consumed by the picker")
	}
	if p.picker.page != 0 {
		t.Errorf("Shift+Down moved the picker to page %d", p.picker.page)
	}
	if p.st.form.Model != "vision-02" {
		t.Errorf("keyboard paging changed the selected model to %q", p.st.form.Model)
	}
	requireModelPressed(t, p, "vision-02")

	// The paging buttons are keyboard-accessible controls; a boundary never leaves focus on
	// a button it just disabled. Focus on the Next button is recorded before sensitivity
	// changes and moved to the first row of the last page.
	if !p.picker.next.GrabFocus() {
		t.Fatal("the Next button did not take focus")
	}
	for i := 0; p.picker.page < 2; i++ {
		if i >= 3 {
			t.Fatalf("Next did not reach the last page: still page %d", p.picker.page)
		}
		activate(t, w, "next model page", p.picker.next)
	}
	requireRowCount(t, p, 7)
	requireModelMarks(t, p)
	if p.picker.next.Sensitive() || p.picker.next.IsFocus() {
		t.Errorf("at the last page Next sensitive %v focused %v", p.picker.next.Sensitive(), p.picker.next.IsFocus())
	}
	if !p.picker.rows[0].btn.IsFocus() {
		t.Error("the last Next left focus off the first row of the last page")
	}
	activate(t, w, "previous model page", p.picker.prev)
	if p.picker.page != 1 {
		t.Errorf("Previous went to page %d, want 1", p.picker.page)
	}
	pickerDispatchKey(t, p, gdk.KEY_Home, 0)
	if p.picker.page != 0 {
		t.Errorf("Home after Previous left page %d, want page 0", p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	if !p.picker.rows[0].btn.IsFocus() {
		t.Error("Home after Previous did not focus the first row")
	}
	requireModelPressed(t, p, "vision-02")

	// A draft agent is separate from the saved agent's setup check, and a real agent switch
	// clears the stored query and the search field.
	p.picker.search.SetText("vision-1")
	w.Settle()
	if got := p.st.catalogView(core.AgentClaude).Query; got != "vision-1" {
		t.Fatalf("query before agent switch %q, want vision-1", got)
	}
	requireRowCount(t, p, pickerPageSize)
	press(t, w, "Codex agent", p.agent, string(core.AgentCodex))
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex)
	if p.picker.search.Text() != "" || p.st.catalogView(core.AgentCodex).Query != "" {
		t.Errorf("agent switch kept search %q (state %q), want cleared",
			p.picker.search.Text(), p.st.catalogView(core.AgentCodex).Query)
	}
	requireRowCount(t, p, 0)
	if got := p.picker.setupStatus.Text(); got != copybook.Text(copybook.SettingsSetupSavedOnly) {
		t.Errorf("unsaved draft setup status %q", got)
	}
	if !p.effortRow.Visible() {
		t.Error("Codex hid the effort row")
	}
	applyModels(p, core.AgentCodex, "codex isn't installed")
	if got, want := p.picker.catalogStatus.Text(), copybook.SettingsModelsFailed("codex isn't installed"); got != want {
		t.Errorf("Codex catalog failure %q, want %q", got, want)
	}
	if got := p.picker.setupStatus.Text(); got != copybook.Text(copybook.SettingsSetupSavedOnly) {
		t.Errorf("Codex catalog failure changed setup status to %q", got)
	}
	if !p.picker.retry.Visible() {
		t.Fatal("a catalog failure does not offer retry")
	}
	activate(t, w, "retry the Codex model list", p.picker.retry)
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex)
	p.render()
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex)
	if got := p.picker.catalogStatus.Text(); got != copybook.Text(copybook.SettingsModelsLoading) {
		t.Errorf("after retry catalog status %q, want loading", got)
	}
	applyModels(p, core.AgentCodex, "", core.ModelInfo{ID: "gpt-vision", Name: "GPT Vision", Default: true})
	requireRowCount(t, p, 1)
	requireModelPressed(t, p, "")
	if got, want := p.picker.catalogStatus.Text(), copybook.SettingsModelsCount(1); got != want {
		t.Errorf("Codex catalog status %q, want %q", got, want)
	}

	// OpenCode has no effort control; a focused effort segment hands focus to the agent
	// choice when the row hides, and the value comes back with Claude.
	if !segment(t, p.effort, "high").GrabFocus() {
		t.Fatal("the effort segment did not take focus")
	}
	press(t, w, "OpenCode agent", p.agent, string(core.AgentOpenCode))
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex, core.AgentOpenCode)
	if p.effortRow.Visible() || p.effortSep.Visible() {
		t.Error("OpenCode left the effort row or its separator visible")
	}
	if !p.agent.buttons[0].IsFocus() {
		t.Error("hiding the focused effort row did not hand focus to the agent choice")
	}
	requireRowCount(t, p, 0)
	if got := p.picker.catalogStatus.Text(); got != copybook.Text(copybook.SettingsModelsLoading) {
		t.Errorf("OpenCode loading status %q", got)
	}
	opencode := []core.ModelInfo{
		{ID: "openai/gpt-6-astra", Name: "GPT-6 Astra"},
		{ID: "kimi-code-plan-global/k3.1-pro", Name: "Kimi K3.1 Pro"},
	}
	applyModels(p, core.AgentOpenCode, "", opencode...)
	requireRowCount(t, p, len(opencode))
	requireModelPressed(t, p, "")
	press(t, w, "Claude agent again", p.agent, string(core.AgentClaude))
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex, core.AgentOpenCode)
	if !p.effortRow.Visible() || !p.effortSep.Visible() {
		t.Error("Claude did not restore the effort row and separator")
	}
	requirePressed(t, "effort preserved", p.effort, "high")
	requireRowCount(t, p, pickerPageSize)
	requireModelPressed(t, p, "")
	if p.picker.search.Text() != "" {
		t.Errorf("returning to Claude kept search %q, want empty", p.picker.search.Text())
	}

	// Discard returns the draft to the saved missing-model selection without writing
	// anything; a clean reopen then neither rebases a draft nor asks for a cached catalog.
	activate(t, w, "discard the picker draft", p.discard)
	if p.st.dirty() || p.save.Sensitive() || p.discard.Sensitive() {
		t.Fatalf("after discard: dirty %v Save %v Discard %v",
			p.st.dirty(), p.save.Sensitive(), p.discard.Sensitive())
	}
	if p.st.form.Agent != core.AgentClaude || p.st.form.Model != base.Model {
		t.Fatalf("discard left agent %q model %q, want Claude %q", p.st.form.Agent, p.st.form.Model, base.Model)
	}
	requireRowCount(t, p, pickerPageSize)
	if note := p.picker.selectionNote; !note.Visible() || note.Text() != copybook.SettingsModelUnavailable(base.Model) {
		t.Errorf("discarded missing model note %q visible %v", note.Text(), note.Visible())
	}
	requireNoModelPressed(t, p)
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex, core.AgentOpenCode)

	p.Open()
	w.Settle()
	if p.st.dirty() || p.save.Sensitive() {
		t.Fatalf("clean reopen dirtied the form: dirty %v Save %v", p.st.dirty(), p.save.Sensitive())
	}
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex, core.AgentOpenCode)
	if p.picker.search.Text() != "" || p.picker.page != 0 {
		t.Errorf("clean reopen picker query %q page %d", p.picker.search.Text(), p.picker.page)
	}
	requireRowCount(t, p, pickerPageSize)
	requireNoModelPressed(t, p)

	// At the window's narrowest width the bounded picker still fits and scrolls inside its
	// cap; every model row stays inside the page horizontally.
	p.root.SetMarginEnd(p.root.Width() - maxPageMinW)
	w.Settle()
	if p.root.Width() != maxPageMinW {
		t.Fatalf("narrow page is %d wide, want %d", p.root.Width(), maxPageMinW)
	}
	requireRowCount(t, p, pickerPageSize)
	if h := p.picker.scroll.Height(); h > pickerListMaxH {
		t.Errorf("narrow model list is %d tall, want at most %d", h, pickerListMaxH)
	}
	rb := boundsIn(t, p, p.root)
	pb := boundsIn(t, p, p.picker.box)
	if pb.X < rb.X || pb.X+pb.W > rb.X+rb.W+0.5 {
		t.Errorf("narrow picker box %+v overflows page %+v", pb, rb)
	}
	for _, r := range append([]*modelPickerRow{p.picker.defaultRow}, p.picker.rows...) {
		b := boundsIn(t, p, r.btn)
		if b.X < rb.X || b.X+b.W > rb.X+rb.W+0.5 {
			t.Errorf("narrow model row %q %+v overflows page %+v", r.id, b, rb)
		}
	}
	scrollIntoView(t, w, p, p.picker.setupStatus, p.picker.catalogStatus)
	requirePickerViewportShowsOption(t, w, p)
	requireSelectionSlots(t, w, p)
	c = w.Capture("settings-picker-narrow-dark")
	requireText(t, c, p, "narrow picker setup status", p.picker.setupStatus, style.Dark.Base)
	requireText(t, c, p, "narrow picker catalog status", p.picker.catalogStatus, style.Dark.Base)
	p.root.SetMarginEnd(0)
	w.Settle()

	// Save a real provider/model ID for OpenCode (cached, so no new request). The saved
	// agent changes, so its setup line waits for a fresh health report, shown literally
	// whether it is a diagnosis or an in-progress notice.
	press(t, w, "OpenCode for the provider model", p.agent, string(core.AgentOpenCode))
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex, core.AgentOpenCode)
	if p.effortRow.Visible() || p.effortSep.Visible() {
		t.Error("OpenCode left the effort row visible before saving")
	}
	requireRowCount(t, p, len(opencode))
	provider := "openai/gpt-6-astra"
	selectModel(t, w, p, provider)
	if p.st.form.Agent != core.AgentOpenCode || p.st.form.Model != provider {
		t.Fatalf("draft agent %q model %q, want OpenCode %q", p.st.form.Agent, p.st.form.Model, provider)
	}
	if !p.save.Sensitive() {
		t.Fatal("a provider/model selection did not offer Save")
	}
	updates := ctl.updates
	activate(t, w, "save the provider model", p.save)
	if ctl.updates != updates+1 {
		t.Fatalf("save made %d updates, want %d", ctl.updates, updates+1)
	}
	stored := ctl.Controller.Settings()
	if stored.Agent != core.AgentOpenCode || stored.Model != provider || stored.Model == "" || stored.Effort != "high" {
		t.Errorf("saved settings %+v, want OpenCode model %q with effort preserved", stored, provider)
	}
	if !p.status.Visible() || p.save.Sensitive() || p.failure.Visible() || p.st.dirty() {
		t.Errorf("after save: status %v Save %v failure %v dirty %v",
			p.status.Visible(), p.save.Sensitive(), p.failure.Visible(), p.st.dirty())
	}
	if got := p.picker.setupStatus.Text(); got != copybook.Text(copybook.SettingsSetupUnchecked) {
		t.Errorf("after saving a new agent, setup status %q, want unchecked until health arrives", got)
	}
	wantCatalog := copybook.SettingsModelsCount(len(opencode))
	if got := p.picker.catalogStatus.Text(); got != wantCatalog {
		t.Errorf("catalog status %q, want %q", got, wantCatalog)
	}
	requireModelPressed(t, p, provider)

	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Claude: "Checking OpenCode…"}})
	if got := p.picker.setupStatus.Text(); got != "Checking OpenCode…" {
		t.Errorf("in-progress health shown as %q, want the literal reason", got)
	}
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Claude: "OpenCode isn't logged in"}})
	if got, want := p.picker.setupStatus.Text(), "OpenCode isn't logged in"; got != want {
		t.Errorf("setup status after health failure %q, want %q", got, want)
	}
	if got := p.picker.catalogStatus.Text(); got != wantCatalog {
		t.Errorf("health changed catalog status to %q", got)
	}
	p.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}})
	if got := p.picker.setupStatus.Text(); got != copybook.Text(copybook.SettingsSetupPassed) {
		t.Errorf("healthy setup status %q", got)
	}
	if got := p.picker.catalogStatus.Text(); got != wantCatalog {
		t.Errorf("recovered health changed catalog status to %q", got)
	}

	// The picker is sustained at 2x in both light and dark frames.
	w.Style(style.WindowCSS(true))
	w.Settle()
	scrollIntoView(t, w, p, p.picker.setupStatus, p.picker.catalogStatus)
	w.Settle()
	requireSelectionSlots(t, w, p)
	selectedRow := modelRow(t, p, provider)
	requireInside(t, p, "light selected option", selectedRow.btn, p.scroll, p.picker.scroll)
	c = w.Capture("settings-picker-light")
	requireText(t, c, p, "light picker setup status", p.picker.setupStatus, style.Light.Base)
	requireText(t, c, p, "light picker catalog status", p.picker.catalogStatus, style.Light.Base)
	requireMarkContrast(t, c, p, selectedRow, style.Light.Selected)
	requireModelPressed(t, p, provider)
	p.root.SetMarginEnd(0)

	// An external settings change can reach the controller while another field is edited
	// and before its EvSettings event. Save rebases untouched fields from it while keeping
	// the edited Language draft, then resyncs the widgets so the later echo has nothing to
	// fix.
	p.language.SetText("en-US")
	if !p.save.Sensitive() {
		t.Fatal("editing Language did not make the form dirty")
	}
	ext := ctl.Controller.Settings()
	ext.Agent = core.AgentCodex
	ext.Model = "gpt-vision"
	ext.Approvals = core.ApproveEverything
	if err := ctl.Controller.UpdateSettings(ext); err != nil {
		t.Fatal(err)
	}
	updates = ctl.updates
	activate(t, w, "save over the external change", p.save)
	if ctl.updates != updates+1 {
		t.Fatalf("rebase save made %d updates, want %d", ctl.updates, updates+1)
	}
	stored = ctl.Controller.Settings()
	if stored.Agent != core.AgentCodex || stored.Model != "gpt-vision" || stored.Approvals != core.ApproveEverything ||
		stored.Language != "en-US" || stored.Effort != "high" {
		t.Errorf("rebased save stored %+v, want Codex gpt-vision, every change, en-US and high effort", stored)
	}
	requirePressed(t, "rebased agent choice", p.agent, string(core.AgentCodex))
	requirePressed(t, "rebased approval choice", p.approvals, string(core.ApproveEverything))
	requirePressed(t, "effort after rebase", p.effort, "high")
	if got := p.language.Text(); got != "en-US" {
		t.Errorf("edited Language widget %q, want en-US", got)
	}
	if !p.effortRow.Visible() || !p.effortSep.Visible() {
		t.Error("rebasing to Codex did not show the effort row")
	}
	requireRowCount(t, p, 1)
	requireModelPressed(t, p, "gpt-vision")
	if p.st.dirty() || p.save.Sensitive() || !p.status.Visible() || p.failure.Visible() {
		t.Errorf("after rebase save: dirty %v Save %v Applied %v failure %v",
			p.st.dirty(), p.save.Sensitive(), p.status.Visible(), p.failure.Visible())
	}
	p.Apply(core.Event{Kind: core.EvSettings})
	requirePressed(t, "agent after echo", p.agent, string(core.AgentCodex))
	requirePressed(t, "approvals after echo", p.approvals, string(core.ApproveEverything))
	if got := p.language.Text(); got != "en-US" {
		t.Errorf("Language after echo %q, want en-US", got)
	}
	requireRowCount(t, p, 1)
	requireModelPressed(t, p, "gpt-vision")
	requireRequests(t, ctl, core.AgentClaude, core.AgentCodex, core.AgentCodex, core.AgentOpenCode)
}

// modelListChildren lists the native identities of the model list's direct children in
// widget-tree order. gotk4 wraps a native widget again on each FirstChild/NextSibling call,
// so wrapper addresses cannot compare tree identity.
func modelListChildren(p *Page) []uintptr {
	var out []uintptr
	for c := p.picker.list.FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
		out = append(out, coreglib.BaseObject(c).Native())
	}
	return out
}

// requireRequests asserts the exact model requests made, in order: repaints and cached
// agents never ask again.
func requireRequests(t *testing.T, ctl *pickerCtl, want ...core.AgentKind) {
	t.Helper()
	if len(ctl.requests) != len(want) {
		t.Fatalf("model requests %v, want %v", ctl.requests, want)
	}
	for i := range want {
		if ctl.requests[i] != want[i] {
			t.Fatalf("model requests %v, want %v", ctl.requests, want)
		}
	}
}

// requireRowCount guards every subsequent index into the picker's bounded page rows.
func requireRowCount(t *testing.T, p *Page, want int) {
	t.Helper()
	if len(p.picker.rows) != want {
		t.Fatalf("picker shows %d rows (%v), want %d", len(p.picker.rows), pickerRowIDs(p), want)
	}
}

// requireNoModelPressed checks the visible rows and the CLI-default row are all unpressed,
// as when the draft selection is an unavailable ID not on this page.
func requireNoModelPressed(t *testing.T, p *Page) {
	t.Helper()
	rows := append([]*modelPickerRow{p.picker.defaultRow}, p.picker.rows...)
	for _, r := range rows {
		if r.btn.Active() || r.btn.HasCSSClass(style.ClassSelected) {
			t.Errorf("model row %q: pressed %v selected class %v, want none pressed",
				r.id, r.btn.Active(), r.btn.HasCSSClass(style.ClassSelected))
		}
	}
	requireModelMarks(t, p)
}

// pickerKeyController finds the list's own EventControllerKey, the one GTK delivers
// key-pressed to for a focused model row.
func pickerKeyController(t *testing.T, p *Page) *gtk.EventControllerKey {
	t.Helper()
	ctrls := p.picker.list.ObserveControllers()
	var found *gtk.EventControllerKey
	for i := uint(0); i < ctrls.NItems(); i++ {
		obj := ctrls.Item(i)
		if obj == nil {
			continue
		}
		if k, ok := obj.Cast().(*gtk.EventControllerKey); ok {
			if found != nil {
				t.Fatal("model list has more than one key controller")
			}
			found = k
		}
	}
	if found == nil {
		t.Fatal("model list has no key controller")
	}
	return found
}

// pickerDispatchKey emits key-pressed on the picker's own controller, the handler GTK
// invokes for a focused row. gotk4's Object.Emit leaves a gboolean signal return
// uninitialized (GoValue reports glib.InvalidValue), so handling is proven through the
// observable state and focus changes after the emit; return-value checks such as modified
// chords call pk.key directly only where it has no side effects.
func pickerDispatchKey(t *testing.T, p *Page, keyval uint, mods gdk.ModifierType) {
	t.Helper()
	pickerKeyController(t, p).Emit("key-pressed", uint32(keyval), uint32(0), uint32(mods))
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

// requireYoloRefusal saves the page's Yolo draft against a controller that is working: the
// reason shows in the failure strip, the draft stays and the live settings do not move. It
// expects the light style and leaves the page in it at full width, with the draft unsaved and
// the controller accepting again, so the caller's next Save is the retry.
func requireYoloRefusal(t *testing.T, w *pagetest.Window, p *Page, ctl *pickerCtl, log *appliedLog) {
	t.Helper()
	yolo := string(core.ApproveYolo)
	button := &segment(t, p.approvals, yolo).Button
	before, applied := ctl.Controller.Settings(), len(log.got)
	refuse := func(what string, err error, text string) {
		t.Helper()
		ctl.fail = err
		updates := ctl.updates
		activate(t, w, what, p.save)
		if ctl.updates != updates+1 {
			t.Errorf("%s: %d updates, want one refused attempt", what, ctl.updates-updates)
		}
		if got, want := p.failure.Text(), copybook.SettingsSaveFailed(text); !p.failure.Visible() || got != want {
			t.Errorf("%s: failure %q visible %v, want %q", what, got, p.failure.Visible(), want)
		}
		if got := ctl.Controller.Settings(); got != before || len(log.got) != applied {
			t.Errorf("%s: live settings %+v (%d applied), want them unchanged", what, got, len(log.got)-applied)
		}
		requirePressed(t, what, p.approvals, yolo) // the draft is kept
		scrollIntoView(t, w, p, button, p.approvalWarning)
		requireInside(t, p, what+" failure line", p.failure, p.strips)
	}
	capture := func(scene string, pal style.Palette) {
		t.Helper()
		c := w.Capture(scene)
		requireText(t, c, p, scene+" failure line", p.failure, pal.Panel)
		requireSegment(t, c, p, p.approvals, yolo, pal)
		requireButton(t, c, p, scene+" Save", p.save, true)
		requireButton(t, c, p, scene+" Discard", p.discard, true)
	}

	refuse("refused Yolo", yoloRefusal{true}, copybook.Text(copybook.YoloRequiresIdle))
	capture("settings-yolo-refused-light", style.Light)
	w.Style(style.WindowCSS(false))
	w.Settle()
	capture("settings-yolo-refused-dark", style.Dark)
	w.Style(style.WindowCSS(true))
	w.Settle()

	// The copybook is English only. These translations are fixtures that arrive as literal
	// controller errors: they prove the strip fits longer text at the narrowest page.
	p.root.SetMarginEnd(p.root.Width() - maxPageMinW)
	w.Settle()
	for _, tr := range []struct{ scene, text string }{
		{"settings-yolo-refused-ptbr-540-light", "O modo Yolo só pode ser ativado quando o fazai estiver ocioso, sem nenhuma solicitação em andamento."},
		{"settings-yolo-refused-dede-540-light", "Der Yolo-Modus kann erst eingeschaltet werden, wenn fazai im Leerlauf ist und keine Anfrage mehr bearbeitet."},
	} {
		refuse(tr.scene, errors.New(tr.text), tr.text)
		if p.root.Width() != maxPageMinW {
			t.Errorf("%s: page is %d wide, want %d", tr.scene, p.root.Width(), maxPageMinW)
		}
		capture(tr.scene, style.Light)
	}
	p.root.SetMarginEnd(0)
	w.Settle()
	ctl.fail = nil
}

// press activates the segment holding v by keyboard, also when it is already pressed.
func press(t *testing.T, w *pagetest.Window, what string, c *choice, v string) {
	t.Helper()
	activate(t, w, what, &segment(t, c, v).Button)
}

// selectModel picks a visible model row like Enter or Space would and proves the press landed.
func selectModel(t *testing.T, w *pagetest.Window, p *Page, id string) {
	t.Helper()
	activate(t, w, "model "+id, &modelRow(t, p, id).btn.Button)
	requireModelPressed(t, p, id)
}

// modelRow is the visible row for id, with "" naming the always-visible CLI default row.
func modelRow(t *testing.T, p *Page, id string) *modelPickerRow {
	t.Helper()
	if id == "" {
		return p.picker.defaultRow
	}
	for _, r := range p.picker.rows {
		if r.id == id {
			return r
		}
	}
	t.Fatalf("model row %q is not on page %d: %v", id, p.picker.page, pickerRowIDs(p))
	return nil
}

// requireModelPressed: exactly the row holding id is pressed and carries the selected class.
// The ID, not the row's position, is the selection.
func requireModelPressed(t *testing.T, p *Page, id string) {
	t.Helper()
	rows := append([]*modelPickerRow{p.picker.defaultRow}, p.picker.rows...)
	seen := false
	for _, r := range rows {
		on := r.id == id
		seen = seen || on
		if r.btn.Active() != on || r.btn.HasCSSClass(style.ClassSelected) != on {
			t.Errorf("model row %q: pressed %v selected class %v, want %v", r.id, r.btn.Active(),
				r.btn.HasCSSClass(style.ClassSelected), on)
		}
	}
	if !seen {
		t.Errorf("selected model row %q is not visible on page %d: %v", id, p.picker.page, pickerRowIDs(p))
	}
	requireModelMarks(t, p)
}

// selectionMarkOf finds a row's check mark by the visible SettingsSelectedMark glyph in
// its widget descendants, without depending on any picker field holding the label.
func selectionMarkOf(r *modelPickerRow) *gtk.Label {
	want := copybook.Text(copybook.SettingsSelectedMark)
	var found *gtk.Label
	var walk func(gtk.Widgetter)
	walk = func(w gtk.Widgetter) {
		if w == nil || found != nil {
			return
		}
		if l, ok := w.(*gtk.Label); ok && l.Text() == want {
			found = l
			return
		}
		for c := gtk.BaseWidget(w).FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
			walk(c)
		}
	}
	walk(r.btn)
	return found
}

// requireModelMarks proves the visible mark is shown exactly on the selected row and
// hidden by opacity on every other visible row, including when the selected row is on
// another page or filtered out.
func requireModelMarks(t *testing.T, p *Page) {
	t.Helper()
	rows := append([]*modelPickerRow{p.picker.defaultRow}, p.picker.rows...)
	for _, r := range rows {
		on := r.id == p.picker.view.Selected
		mark := selectionMarkOf(r)
		if mark == nil {
			t.Errorf("model row %q has no %q selection mark", r.id, copybook.Text(copybook.SettingsSelectedMark))
			continue
		}
		if on {
			if mark.Opacity() != 1 {
				t.Errorf("model row %q selection mark opacity %v, want 1", r.id, mark.Opacity())
			}
		} else if mark.Opacity() != 0 {
			t.Errorf("model row %q selection mark opacity %v, want exactly 0", r.id, mark.Opacity())
		}
		if !mark.Visible() {
			t.Errorf("model row %q selection mark slot is not visible", r.id)
		}
	}
}

// requireSelectionSlots proves every visible row's mark reserves the same non-zero width,
// so selecting or paging never shifts row content.
func requireSelectionSlots(t *testing.T, w *pagetest.Window, p *Page) {
	t.Helper()
	w.Settle()
	rows := append([]*modelPickerRow{p.picker.defaultRow}, p.picker.rows...)
	slot := 0
	for i, r := range rows {
		mark := selectionMarkOf(r)
		if mark == nil {
			t.Errorf("model row %q has no %q selection mark", r.id, copybook.Text(copybook.SettingsSelectedMark))
			continue
		}
		if got := mark.Width(); got <= 0 || (i > 0 && got != slot) {
			t.Errorf("model row %q selection slot width %d, want positive equal to %d", r.id, got, slot)
		} else if i == 0 {
			slot = got
		}
	}
}

// requireMarkContrast measures the visible selected mark's strongest ink against the
// selected row's own fill at the capture's 2x scale; a mark is a component, needing 3:1.
func requireMarkContrast(t *testing.T, c desktop.Capture, p *Page, row *modelPickerRow, fill style.RGB) {
	t.Helper()
	mark := selectionMarkOf(row)
	if mark == nil {
		t.Fatalf("selected model row %q has no %q mark", row.id, copybook.Text(copybook.SettingsSelectedMark))
	}
	if mark.Opacity() != 1 {
		t.Fatalf("selected model row %q mark opacity %v, want 1", row.id, mark.Opacity())
	}
	br := boundsIn(t, p, row.btn)
	requireFill(t, c, "selected row "+row.id+" fill", desktop.Point{X: br.X + br.W - float64(style.Space12), Y: br.Y + br.H/2}, fill)
	mr := boundsIn(t, p, mark)
	got := strongest(t, c, mr, rgba(fill))
	t.Logf("model row %q selection mark %.2f:1 on selected fill", row.id, got)
	if got < uitest.MinComponentContrast {
		t.Errorf("model row %q selection mark reaches %.2f:1 on its selected fill, want %.1f", row.id, got, uitest.MinComponentContrast)
	}
}

func pickerRowIDs(p *Page) []string {
	ids := make([]string, len(p.picker.rows))
	for i, r := range p.picker.rows {
		ids[i] = r.id
	}
	return ids
}

// requireChoiceValues pins a choice's values in order, so a keyboard or pixel proof cannot
// pass against a reordered or incomplete enum.
func requireChoiceValues(t *testing.T, c *choice, want ...string) {
	t.Helper()
	if len(c.values) != len(want) {
		t.Fatalf("choice values %v, want %v", c.values, want)
	}
	for i := range want {
		if c.values[i] != want[i] {
			t.Fatalf("choice values %v, want %v", c.values, want)
		}
	}
}

// tabToSegment starts at the choice's first segment and uses GTK's own Tab focus navigation
// until v's segment owns focus. Activation after this proves a keyboard-focusable control,
// not just a clickable one.
func tabToSegment(t *testing.T, p *Page, c *choice, v string) *gtk.ToggleButton {
	t.Helper()
	target := segment(t, c, v)
	if len(c.buttons) == 0 || !c.buttons[0].GrabFocus() {
		t.Fatalf("the first choice segment did not take focus before Tab")
	}
	for step := 0; step <= len(c.buttons); step++ {
		if target.IsFocus() {
			return target
		}
		if !p.root.ChildFocus(gtk.DirTabForward) {
			break
		}
	}
	t.Fatalf("Tab focus did not reach segment %q of %v", v, c.values)
	return nil
}

// requireApprovalWidths proves the four approval segments keep their natural widths inside
// the narrowest page: positive, ordered, non-overlapping and not mirrored into equal sizes.
func requireApprovalWidths(t *testing.T, p *Page, width int) {
	t.Helper()
	root := boundsIn(t, p, p.root)
	widths := make(map[string]float64, len(p.approvals.buttons))
	prevRight := 0.0
	for i, b := range p.approvals.buttons {
		r := boundsIn(t, p, b)
		v := p.approvals.values[i]
		widths[v] = r.W
		if r.W <= 0 {
			t.Errorf("approval segment %q is %v wide at %d", v, r.W, width)
		}
		if r.X < root.X-0.5 || r.X+r.W > root.X+root.W+0.5 {
			t.Errorf("approval segment %q x range %v..%v overflows the %d-wide page %+v", v, r.X, r.X+r.W, width, root)
		}
		if i > 0 && r.X < prevRight-0.5 {
			t.Errorf("approval segment %q at x %v overlaps the previous segment ending %v", v, r.X, prevRight)
		}
		prevRight = max(prevRight, r.X+r.W)
	}
	yoloW := widths[string(core.ApproveYolo)]
	for _, v := range []string{string(core.ApproveConsequential), string(core.ApproveEverything), string(core.ApproveNothing)} {
		if yoloW >= widths[v] {
			t.Errorf("approval widths at %d look mirrored: yolo %v, %q %v, all %v", width, yoloW, v, widths[v], widths)
		}
	}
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

func requirePickerViewportShowsOption(t *testing.T, w *pagetest.Window, p *Page) {
	t.Helper()
	if adj := p.picker.scroll.VAdjustment(); adj != nil && adj.Value() != 0 {
		adj.SetValue(0)
		w.Settle()
	}
	h := p.picker.scroll.Height()
	if h <= 0 || h > pickerListMaxH {
		t.Errorf("picker scroll viewport is %d tall, want 1..%d", h, pickerListMaxH)
	}
	requireInside(t, p, "default model row", p.picker.defaultRow.btn, p.picker.scroll)
	if len(p.picker.rows) == 0 {
		return // no returned options: the default row is the whole list
	}
	first := p.picker.rows[0]
	if strings.TrimSpace(first.title.Text()) == "" {
		t.Errorf("first model option %q has no visible name", first.id)
	}
	requireInside(t, p, "first named model option", first.btn, p.picker.scroll)
}

// requireInside fails when w's bounds are outside the page or any clipping viewport, so a
// pixel probe never reads a clipped-away widget.
func requireInside(t *testing.T, p *Page, what string, w gtk.Widgetter, clips ...gtk.Widgetter) {
	t.Helper()
	b := boundsIn(t, p, w)
	contains := func(outer desktop.Rect) bool {
		const eps = 0.5
		return b.X >= outer.X-eps && b.Y >= outer.Y-eps &&
			b.X+b.W <= outer.X+outer.W+eps && b.Y+b.H <= outer.Y+outer.H+eps
	}
	rb := boundsIn(t, p, p.root)
	if !contains(rb) {
		t.Errorf("%s bounds %+v are outside the page %+v", what, b, rb)
	}
	for _, clip := range clips {
		cb := boundsIn(t, p, clip)
		if !contains(cb) {
			t.Errorf("%s bounds %+v are outside its visible viewport %+v", what, b, cb)
		}
	}
}

// scrollIntoView scrolls the controls scroller until every target's actual GTK bounds sit
// inside the visible viewport and the page, with a small margin. It fails the test when a
// target cannot be brought into view rather than measuring offscreen pixels.
func scrollIntoView(t *testing.T, w *pagetest.Window, p *Page, targets ...gtk.Widgetter) {
	t.Helper()
	w.Settle()
	sb := boundsIn(t, p, p.scroll)
	top, bottom := 0.0, 0.0
	for i, target := range targets {
		b := boundsIn(t, p, target)
		if i == 0 || b.Y < top {
			top = b.Y
		}
		if i == 0 || b.Y+b.H > bottom {
			bottom = b.Y + b.H
		}
	}
	const pad = float64(style.Space8)
	viewTop, viewBottom := sb.Y+pad, sb.Y+sb.H-pad
	delta := 0.0
	if top < viewTop {
		delta = top - viewTop
	}
	if bottom-delta > viewBottom {
		delta = bottom - viewBottom
	}
	if delta != 0 {
		adj := p.scroll.VAdjustment()
		adj.SetValue(adj.Value() + delta)
		w.Settle()
	}
	sb = boundsIn(t, p, p.scroll)
	rb := boundsIn(t, p, p.root)
	for _, target := range targets {
		b := boundsIn(t, p, target)
		if b.Y < sb.Y || b.Y+b.H > sb.Y+sb.H {
			t.Errorf("widget bounds %+v are not inside the visible scroller %+v after scrolling", b, sb)
		}
		if b.X < rb.X || b.X+b.W > rb.X+rb.W || b.Y < rb.Y || b.Y+b.H > rb.Y+rb.H {
			t.Errorf("widget bounds %+v are outside the page %+v", b, rb)
		}
	}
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
	got := strongest(t, c, r, rgba(fill))
	t.Logf("%s ink %.2f:1 on its fill", what, got)
	if got < 4.5 {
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
		if on {
			t.Logf("segment %q check mark %.2f:1 on selected fill", ch.values[i], mark)
		}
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
