//go:build !windows

package conversations

import (
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// notices are the inline messages under the header: what happened to a delete (until
// dismissed) and a partial list (for as long as the list is partial). Never a popup.
type notices struct {
	p    *Page
	root *gtk.Box

	event    *gtk.Box // a delete failed or an entry came back
	eventMsg *gtk.Label
	dismiss  *gtk.Button

	partial       *gtk.Box // some saved conversations couldn't be read; the rest are listed
	partialTitle  *gtk.Label
	partialReason *gtk.Label
}

// noticeLines bounds a notice: notices sit above both panes and must leave them room.
const noticeLines = 3

func newNotices(p *Page) *notices {
	n := &notices{p: p, root: gtk.NewBox(gtk.OrientationVertical, style.Space8)}
	n.root.SetMarginStart(style.Gutter)
	n.root.SetMarginEnd(style.Gutter)
	n.root.SetMarginBottom(style.Space12)

	var col *gtk.Box
	n.event, col = noticeCard()
	n.eventMsg = bound(textLabel("", style.ClassBody), noticeLines)
	col.Append(n.eventMsg)
	n.dismiss = button(copybook.Text(copybook.ConversationsDismiss))
	n.dismiss.SetVAlign(gtk.AlignStart)
	n.dismiss.SetMarginTop(style.Space12)
	n.dismiss.SetMarginEnd(style.RowInset)
	n.dismiss.ConnectClicked(func() {
		if !p.closed {
			p.model.DismissNotice()
		}
	})
	n.event.Append(n.dismiss)

	n.partial, col = noticeCard()
	col.SetMarginEnd(style.RowInset)
	n.partialTitle = bound(wrapLabel("", style.ClassStrong), 1)
	n.partialReason = bound(textLabel("", style.ClassDescription), noticeLines)
	col.Append(n.partialTitle)
	col.Append(n.partialReason)

	n.root.Append(n.event)
	n.root.Append(n.partial)
	n.show(View{})
	return n
}

// noticeCard is a card holding a text column that grows to the card's width.
func noticeCard() (card, col *gtk.Box) {
	card = gtk.NewBox(gtk.OrientationHorizontal, style.Space12)
	card.AddCSSClass(style.ClassCard)
	col = gtk.NewBox(gtk.OrientationVertical, style.Space2)
	col.SetHExpand(true)
	col.SetMarginStart(style.RowInset)
	col.SetMarginTop(style.Space12)
	col.SetMarginBottom(style.Space12)
	card.Append(col)
	return card, col
}

func (n *notices) show(v View) {
	setText(n.eventMsg, v.Notice)
	dismissed := n.dismiss.IsFocus()
	n.event.SetVisible(v.Notice != "")
	if dismissed && !n.event.Visible() {
		n.p.focusUsable() // Dismiss went with its notice
	}

	title, reason := listNotice(v)
	setText(n.partialTitle, title)
	setText(n.partialReason, reason)
	n.partial.SetVisible(title != "")
	n.partialReason.SetVisible(reason != "")

	n.root.SetVisible(v.Notice != "" || title != "")
}
