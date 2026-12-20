//go:build !windows

package conversations

import (
	"slices"
	"time"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// listPane is the saved conversations: one button per row, selected on press. It scrolls on
// its own and keeps its scroll position and row widgets across updates.
type listPane struct {
	p    *Page
	root *gtk.Box

	scroll *gtk.ScrolledWindow
	rowBox *gtk.Box
	rows   []*rowWidget

	status       *gtk.Box // loading, empty or failed, in place of the rows
	statusTitle  *gtk.Label
	statusReason *gtk.Label
	retry        *gtk.Button
}

// rowSelectGesture names a row's select-on-press gesture, which runs in the capture phase
// beside the button's own gestures.
const rowSelectGesture = "fazai-row-select"

type rowWidget struct {
	id    string
	btn   *gtk.Button
	title *gtk.Label
	meta  *gtk.Label
}

func newListPane(p *Page) *listPane {
	l := &listPane{p: p, root: gtk.NewBox(gtk.OrientationVertical, 0)}
	l.root.SetVExpand(true)

	l.status = gtk.NewBox(gtk.OrientationVertical, style.Space4)
	l.status.SetMarginStart(style.Gutter)
	l.status.SetMarginEnd(style.Gutter)
	l.status.SetMarginTop(style.Space8)
	l.statusTitle = wrapLabel("", style.ClassTitle)
	l.statusReason = textLabel("", style.ClassDescription)
	l.retry = button(copybook.Text(copybook.ConversationsRetry))
	l.retry.SetHAlign(gtk.AlignStart)
	l.retry.SetMarginTop(style.Space8)
	l.retry.ConnectClicked(func() {
		if !p.closed {
			p.model.Refresh()
		}
	})
	l.status.Append(l.statusTitle)
	l.status.Append(l.statusReason)
	l.status.Append(l.retry)

	// Rows sit Gutter-RowInset in, so their text lines up with the headline at the Gutter.
	l.rowBox = gtk.NewBox(gtk.OrientationVertical, style.Space2)
	l.rowBox.SetMarginStart(style.Gutter - style.RowInset)
	l.rowBox.SetMarginEnd(style.Gutter - style.RowInset)
	l.rowBox.SetMarginBottom(style.Gutter)
	keys := gtk.NewEventControllerKey()
	keys.ConnectKeyPressed(func(keyval, _ uint, state gdk.ModifierType) bool { return l.key(keyval, state) })
	l.rowBox.AddController(keys)
	// The status scrolls with the rows, so a long failure never pushes Try again out of reach.
	content := gtk.NewBox(gtk.OrientationVertical, 0)
	content.Append(l.status)
	content.Append(l.rowBox)
	l.scroll = gtk.NewScrolledWindow()
	l.scroll.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)
	l.scroll.SetVExpand(true)
	l.scroll.SetChild(content)
	l.root.Append(l.scroll)
	return l
}

// show brings the list to v. Rows in the same order update in place; a different order (a new,
// deleted or restored conversation) rebuilds them, keeping keyboard focus on the selection.
func (l *listPane) show(v View, now time.Time) {
	l.showStatus(v)
	ids := make([]string, len(l.rows))
	for i, r := range l.rows {
		ids[i] = r.id
	}
	if !sameOrder(v.Rows, ids) {
		focused := l.p.focusIn(l.rowBox)
		for _, r := range l.rows {
			l.rowBox.Remove(r.btn)
		}
		l.rows = make([]*rowWidget, 0, len(v.Rows)) // no removed row stays reachable
		for _, r := range v.Rows {
			w := l.newRow(r.ID)
			l.rows = append(l.rows, w)
			l.rowBox.Append(w.btn)
		}
		if focused {
			l.focusSelected()
		}
	}
	for i, r := range v.Rows {
		l.rows[i].update(r, now)
	}
	l.rowBox.SetVisible(len(v.Rows) > 0)
}

func (l *listPane) showStatus(v View) {
	var title, reason string
	switch v.List {
	case ListLoading:
		title = copybook.Text(copybook.ConversationsLoading)
	case ListEmpty:
		title, reason = copybook.Text(copybook.ConversationsEmpty), copybook.Text(copybook.ConversationsEmptyHint)
	case ListFailed:
		title, reason = copybook.Text(copybook.ConversationsListFailed), v.ListNotice
	}
	setText(l.statusTitle, title)
	setText(l.statusReason, reason)
	l.statusReason.SetVisible(reason != "")
	retried := l.retry.IsFocus()
	l.retry.SetVisible(v.List == ListFailed)
	if retried && !l.retry.Visible() {
		l.p.focusUsable() // Try again hid itself while the list reloads
	}
	l.status.SetVisible(title != "")
}

func (l *listPane) newRow(id string) *rowWidget {
	w := &rowWidget{id: id, btn: gtk.NewButton()}
	w.btn.AddCSSClass(style.ClassRow)
	col := gtk.NewBox(gtk.OrientationVertical, style.Space2)
	col.SetVAlign(gtk.AlignCenter)
	w.title = lineLabel("", style.ClassRowTitle)
	w.meta = lineLabel("", style.ClassMeta, style.ClassTabular)
	col.Append(w.title)
	col.Append(w.meta)
	w.btn.SetChild(col)
	// Selection lands on press; the click (release, Enter or Space) opens a compact transcript.
	press := gtk.NewGestureClick()
	press.SetName(rowSelectGesture)
	press.SetButton(gdk.BUTTON_PRIMARY)
	press.SetPropagationPhase(gtk.PhaseCapture)
	press.ConnectPressed(func(int, float64, float64) { l.pressRow(id) })
	w.btn.AddController(press)
	w.btn.ConnectClicked(func() { l.activateRow(id) })
	return w
}

func (w *rowWidget) update(r Row, now time.Time) {
	t := rowLabels(r, now)
	setText(w.title, t.title)
	setText(w.meta, t.meta)
	setClass(w.btn, style.ClassSelected, r.Selected)
	w.btn.SetSensitive(!t.busy)
}

func (l *listPane) pressRow(id string) {
	if !l.p.closed {
		l.p.model.Select(id)
	}
}

func (l *listPane) activateRow(id string) {
	if l.p.closed || !l.p.model.Select(id) {
		return
	}
	l.p.openDetail()
}

// key moves the selection from the focused row (Tab may have put focus on another row than
// the selected one) with the arrows, Home and End, and focus follows. Delete only asks about
// the focused row: the question takes focus on Cancel, so no key alone removes anything.
func (l *listPane) key(keyval uint, state gdk.ModifierType) bool {
	if l.p.closed || state&gtk.AcceleratorGetDefaultModMask() != 0 || len(l.rows) == 0 {
		return false
	}
	cur := l.focusedRow()
	if cur < 0 {
		cur = slices.IndexFunc(l.rows, func(r *rowWidget) bool { return r.id == l.p.view.SelectedID })
	}
	next, step := -1, 1
	switch keyval {
	case gdk.KEY_Up, gdk.KEY_KP_Up:
		next, step = max(cur-1, 0), -1
	case gdk.KEY_Down, gdk.KEY_KP_Down:
		next = min(cur+1, len(l.rows)-1)
	case gdk.KEY_Home, gdk.KEY_KP_Home:
		next = 0
	case gdk.KEY_End, gdk.KEY_KP_End:
		next, step = len(l.rows)-1, -1
	case gdk.KEY_Delete, gdk.KEY_KP_Delete:
		if cur >= 0 && l.p.model.Select(l.rows[cur].id) {
			l.p.detail.askDelete(l.rows[cur].id)
		}
		return true
	default:
		return false
	}
	// A row being deleted can't be selected; the move goes on past it.
	for next >= 0 && next < len(l.rows) && !l.p.model.Select(l.rows[next].id) {
		next += step
	}
	if next >= 0 && next < len(l.rows) {
		l.rows[next].btn.GrabFocus()
	}
	return true
}

// focusedRow is the index of the row holding keyboard focus, or -1.
func (l *listPane) focusedRow() int {
	return slices.IndexFunc(l.rows, func(r *rowWidget) bool { return r.btn.IsFocus() })
}

// focusSelected puts keyboard focus on the selected row, or the first enabled one (a row
// whose delete is out is off), or Try again, and reports whether one took it.
func (l *listPane) focusSelected() bool {
	for _, r := range l.rows {
		if r.id == l.p.view.SelectedID && r.btn.Sensitive() {
			return r.btn.GrabFocus()
		}
	}
	for _, r := range l.rows {
		if r.btn.Sensitive() {
			return r.btn.GrabFocus()
		}
	}
	return l.retry.Visible() && l.retry.GrabFocus()
}
