//go:build !windows

package conversations

import (
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Page is the Conversations page of the main window: the saved conversations beside (or, on a
// narrow page, in front of) the selected one's transcript. It lives on the GTK main thread.
// Blocking controller calls run on the model's workers and come back through post.
type Page struct {
	post  func(func()) bool // the host's dispatch, dropping work once the page is closed
	model *Model
	now   func() time.Time

	closed   bool
	rendered bool
	view     View // what the widgets show

	layout     layout
	showDetail bool // compact layout: the transcript is in front

	clock      *gdk.FrameClock
	clockPaint coreglib.SignalHandle
	checking   bool // a post-layout check is queued
	laidOutW   int  // the page width the last check saw

	root     *gtk.Box
	back     *gtk.Button
	headline *gtk.Label
	newConv  *gtk.Button
	notices  *notices
	body     *gtk.Box
	hairline *gtk.Box
	list     *listPane
	detail   *detailPane
}

// New builds the page on the main thread. It reads only ctl.Status, for the active
// conversation's id; the history is read on workers from Open on. post runs fn on the GTK main
// thread later and reports false once the loop is gone.
func New(ctl core.Controller, post func(func()) bool) *Page {
	p := &Page{now: time.Now}
	p.post = func(fn func()) bool {
		return post(func() {
			if !p.closed {
				fn()
			}
		})
	}
	p.build()
	p.model = NewModel(ctl, Options{Post: p.post, Notify: p.render, CurrentID: ctl.Status().Conversation.ID})
	p.render()
	return p
}

// Root is the page's widget, for the window to place under its sidebar.
func (p *Page) Root() gtk.Widgetter { return p.root }

// Open refreshes the list and the selected conversation; the window calls it whenever it
// shows the page.
func (p *Page) Open() {
	if p.closed {
		return
	}
	p.model.Refresh()
}

// Apply hands a controller event to the page. Only history-changing events read anything.
func (p *Page) Apply(ev core.Event) {
	if p.closed {
		return
	}
	p.model.Apply(ev)
}

// Close ends the page for good: pending reads and posted work are dropped and no callback acts.
func (p *Page) Close() {
	if p.closed {
		return
	}
	p.closed = true
	p.model.Close()
	p.unwatchLayout()
}

func (p *Page) build() {
	p.root = gtk.NewBox(gtk.OrientationVertical, 0)
	p.root.SetHExpand(true)
	p.root.SetVExpand(true)

	header := gtk.NewBox(gtk.OrientationHorizontal, style.Space12)
	header.AddCSSClass(style.ClassHeader)
	p.back = button(copybook.Text(copybook.ConversationsBack))
	p.back.SetVisible(false)
	p.back.ConnectClicked(p.goBack)
	p.headline = label(copybook.Text(copybook.ConversationsTitle), style.ClassHeadline)
	p.headline.SetHExpand(true)
	p.headline.SetVAlign(gtk.AlignCenter)
	p.headline.SetEllipsize(pango.EllipsizeEnd)
	p.newConv = button(copybook.Text(copybook.ConversationsNew))
	p.newConv.AddCSSClass(style.ClassPrimary)
	p.newConv.ConnectClicked(func() {
		if !p.closed {
			p.model.NewConversation()
		}
	})
	header.Append(p.back)
	header.Append(p.headline)
	header.Append(p.newConv)
	p.root.Append(header)

	p.notices = newNotices(p)
	p.root.Append(p.notices.root)

	p.body = gtk.NewBox(gtk.OrientationHorizontal, 0)
	p.body.SetVExpand(true)
	p.list = newListPane(p)
	p.hairline = gtk.NewBox(gtk.OrientationVertical, 0)
	p.hairline.AddCSSClass(style.ClassHairline)
	p.detail = newDetailPane(p)
	p.body.Append(p.list.root)
	p.body.Append(p.hairline)
	p.body.Append(p.detail.root)
	p.root.Append(p.body)

	keys := gtk.NewEventControllerKey()
	keys.ConnectKeyPressed(func(keyval, _ uint, state gdk.ModifierType) bool { return p.pageKey(keyval, state) })
	p.root.AddController(keys)

	p.root.ConnectRealize(p.watchLayout)
	p.root.ConnectUnrealize(p.unwatchLayout)
	p.applyLayout()
}

// watchLayout follows the frame clock: after-paint comes after the frame's layout, whatever
// order handlers were connected in, so the page's width read there is settled. Only a frame that
// changed the width, or one after a followed append, posts a check (O(1) otherwise); nothing
// changes widgets during the frame itself, and a hidden page posts nothing.
func (p *Page) watchLayout() {
	if p.closed || p.clock != nil {
		return
	}
	fc := p.root.FrameClock()
	if fc == nil {
		return
	}
	p.clock = gdk.BaseFrameClock(fc)
	p.clockPaint = p.clock.ConnectAfterPaint(func() {
		if p.closed || p.checking || !p.root.Mapped() {
			return
		}
		if p.root.Width() == p.laidOutW && !p.detail.follow {
			return
		}
		p.checking = p.post(p.afterLayout)
	})
}

func (p *Page) unwatchLayout() {
	if p.clock != nil {
		p.clock.HandlerDisconnect(p.clockPaint)
		p.clock = nil
	}
}

// afterLayout runs once a laid-out frame is done: it switches the layout when the page width
// crossed splitMinW and keeps a followed transcript at its end.
func (p *Page) afterLayout() {
	p.checking = false
	p.laidOutW = p.root.Width()
	if l := layoutFor(p.laidOutW, p.layout); l != p.layout {
		p.layout = l
		p.applyLayout()
	}
	p.detail.followTail()
}

// applyLayout shows the panes the layout and the compact choice call for.
func (p *Page) applyLayout() {
	split := p.layout == layoutSplit
	if p.view.SelectedID == "" {
		p.showDetail = false
	}
	listFocused := p.focusIn(p.list.root)
	detailFocused := p.focusIn(p.detail.root) || p.focusIn(p.back)
	p.list.root.SetVisible(split || !p.showDetail)
	p.hairline.SetVisible(split)
	p.detail.root.SetVisible(split || p.showDetail)
	p.back.SetVisible(!split && p.showDetail)
	if split {
		p.list.root.SetSizeRequest(listPaneW, -1)
		p.list.root.SetHExpand(false)
	} else {
		p.list.root.SetSizeRequest(-1, -1)
		p.list.root.SetHExpand(true)
	}
	// Focus never falls out of the page when its pane is hidden.
	switch {
	case listFocused && !p.list.root.Visible():
		p.detail.focusStart()
	case detailFocused && !p.detail.root.Visible():
		p.list.focusSelected()
	}
}

// openDetail brings the selected transcript to the front of a compact page.
func (p *Page) openDetail() {
	if p.closed || p.view.SelectedID == "" || p.layout == layoutSplit {
		return
	}
	p.showDetail = true
	p.applyLayout()
	p.back.GrabFocus()
}

// goBack returns a compact page to the list, focused on the selected row.
func (p *Page) goBack() {
	if p.closed || !p.showDetail {
		return
	}
	if p.view.Delete.ArmedID != "" {
		p.model.CancelDelete() // the question is in the pane being left
	}
	p.showDetail = false
	p.applyLayout()
	p.list.focusSelected()
}

// render shows the model's view. Parts of the tree are touched only when what they show changed:
// a detail-only change never rebuilds the list.
func (p *Page) render() {
	if p.closed {
		return
	}
	v, old, first := p.model.View(), p.view, !p.rendered
	p.view, p.rendered = v, true
	now := p.now()
	p.notices.show(v)
	if first || old.List != v.List || !sameSnapshot(old.Rows, v.Rows) || old.ListNotice != v.ListNotice {
		p.list.show(v, now)
	}
	if first || old.List != v.List || old.Delete != v.Delete || !sameDetail(old.Detail, v.Detail) {
		p.detail.show(old, v, now, first)
	}
	if v.SelectedID == "" && p.showDetail {
		p.goBack()
	}
}

// pageKey handles the keys that work anywhere on the page: Escape steps back.
func (p *Page) pageKey(keyval uint, state gdk.ModifierType) bool {
	if p.closed || keyval != gdk.KEY_Escape || state&gtk.AcceleratorGetDefaultModMask() != 0 {
		return false
	}
	if p.view.Delete.ArmedID != "" {
		p.detail.cancelDelete()
		return true
	}
	if p.showDetail && p.layout == layoutCompact {
		p.goBack()
		return true
	}
	return false
}

// focusUsable puts keyboard focus on a control the user can use now, after the one that had
// it was hidden or turned off: an enabled row (the selected one first), Back on a compact
// transcript, else New conversation.
func (p *Page) focusUsable() {
	switch {
	case p.list.root.Visible() && p.list.focusSelected():
	case p.back.Visible() && p.back.GrabFocus():
	default:
		p.newConv.GrabFocus()
	}
}

// focusIn reports whether keyboard focus is w or inside it.
func (p *Page) focusIn(w gtk.Widgetter) bool {
	r := p.root.Root()
	if r == nil {
		return false
	}
	f := r.Focus()
	if f == nil {
		return false
	}
	// Widget.Native is the widget's GtkNative; identity is the GObject's.
	if coreglib.BaseObject(f).Native() == coreglib.BaseObject(w).Native() {
		return true
	}
	return gtk.BaseWidget(f).IsAncestor(w)
}

// label is a left-aligned label showing text literally: never markup.
func label(text string, classes ...string) *gtk.Label {
	l := gtk.NewLabel(text)
	l.SetXAlign(0)
	for _, c := range classes {
		l.AddCSSClass(c)
	}
	return l
}

// wrapLabel wraps anywhere a word won't fit, so unbroken data never widens the page.
func wrapLabel(text string, classes ...string) *gtk.Label {
	l := label(text, classes...)
	l.SetWrap(true)
	l.SetWrapMode(pango.WrapWordChar)
	return l
}

// textLabel is wrapping text the user can select with the pointer; it stays out of the Tab
// order so a long transcript isn't a hundred stops. It can't take focus at all: selectable
// text that is only not focusable would still stop Tab dead in front of the controls after
// it.
func textLabel(text string, classes ...string) *gtk.Label {
	l := wrapLabel(text, classes...)
	l.SetSelectable(true)
	l.SetCanFocus(false)
	return l
}

// lineLabel is one line that ellipsizes; its natural width is small, so long titles never
// widen a pane.
func lineLabel(text string, classes ...string) *gtk.Label {
	l := label(text, classes...)
	l.SetEllipsize(pango.EllipsizeEnd)
	l.SetSingleLineMode(true)
	l.SetMaxWidthChars(1)
	return l
}

// bound limits a label outside a scrolled area to lines, so the controls after it stay in
// view whatever the text.
func bound(l *gtk.Label, lines int) *gtk.Label {
	l.SetLines(lines)
	l.SetEllipsize(pango.EllipsizeEnd)
	return l
}

func button(text string) *gtk.Button {
	b := gtk.NewButtonWithLabel(text)
	b.SetVAlign(gtk.AlignCenter)
	return b
}

// setText updates a label only when its text changed.
func setText(l *gtk.Label, text string) {
	if l.Text() != text {
		l.SetText(text)
	}
}

func setClass(w gtk.Widgetter, class string, on bool) {
	b := gtk.BaseWidget(w)
	if on {
		b.AddCSSClass(class)
	} else {
		b.RemoveCSSClass(class)
	}
}
