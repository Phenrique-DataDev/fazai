//go:build !windows

package conversations

import (
	"time"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// detailPane is the selected conversation: its title and state, the two-step delete, and the
// transcript, which scrolls on its own. Messages already shown are never rebuilt when the same
// conversation grows; new ones are appended.
type detailPane struct {
	p    *Page
	root *gtk.Box

	head  *gtk.Box
	title *gtk.Label
	meta  *gtk.Label
	del   *gtk.Button

	confirm    *gtk.Box // the inline delete question
	question   *gtk.Label
	cancel     *gtk.Button
	confirmDel *gtk.Button
	confirmID  string // the exact id the question names

	rule   *gtk.Box
	scroll *gtk.ScrolledWindow

	status       *gtk.Box // pick, loading, failed or nothing said
	statusTitle  *gtk.Label
	statusReason *gtk.Label
	retry        *gtk.Button

	msgs    *gtk.Box
	shownID string
	shown   []core.Message // the model's snapshot the transcript shows; never written
	follow  bool           // the transcript was at its end before an append: keep it there
}

func newDetailPane(p *Page) *detailPane {
	d := &detailPane{p: p, root: gtk.NewBox(gtk.OrientationVertical, 0)}
	d.root.SetHExpand(true)
	d.root.SetVExpand(true)

	d.head = gtk.NewBox(gtk.OrientationHorizontal, style.Space12)
	d.head.SetMarginStart(style.Gutter)
	d.head.SetMarginEnd(style.Gutter)
	d.head.SetMarginBottom(style.Space12)
	col := gtk.NewBox(gtk.OrientationVertical, style.Space2)
	col.SetHExpand(true)
	d.title = wrapLabel("", style.ClassTitle)
	d.title.SetLines(2)
	d.title.SetEllipsize(pango.EllipsizeEnd)
	d.meta = wrapLabel("", style.ClassMeta, style.ClassTabular)
	col.Append(d.title)
	col.Append(d.meta)
	d.del = button(copybook.Text(copybook.ConversationsDelete))
	d.del.SetVAlign(gtk.AlignStart)
	d.del.ConnectClicked(func() { d.askDelete(d.p.view.Detail.ID) })
	d.head.Append(col)
	d.head.Append(d.del)
	d.root.Append(d.head)

	d.confirm = gtk.NewBox(gtk.OrientationVertical, style.Space12)
	d.confirm.AddCSSClass(style.ClassCard)
	d.confirm.SetMarginStart(style.Gutter)
	d.confirm.SetMarginEnd(style.Gutter)
	d.confirm.SetMarginBottom(style.Space12)
	d.question = bound(wrapLabel("", style.ClassBody), 3)
	d.question.SetMarginStart(style.RowInset)
	d.question.SetMarginEnd(style.RowInset)
	d.question.SetMarginTop(style.Space12)
	actions := gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	actions.SetHAlign(gtk.AlignEnd)
	actions.SetMarginEnd(style.RowInset)
	actions.SetMarginBottom(style.Space12)
	d.cancel = button(copybook.Text(copybook.ConversationsCancel))
	d.cancel.ConnectClicked(d.cancelDelete)
	d.confirmDel = button(copybook.Text(copybook.ConversationsDelete))
	d.confirmDel.ConnectClicked(d.confirmDelete)
	actions.Append(d.cancel)
	actions.Append(d.confirmDel)
	d.confirm.Append(d.question)
	d.confirm.Append(actions)
	d.root.Append(d.confirm)

	d.rule = gtk.NewBox(gtk.OrientationHorizontal, 0)
	d.rule.AddCSSClass(style.ClassHairline)
	d.rule.SetMarginStart(style.Gutter)
	d.rule.SetMarginEnd(style.Gutter)
	d.root.Append(d.rule)

	inner := gtk.NewBox(gtk.OrientationVertical, 0)
	inner.SetMarginStart(style.Gutter)
	inner.SetMarginEnd(style.Gutter)
	inner.SetMarginTop(style.Space16)
	inner.SetMarginBottom(style.Gutter)
	d.status = gtk.NewBox(gtk.OrientationVertical, style.Space4)
	d.statusTitle = wrapLabel("", style.ClassTitle)
	d.statusReason = textLabel("", style.ClassDescription)
	d.retry = button(copybook.Text(copybook.ConversationsRetry))
	d.retry.SetHAlign(gtk.AlignStart)
	d.retry.SetMarginTop(style.Space8)
	d.retry.ConnectClicked(func() {
		if !d.p.closed {
			d.p.model.Select(d.p.view.Detail.ID)
		}
	})
	d.status.Append(d.statusTitle)
	d.status.Append(d.statusReason)
	d.status.Append(d.retry)
	d.msgs = gtk.NewBox(gtk.OrientationVertical, 0)
	inner.Append(d.status)
	inner.Append(d.msgs)
	d.scroll = gtk.NewScrolledWindow()
	d.scroll.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)
	d.scroll.SetVExpand(true)
	d.scroll.SetChild(inner)
	d.root.Append(d.scroll)
	return d
}

func (d *detailPane) show(old, v View, now time.Time, first bool) {
	det := v.Detail
	has := det.ID != ""
	d.head.SetVisible(has)
	d.rule.SetVisible(has)
	if has {
		setText(d.title, titleOr(det.Title))
		setText(d.meta, detailMeta(det, now))
	}

	armed := has && v.Delete.ArmedID == det.ID
	pending := has && v.Delete.PendingID == det.ID
	newlyArmed := armed && (first || old.Delete.ArmedID != det.ID)
	d.del.SetVisible(has && !armed)
	delText := copybook.Text(copybook.ConversationsDelete)
	if pending {
		delText = copybook.Text(copybook.ConversationsDeleting)
	}
	if d.del.Label() != delText {
		d.del.SetLabel(delText)
	}
	d.del.SetSensitive(v.Delete.PendingID == "")
	confirmFocused := d.p.focusIn(d.confirm)
	d.confirm.SetVisible(armed)
	if armed {
		d.confirmID = det.ID
		setText(d.question, copybook.ConversationsConfirmDelete(det.Title))
		if newlyArmed {
			d.cancel.GrabFocus() // the safe choice holds focus; Enter alone never deletes
		}
	} else {
		d.confirmID = ""
		if confirmFocused && d.del.Visible() && d.del.Sensitive() {
			d.del.GrabFocus()
		}
	}

	d.showStatus(v)
	switch {
	case det.State == DetailReady:
		d.showMessages(det.ID, det.Messages)
	case det.ID != d.shownID || det.State != DetailLoading:
		d.clear(det.ID)
	}
}

func (d *detailPane) showStatus(v View) {
	det := v.Detail
	var title, reason string
	switch det.State {
	case DetailNone:
		if v.List == ListReady {
			title = copybook.Text(copybook.ConversationsPick)
		}
	case DetailLoading:
		if det.ID != d.shownID || len(d.shown) == 0 {
			title = copybook.Text(copybook.ConversationsOpening)
		}
	case DetailFailed:
		title, reason = copybook.Text(copybook.ConversationsOpenFailed), det.Err
	case DetailReady:
		if len(det.Messages) == 0 {
			title = copybook.Text(copybook.ConversationsNothingSaid)
		}
	}
	setText(d.statusTitle, title)
	setText(d.statusReason, reason)
	d.statusReason.SetVisible(reason != "")
	retried := d.retry.IsFocus()
	d.retry.SetVisible(det.State == DetailFailed)
	if retried && !d.retry.Visible() {
		d.p.focusUsable() // Try again hid itself while the transcript reloads
	}
	d.status.SetVisible(title != "")
}

// clear empties the transcript; a different conversation starts at the top.
func (d *detailPane) clear(id string) {
	for c := d.msgs.FirstChild(); c != nil; c = d.msgs.FirstChild() {
		d.msgs.Remove(c)
	}
	if id != d.shownID {
		d.scroll.VAdjustment().SetValue(0)
	}
	d.shownID, d.shown, d.follow = id, nil, false
}

// showMessages appends what is new when msgs only extends what is shown and rebuilds otherwise.
// The scroll position stays; an append follows the end only if the end was in view.
func (d *detailPane) showMessages(id string, msgs []core.Message) {
	if id == d.shownID && d.shown != nil && sameSnapshot(d.shown, msgs) {
		return
	}
	if id != d.shownID {
		d.clear(id)
	}
	n, ok := tailFrom(d.shown, msgs)
	if !ok {
		d.clear(id)
		n = 0
	} else if n == len(msgs) {
		d.shown = msgs
		return
	}
	if n > 0 {
		adj := d.scroll.VAdjustment()
		// A follow not yet carried out stands: the end was in view before the earlier append.
		d.follow = d.follow || atBottom(adj.Value(), adj.Upper(), adj.PageSize())
	}
	now := d.p.now()
	for i := n; i < len(msgs); i++ {
		d.msgs.Append(messageWidget(msgs[i], i == 0, now))
	}
	d.shown = msgs
}

// followTail keeps the end of a growing transcript in view; it runs after layout.
func (d *detailPane) followTail() {
	if !d.follow {
		return
	}
	d.follow = false
	adj := d.scroll.VAdjustment()
	adj.SetValue(adj.Upper() - adj.PageSize())
}

// askDelete arms the delete question for id; on a compact page the transcript comes forward,
// since the question lives there.
func (d *detailPane) askDelete(id string) {
	p := d.p
	if p.closed || !p.model.RequestDelete(id) {
		return
	}
	if p.layout == layoutCompact && !p.showDetail {
		p.showDetail = true
		p.applyLayout()
	}
	d.cancel.GrabFocus()
}

func (d *detailPane) cancelDelete() {
	if d.p.closed {
		return
	}
	d.p.model.CancelDelete()
}

func (d *detailPane) confirmDelete() {
	p := d.p
	if p.closed || d.confirmID == "" || !p.model.ConfirmDelete(d.confirmID) {
		return
	}
	if p.layout == layoutCompact {
		p.back.GrabFocus()
	} else {
		p.focusUsable() // the selected row is off until the delete answers
	}
}

// focusStart puts focus on the pane's first control.
func (d *detailPane) focusStart() {
	switch {
	case d.p.back.Visible():
		d.p.back.GrabFocus()
	case d.del.Visible() && d.del.Sensitive():
		d.del.GrabFocus()
	}
}

// messageWidget is one transcript entry. Turns are a section gap apart; within a turn the
// reply and steps sit closer, and steps are indented under the request.
func messageWidget(m core.Message, first bool, now time.Time) gtk.Widgetter {
	if m.Role == core.RoleStep {
		return stepWidget(m, first, now)
	}
	box := gtk.NewBox(gtk.OrientationVertical, style.Space4)
	who := copybook.Text(copybook.ConversationsAssistant)
	gap := style.Space12
	if m.Role == core.RoleUser {
		who, gap = copybook.Text(copybook.ConversationsYou), style.SectionGap
	}
	if !first {
		box.SetMarginTop(gap)
	}
	box.Append(label(copybook.ConversationsJoin(who, copybook.ConversationsWhen(m.At, now)), style.ClassMeta, style.ClassTabular))
	box.Append(textLabel(m.Text, style.ClassBody))
	return box
}

func stepWidget(m core.Message, first bool, now time.Time) gtk.Widgetter {
	t := stepLabels(m.Step)
	box := gtk.NewBox(gtk.OrientationVertical, style.Space2)
	box.SetMarginStart(style.RowInset)
	if !first {
		box.SetMarginTop(style.Space8)
	}
	line := gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	title := wrapLabel(t.title, style.ClassRowTitle)
	title.SetHExpand(true)
	when := m.At
	if m.Step != nil && !m.Step.End.IsZero() {
		when = m.Step.End
	}
	outcome := label(copybook.ConversationsJoin(t.outcome, copybook.ConversationsWhen(when, now)), style.ClassMeta, style.ClassTabular)
	outcome.SetVAlign(gtk.AlignStart)
	line.Append(title)
	line.Append(outcome)
	box.Append(line)
	if t.note == "" {
		return box
	}
	cls := style.ClassMono
	if t.failed {
		cls = style.ClassDescription
	}
	note := textLabel(t.note, cls)
	box.Append(note)
	if t.long {
		more := button(copybook.Text(copybook.ConversationsShowMore))
		more.SetHAlign(gtk.AlignStart)
		more.SetMarginTop(style.Space4)
		collapse(note, true)
		more.ConnectClicked(func() {
			open := note.Lines() > 0
			collapse(note, !open)
			if open {
				more.SetLabel(copybook.Text(copybook.ConversationsShowLess))
			} else {
				more.SetLabel(copybook.Text(copybook.ConversationsShowMore))
			}
		})
		box.Append(more)
	}
	return box
}

// collapse bounds a note to noteLines, or shows all of it.
func collapse(l *gtk.Label, on bool) {
	if on {
		l.SetLines(noteLines)
		l.SetEllipsize(pango.EllipsizeEnd)
		return
	}
	l.SetLines(-1)
	l.SetEllipsize(pango.EllipsizeNone)
}
