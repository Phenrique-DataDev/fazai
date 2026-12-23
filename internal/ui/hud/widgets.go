//go:build linux

package hud

import (
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Row metrics inside the open capsule, from the style tokens.
const (
	rowGap     = style.LabelGap
	replyLines = 3
	replyOpen  = 6 * style.CapsuleRowH
	detailMax  = 3 * style.CapsuleRowH
	// A question's title and risk are prose; bounded, they leave the command and the
	// answer row in view on any output. The full text stays in the tooltip.
	titleLines = 3
	riskLines  = 2
)

// replyClosed is the collapsed reply: three body lines.
var replyClosed = replyLines * style.TypeBody.Line

// widgets is the capsule's tree. It is built once, prewarmed, and only ever updated in
// place: showing a scene toggles visibility and sets the text that changed.
type widgets struct {
	win     *gtk.Window
	stage   *gtk.Box
	capsule *gtk.Box
	clip    *gtk.ScrolledWindow
	content *gtk.Box
	// overflow is whether the clip shows its scrollbar; see setOverflow.
	overflow bool

	header    *gtk.Box
	field     *gtk.DrawingArea
	label     *gtk.Label
	words     *gtk.Box
	stable    *gtk.Label
	tentative *gtk.Label
	yolo      *gtk.Label
	count     *gtk.Label
	close     *gtk.Button

	rows     *gtk.Box
	notice   *gtk.Label
	takeover *gtk.Label
	errText  *gtk.Label

	paused *gtk.Box
	reason *gtk.Label
	stop   *gtk.Button
	resume *gtk.Button

	approval      *gtk.Box
	approvalTitle *gtk.Label
	risk          *gtk.Label
	detailScroll  *gtk.ScrolledWindow
	detail        *gtk.Label
	answer        *gtk.Box
	answerID      string
	deny          *gtk.Button // nil until a question arrives
	allow         *gtk.Button
	onAnswer      func(id string, allow bool)

	replyBox    *gtk.Box
	replyScroll *gtk.ScrolledWindow
	reply       *gtk.Label
	expand      *gtk.Button
	// replyScrolls is whether the reply card may show its scrollbar; see setReplyScrolls.
	replyScrolls bool

	entry *gtk.Entry
}

func newLabel(classes ...string) *gtk.Label {
	l := gtk.NewLabel("")
	l.SetXAlign(0)
	for _, c := range classes {
		l.AddCSSClass(c)
	}
	return l
}

// textLabel is a wrapping, selectable label for literal multi-line text.
func textLabel(classes ...string) *gtk.Label {
	l := newLabel(classes...)
	l.SetWrap(true)
	l.SetWrapMode(pango.WrapWordChar)
	l.SetSelectable(true)
	l.SetFocusable(false)
	return l
}

// boundedLabel wraps to at most lines, then ellipsizes; it is for prose, never commands.
func boundedLabel(lines int, classes ...string) *gtk.Label {
	l := newLabel(classes...)
	l.SetWrap(true)
	l.SetWrapMode(pango.WrapWordChar)
	l.SetLines(lines)
	l.SetEllipsize(pango.EllipsizeEnd)
	return l
}

func button(text string, primary bool) *gtk.Button {
	b := gtk.NewButtonWithLabel(text)
	if primary {
		b.AddCSSClass("fazai-primary")
	}
	return b
}

// buttonRow right-aligns its buttons, primary last.
func buttonRow(buttons ...*gtk.Button) *gtk.Box {
	row := gtk.NewBox(gtk.OrientationHorizontal, rowGap)
	row.SetHAlign(gtk.AlignEnd)
	for _, b := range buttons {
		row.Append(b)
	}
	return row
}

func accessibleLabel(a interface {
	UpdateProperty([]gtk.AccessibleProperty, []coreglib.Value)
}, text string) {
	a.UpdateProperty([]gtk.AccessibleProperty{gtk.AccessiblePropertyLabel}, []coreglib.Value{*coreglib.NewValue(text)})
}

func buildWidgets() *widgets {
	w := &widgets{}
	w.win = gtk.NewWindow()
	w.win.SetDecorated(false)
	w.win.SetResizable(false)
	w.win.AddCSSClass(windowClass)

	w.stage = gtk.NewBox(gtk.OrientationHorizontal, 0)
	w.capsule = gtk.NewBox(gtk.OrientationVertical, 0)
	w.capsule.AddCSSClass("fazai-hud")
	w.capsule.SetOverflow(gtk.OverflowHidden)
	w.capsule.SetHAlign(gtk.AlignCenter)
	w.capsule.SetHExpand(true)
	accessibleLabel(&w.capsule.Widget.Accessible, copybook.Text(copybook.HUDA11yCapsule))

	// The clip lets the capsule be smaller than its content while it morphs: neither
	// policy gives it a content minimum, and without natural-size propagation the
	// capsule's size request alone decides its size. Vertically it scrolls, for a panel
	// taller than the output allows; its scrollbar shows only then (setOverflow).
	w.clip = gtk.NewScrolledWindow()
	w.clip.SetPolicy(gtk.PolicyExternal, gtk.PolicyExternal)
	w.clip.SetHExpand(true)
	w.clip.SetVExpand(true)
	w.content = gtk.NewBox(gtk.OrientationVertical, 0)
	w.content.SetVAlign(gtk.AlignStart)
	w.clip.SetChild(w.content)
	w.capsule.Append(w.clip)
	w.stage.Append(w.capsule)
	w.win.SetChild(w.stage)

	w.buildHeader()
	w.buildRows()
	w.hideAll()
	return w
}

func (w *widgets) buildHeader() {
	w.header = gtk.NewBox(gtk.OrientationHorizontal, rowGap)
	w.header.SetMarginStart(style.RowInset)
	w.header.SetMarginEnd(style.Space8)

	w.field = gtk.NewDrawingArea()
	w.field.SetContentWidth(int(dots.Width))
	w.field.SetContentHeight(int(dots.Height))
	w.field.SetVAlign(gtk.AlignCenter)
	w.field.SetCanTarget(false)

	w.label = newLabel("fazai-label", "fazai-state-label")
	w.label.SetEllipsize(pango.EllipsizeEnd)
	w.label.SetSingleLineMode(true)
	w.label.SetHExpand(true)

	// Live words: settled words keep their newest end visible; tentative words follow,
	// dimmer, and give way first.
	w.words = gtk.NewBox(gtk.OrientationHorizontal, style.Space4)
	w.words.SetHExpand(true)
	w.stable = newLabel("fazai-label")
	w.stable.SetEllipsize(pango.EllipsizeStart)
	w.stable.SetSingleLineMode(true)
	w.tentative = newLabel("fazai-tentative")
	w.tentative.SetEllipsize(pango.EllipsizeEnd)
	w.tentative.SetSingleLineMode(true)
	w.tentative.SetHExpand(true)
	w.words.Append(w.stable)
	w.words.Append(w.tentative)

	w.yolo = newLabel("fazai-meta")
	w.yolo.SetText(copybook.Text(copybook.HUDYolo))
	w.yolo.SetSingleLineMode(true)

	w.count = newLabel("fazai-meta", "fazai-tabular")

	w.close = gtk.NewButtonFromIconName("window-close-symbolic")
	w.close.AddCSSClass("fazai-close")
	w.close.SetSizeRequest(style.CloseTarget, style.CloseTarget)
	w.close.SetVAlign(gtk.AlignCenter)
	w.close.SetTooltipText(copybook.Text(copybook.HUDClose))
	accessibleLabel(&w.close.Widget.Accessible, copybook.Text(copybook.HUDClose))

	// The lead (mark, then label or words) takes the spare width, so the counter and the
	// close button end the header on the right whether or not any text is shown.
	lead := gtk.NewBox(gtk.OrientationHorizontal, rowGap)
	lead.SetHExpand(true)
	for _, c := range []gtk.Widgetter{w.field, w.label, w.words} {
		lead.Append(c)
	}
	for _, c := range []gtk.Widgetter{lead, w.yolo, w.count, w.close} {
		w.header.Append(c)
	}
	w.content.Append(w.header)
}

func (w *widgets) buildRows() {
	w.rows = gtk.NewBox(gtk.OrientationVertical, rowGap)
	w.rows.SetMarginStart(style.RowInset)
	w.rows.SetMarginEnd(style.RowInset)
	w.rows.SetMarginBottom(style.RowInset)

	w.notice = textLabel("fazai-meta")
	w.takeover = newLabel("fazai-meta")
	w.takeover.SetText(copybook.Text(copybook.HUDTakeoverOff))
	w.errText = textLabel("fazai-label")

	w.paused = gtk.NewBox(gtk.OrientationVertical, rowGap)
	w.reason = textLabel("fazai-label")
	w.stop = button(copybook.Text(copybook.HUDStop), false)
	w.resume = button(copybook.Text(copybook.HUDResume), true)
	w.paused.Append(w.reason)
	w.paused.Append(buttonRow(w.stop, w.resume))

	w.approval = gtk.NewBox(gtk.OrientationVertical, rowGap)
	w.approvalTitle = boundedLabel(titleLines, "fazai-approval-title")
	w.risk = boundedLabel(riskLines, "fazai-approval-risk")
	// The command is shown exactly, except that characters which draw nothing or reorder text
	// show as U+FFFD (layout.VisibleCommand). No wrapping, no ellipsis, selectable, scrolling
	// both ways inside a bounded box.
	w.detail = newLabel("fazai-approval-detail")
	w.detail.SetSelectable(true)
	w.detail.SetWrap(false)
	w.detail.SetEllipsize(pango.EllipsizeNone)
	w.detail.SetYAlign(0)
	w.detailScroll = gtk.NewScrolledWindow()
	w.detailScroll.SetPolicy(gtk.PolicyAutomatic, gtk.PolicyAutomatic)
	w.detailScroll.SetPropagateNaturalHeight(true)
	w.detailScroll.SetMaxContentHeight(detailMax)
	w.detailScroll.SetChild(w.detail)
	w.answer = buttonRow()
	w.approval.Append(w.approvalTitle)
	w.approval.Append(w.risk)
	w.approval.Append(w.detailScroll)
	w.approval.Append(w.answer)

	w.replyBox = gtk.NewBox(gtk.OrientationVertical, style.Space4)
	w.reply = textLabel()
	w.reply.SetYAlign(0)
	// The card is as tall as its text up to its cap (setExpanded); it has no minimum, so a
	// one-line reply is one line high. Its scrollbar comes only past the collapsed cap.
	w.replyScroll = gtk.NewScrolledWindow()
	w.replyScroll.SetPolicy(gtk.PolicyNever, gtk.PolicyExternal)
	w.replyScroll.SetPropagateNaturalHeight(true)
	w.replyScroll.SetChild(w.reply)
	w.expand = button(copybook.Text(copybook.HUDExpand), false)
	w.expand.SetHAlign(gtk.AlignEnd)
	w.replyBox.Append(w.replyScroll)
	w.replyBox.Append(w.expand)

	w.entry = gtk.NewEntry()
	w.entry.AddCSSClass("fazai-entry")
	w.entry.SetPlaceholderText(copybook.Text(copybook.HUDEntryPrompt))
	accessibleLabel(&w.entry.Widget.Accessible, copybook.Text(copybook.HUDA11yEntry))

	for _, c := range []gtk.Widgetter{w.notice, w.takeover, w.errText, w.paused, w.approval, w.replyBox, w.entry} {
		w.rows.Append(c)
	}
	w.content.Append(w.rows)
}

// overflows reports that the content would make the capsule taller than height, the one
// it was given on its output: the output capped a panel, and the rest scrolls. Island and
// banner are fixed, so they never do.
func overflows(shape layout.Shape, measured, height int) bool {
	return layout.Height(shape, measured, 0) > height
}

// setOverflow shows the clip's vertical scrollbar only while on. An automatic policy makes
// the clip at least as tall as its scrollbar (46 under Adwaita), more than an island or a
// banner and more than a morphing capsule may be; the external policy has no such minimum
// and still scrolls by wheel, touch and focus. It only touches GTK on a change.
func (w *widgets) setOverflow(on bool) {
	if on == w.overflow {
		return
	}
	w.overflow = on
	policy := gtk.PolicyExternal
	if on {
		policy = gtk.PolicyAutomatic
	}
	w.clip.SetPolicy(gtk.PolicyExternal, policy)
}

// setReplyScrolls lets the reply card show its scrollbar only while on: the reply is past
// its collapsed cap. An automatic policy holds the card at least as tall as its scrollbar
// (46 under Adwaita), a blank band below a short reply; past the cap the card is taller
// than that anyway. It only touches GTK on a change.
func (w *widgets) setReplyScrolls(on bool) {
	if on == w.replyScrolls {
		return
	}
	w.replyScrolls = on
	policy := gtk.PolicyExternal
	if on {
		policy = gtk.PolicyAutomatic
	}
	w.replyScroll.SetPolicy(gtk.PolicyNever, policy)
}

// replyHeight is the reply card's cap: shorter text sets its own height.
func replyHeight(expanded bool) int {
	if expanded {
		return replyOpen
	}
	return replyClosed
}

// setText sets a label only when its text changed, so stable content costs no layout.
func setText(l *gtk.Label, prev, next string) {
	if prev != next {
		l.SetText(next)
	}
}

func setVisible(w interface{ SetVisible(bool) }, prev, next bool) {
	if prev != next {
		w.SetVisible(next)
	}
}

// show applies s over prev, touching only what changed. The tree starts in the state the
// zero (hidden) scene implies, so the first show needs no special case.
func (w *widgets) show(prev, s layout.Scene) {
	if prev.StateClass != s.StateClass {
		if prev.StateClass != "" {
			w.capsule.RemoveCSSClass(prev.StateClass)
		}
		if s.StateClass != "" {
			w.capsule.AddCSSClass(s.StateClass)
		}
	}
	if prev.Shape != s.Shape {
		w.header.SetSizeRequest(-1, layout.HeaderHeight(s.Shape))
	}

	words := s.Stable != "" || s.Tentative != ""
	prevWords := prev.Stable != "" || prev.Tentative != ""
	setVisible(w.label, !prevWords && prev.Label != "", !words && s.Label != "")
	setVisible(w.words, prevWords, words)
	setText(w.label, prev.Label, s.Label)
	setText(w.stable, prev.Stable, s.Stable)
	setText(w.tentative, prev.Tentative, s.Tentative)
	setVisible(w.yolo, prev.Yolo, s.Yolo)
	setVisible(w.count, prev.Count != "", s.Count != "")
	setText(w.count, prev.Count, s.Count)
	setVisible(w.close, prev.Close, s.Close)

	setVisible(w.rows, prev.Shape == layout.Panel, s.Shape == layout.Panel)
	setVisible(w.notice, prev.Notice != "", s.Notice != "")
	setText(w.notice, prev.Notice, s.Notice)
	setVisible(w.takeover, prev.TakeoverOff, s.TakeoverOff)
	setVisible(w.errText, prev.Error != "", s.Error != "")
	setText(w.errText, prev.Error, s.Error)

	setVisible(w.paused, prev.Paused, s.Paused)
	setText(w.reason, prev.Reason, s.Reason)

	pa, a := prev.Approval, s.Approval
	setVisible(w.approval, prev.HasApproval, s.HasApproval)
	if pa.Title != a.Title {
		title := layout.VisibleProse(a.Title)
		w.approvalTitle.SetText(title)
		w.approvalTitle.SetTooltipText(title)
	}
	setVisible(w.risk, pa.Risk != "", a.Risk != "")
	if pa.Risk != a.Risk {
		risk := layout.VisibleProse(a.Risk)
		w.risk.SetText(risk)
		w.risk.SetTooltipText(risk)
	}
	setVisible(w.detailScroll, pa.Detail != "", a.Detail != "")
	if pa.Detail != a.Detail {
		w.detail.SetText(layout.VisibleCommand(a.Detail))
	}
	if pa.ID != a.ID {
		w.rebuildAnswer(a.ID)
		// A new question starts at the beginning of its command.
		w.detailScroll.HAdjustment().SetValue(0)
		w.detailScroll.VAdjustment().SetValue(0)
		w.clip.VAdjustment().SetValue(0)
	}
	setVisible(w.answer, prev.HasApproval && pa.Enabled, s.HasApproval && a.Enabled)

	setVisible(w.replyBox, prev.Reply != "", s.Reply != "")
	setText(w.reply, prev.Reply, s.Reply)
	if s.Reply != "" && (prev.Reply == "" || prev.ReplyTurn != s.ReplyTurn) {
		// A new reply starts at its first line, wherever the last one was scrolled to.
		w.replyScroll.VAdjustment().SetValue(0)
	}
	if prev.Expanded != s.Expanded {
		w.setExpanded(s.Expanded)
	}

	setVisible(w.entry, prev.Entry, s.Entry)
}

// rebuildAnswer gives each question its own Deny and Allow, bound to its ID. A press that
// began on the previous question's button can never be released as a click on these,
// because those widgets are gone; and these can only ever answer id.
func (w *widgets) rebuildAnswer(id string) {
	if id == w.answerID {
		return
	}
	w.answerID = id
	if w.deny != nil {
		w.answer.Remove(w.deny)
		w.answer.Remove(w.allow)
		w.deny, w.allow = nil, nil
	}
	if id == "" {
		return
	}
	w.deny = button(copybook.Text(copybook.HUDDeny), false)
	w.allow = button(copybook.Text(copybook.HUDAllow), true)
	w.deny.ConnectClicked(func() { w.onAnswer(id, false) })
	w.allow.ConnectClicked(func() { w.onAnswer(id, true) })
	w.answer.Append(w.deny)
	w.answer.Append(w.allow)
}

func (w *widgets) setExpanded(expanded bool) {
	w.replyScroll.SetMaxContentHeight(replyHeight(expanded))
	label, a11y := copybook.HUDExpand, copybook.HUDA11yExpandReply
	if expanded {
		label, a11y = copybook.HUDCollapse, copybook.HUDA11yCollapseReply
	}
	w.expand.SetLabel(copybook.Text(label))
	accessibleLabel(&w.expand.Widget.Accessible, copybook.Text(a11y))
}

// hideAll puts every optional widget in the state the zero scene implies.
func (w *widgets) hideAll() {
	for _, c := range []interface{ SetVisible(bool) }{
		w.label, w.words, w.yolo, w.count, w.close, w.rows, w.notice, w.takeover, w.errText,
		w.paused, w.approval, w.risk, w.detailScroll, w.answer, w.replyBox, w.expand, w.entry,
	} {
		c.SetVisible(false)
	}
	w.header.SetSizeRequest(-1, layout.HeaderHeight(layout.Hidden))
	w.setExpanded(false)
}

// expandable reports whether the reply overflows its collapsed lines at width. It lays the
// text out once, which GTK must do to show it anyway.
func (w *widgets) expandable(width int) bool {
	_, natural, _, _ := w.reply.Measure(gtk.OrientationVertical, max(1, width))
	return natural > replyClosed
}

// grows reports that next is prev's reply with text appended: the same turn, still
// streaming, longer. Deltas only append, so no text is compared.
func grows(prev, next layout.Scene) bool {
	return prev.Reply != "" && next.ReplyTurn == prev.ReplyTurn && !prev.ReplyFinal && !next.ReplyFinal &&
		len(next.Reply) >= len(prev.Reply)
}
