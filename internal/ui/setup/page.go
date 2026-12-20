//go:build !windows

package setup

import (
	"strings"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Page is the Setup page of the main window: the health checks with their fixes, the niri
// shortcuts to copy and the autostart hint. It is confined to the GTK main thread. The
// window builds it lazily, routes every event to Apply and calls Open on each presentation;
// the page never subscribes, probes or runs anything itself.
type Page struct {
	ctl core.Controller

	model  *Model   // nil until the first Open
	shown  pageView // what the widgets show; compared to skip redundant updates
	closed bool

	root       *gtk.Box
	scroll     *gtk.ScrolledWindow
	recheck    *gtk.Button
	summary    *gtk.Label
	rows       [numChecks]*checkRow
	compositor *gtk.Label
	doctor     *gtk.Label
	binds      *gtk.Label
	command    *gtk.Label
	copy       *gtk.Button
	copied     *gtk.Label

	handlers []handler
}

type handler struct {
	button *gtk.Button
	id     coreglib.SignalHandle
}

// New builds the page on the GTK main thread. It reads nothing from ctl until the first
// Open. post is the window's main-loop dispatch; Setup has no background work (Status and
// Recheck never block), so it is accepted for the shared page signature only.
func New(ctl core.Controller, post func(func()) bool) *Page {
	_ = post
	p := &Page{ctl: ctl}
	p.build()
	return p
}

// Root is the page's widget for the window's content panel.
func (p *Page) Root() gtk.Widgetter { return p.root }

// Open runs whenever the window presents or navigates to the page. The first Open takes
// the health snapshot from Status; after that Apply keeps it current, so later Opens only
// clear the copy confirmation.
func (p *Page) Open() {
	if p.closed {
		return
	}
	if p.model == nil {
		p.model = NewModel(p.ctl.Status())
		p.render()
	}
	p.copied.SetVisible(false)
}

// Apply takes every event the window routes; only EvHealth after the first Open changes the
// page, and only when the shown copy changes.
func (p *Page) Apply(ev core.Event) {
	if p.closed || p.model == nil || ev.Kind != core.EvHealth {
		return
	}
	p.model.Apply(ev)
	p.render()
}

// Close releases the page's callbacks for good: buttons stop reaching the controller, marks
// stop drawing, and later Open and Apply calls do nothing.
func (p *Page) Close() {
	if p.closed {
		return
	}
	p.closed = true
	for _, h := range p.handlers {
		h.button.HandlerDisconnect(h.id)
	}
	p.handlers = nil
	for _, r := range p.rows {
		r.mark.area.SetDrawFunc(nil)
	}
}

// onRecheck asks the controller to run the checks again, once per activation; the result
// arrives later as EvHealth through Apply.
func (p *Page) onRecheck() {
	if p.closed {
		return
	}
	p.ctl.Recheck()
}

// onCopy puts the exact bindings on the clipboard. It runs only on the user's own press or
// activation of Copy bindings, never on its own.
func (p *Page) onCopy() {
	if p.closed {
		return
	}
	p.copy.Clipboard().SetText(Binds)
	p.copied.SetVisible(true)
	p.copy.Announce(copybook.Text(copybook.SetupBindsCopied), gtk.AccessibleAnnouncementPriorityMedium)
}

// render brings the widgets in line with the model, touching nothing when the shown copy is
// unchanged.
func (p *Page) render() {
	v := present(p.model.View())
	if v == p.shown {
		return
	}
	p.shown = v
	p.summary.SetText(v.summary)
	for i, rv := range v.rows {
		p.rows[i].show(rv)
	}
	setNote(p.compositor, v.compositor)
	setNote(p.doctor, v.doctor)
}

func setNote(l *gtk.Label, s string) {
	l.SetText(s)
	l.SetVisible(s != "")
}

func (p *Page) connect(b *gtk.Button, fn func()) {
	p.handlers = append(p.handlers, handler{button: b, id: b.ConnectClicked(fn)})
}

func (p *Page) build() {
	p.root = gtk.NewBox(gtk.OrientationVertical, 0)
	p.root.SetHExpand(true)
	p.root.SetVExpand(true)

	header := gtk.NewBox(gtk.OrientationHorizontal, style.LabelGap)
	header.AddCSSClass(style.ClassHeader)
	headline := label(copybook.Text(copybook.SetupHeadline), style.ClassHeadline)
	headline.SetHExpand(true)
	headline.SetVAlign(gtk.AlignCenter)
	p.recheck = gtk.NewButtonWithLabel(copybook.Text(copybook.SetupRecheck))
	p.recheck.AddCSSClass(style.ClassPrimary)
	p.recheck.SetVAlign(gtk.AlignCenter)
	p.connect(p.recheck, p.onRecheck)
	header.Append(headline)
	header.Append(p.recheck)

	content := gtk.NewBox(gtk.OrientationVertical, style.SectionGap)
	content.SetMarginStart(style.Gutter)
	content.SetMarginEnd(style.Gutter)
	content.SetMarginBottom(style.Gutter)
	content.Append(p.checksSection())
	content.Append(p.bindsSection())
	content.Append(p.startupSection())

	p.scroll = gtk.NewScrolledWindow()
	p.scroll.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)
	p.scroll.SetHExpand(true)
	p.scroll.SetVExpand(true)
	p.scroll.SetChild(content)

	p.root.Append(header)
	p.root.Append(p.scroll)
}

func (p *Page) checksSection() *gtk.Box {
	p.summary = wrapped("", style.ClassDescription)
	p.summary.AddCSSClass(style.ClassTabular)
	card := gtk.NewBox(gtk.OrientationVertical, 0)
	card.AddCSSClass(style.ClassCard)
	for i := range p.rows {
		if i > 0 {
			card.Append(hairline())
		}
		p.rows[i] = newCheckRow()
		card.Append(p.rows[i].box)
	}
	p.compositor = wrapped("", style.ClassDescription)
	p.doctor = wrapped("", style.ClassDescription)
	p.compositor.SetVisible(false)
	p.doctor.SetVisible(false)
	return section(
		label(copybook.Text(copybook.SetupIntro), style.ClassTitle),
		p.summary, card, p.compositor, p.doctor,
	)
}

func (p *Page) bindsSection() *gtk.Box {
	// The trailing newline is for pasting; on screen it would be an empty last line.
	p.binds = mono(strings.TrimSuffix(Binds, "\n"))
	p.copy = gtk.NewButtonWithLabel(copybook.Text(copybook.SetupBindsCopy))
	p.copy.UpdateProperty([]gtk.AccessibleProperty{gtk.AccessiblePropertyLabel},
		[]coreglib.Value{*coreglib.NewValue(copybook.Text(copybook.SetupA11yCopyBinds))})
	p.connect(p.copy, p.onCopy)
	p.copied = label(copybook.Text(copybook.SetupBindsCopied), style.ClassMeta)
	p.copied.SetVAlign(gtk.AlignCenter)
	p.copied.SetVisible(false)
	actions := gtk.NewBox(gtk.OrientationHorizontal, style.LabelGap)
	actions.Append(p.copy)
	actions.Append(p.copied)
	return section(
		label(copybook.Text(copybook.SetupBindsTitle), style.ClassTitle),
		wrapped(copybook.Text(copybook.SetupBindsIntro), style.ClassDescription),
		codeCard(p.binds),
		wrapped(copybook.Text(copybook.SetupBindsTalk), style.ClassDescription),
		wrapped(copybook.Text(copybook.SetupBindsType), style.ClassDescription),
		actions,
	)
}

// startupSection shows the autostart command as text to copy by hand: the page never runs it.
func (p *Page) startupSection() *gtk.Box {
	p.command = mono(copybook.Text(copybook.SetupStartupCommand))
	return section(
		label(copybook.Text(copybook.SetupStartupTitle), style.ClassTitle),
		wrapped(copybook.Text(copybook.SetupStartupHint), style.ClassDescription),
		codeCard(p.command),
	)
}

func section(children ...gtk.Widgetter) *gtk.Box {
	b := gtk.NewBox(gtk.OrientationVertical, style.LabelGap)
	for _, c := range children {
		b.Append(c)
	}
	return b
}

// label is literal text: never markup, so backend text cannot style itself.
func label(text, class string) *gtk.Label {
	l := gtk.NewLabel(text)
	l.SetUseMarkup(false)
	l.SetXAlign(0)
	l.AddCSSClass(class)
	return l
}

// wrapped is a label that wraps at words, or anywhere in a word too long for the line, so
// long fixes and paths never widen the page.
func wrapped(text, class string) *gtk.Label {
	l := label(text, class)
	l.SetWrap(true)
	l.SetWrapMode(pango.WrapWordChar)
	return l
}

// mono is selectable code: the user can copy any part of it by hand.
func mono(text string) *gtk.Label {
	return selectable(wrapped(text, style.ClassMono))
}

// selectable makes l selectable text that takes keyboard focus. Its padding
// (style.SelectablePad) holds the focus ring; callers take it off l's margins, so the text
// sits where it would without it.
func selectable(l *gtk.Label) *gtk.Label {
	l.SetSelectable(true)
	l.AddCSSClass(style.ClassSelectable)
	return l
}

func codeCard(code *gtk.Label) *gtk.Box {
	code.SetMarginStart(style.RowInset - style.SelectablePad)
	code.SetMarginEnd(style.RowInset - style.SelectablePad)
	code.SetMarginTop(style.Space12 - style.SelectablePad)
	code.SetMarginBottom(style.Space12 - style.SelectablePad)
	card := gtk.NewBox(gtk.OrientationVertical, 0)
	card.AddCSSClass(style.ClassCard)
	card.Append(code)
	return card
}

func hairline() *gtk.Separator {
	s := gtk.NewSeparator(gtk.OrientationHorizontal)
	s.AddCSSClass(style.ClassHairline)
	return s
}

// checkRow is one health check: mark, title, optional tag and the failing check's text.
type checkRow struct {
	box    *gtk.Box
	mark   *mark
	title  *gtk.Label
	tag    *gtk.Label
	detail *gtk.Label
}

func newCheckRow() *checkRow {
	r := &checkRow{mark: newMark()}
	r.title = wrapped("", style.ClassRowTitle)
	r.title.SetHExpand(true)
	r.tag = label(copybook.Text(copybook.SetupOptional), style.ClassMeta)
	r.tag.SetVAlign(gtk.AlignCenter)
	r.tag.SetVisible(false)
	r.detail = selectable(wrapped("", style.ClassDescription))
	r.detail.SetVisible(false)
	// The detail's text lines up under the title, past the mark column.
	r.detail.SetMarginStart(style.IconSize + markGap - style.SelectablePad)

	// The mark centers on the title line, so marks stay aligned in one column whether or
	// not a row shows its fix below.
	line := gtk.NewBox(gtk.OrientationHorizontal, markGap)
	r.mark.area.SetVAlign(gtk.AlignCenter)
	line.Append(r.mark.area)
	line.Append(r.title)
	line.Append(r.tag)

	r.box = gtk.NewBox(gtk.OrientationVertical, 0)
	r.box.AddCSSClass(style.ClassRow)
	// The detail's padding (SelectablePad) stands in for the Space2 gap under the title.
	inner := gtk.NewBox(gtk.OrientationVertical, 0)
	inner.SetVAlign(gtk.AlignCenter)
	inner.SetVExpand(true)
	inner.Append(line)
	inner.Append(r.detail)
	r.box.Append(inner)
	return r
}

// markGap separates the mark column from the row's text.
const markGap = style.Space12

func (r *checkRow) show(v rowView) {
	r.title.SetText(v.title)
	r.tag.SetVisible(v.optional)
	r.detail.SetText(v.detail)
	r.detail.SetVisible(v.detail != "")
	r.mark.set(v.mark, v.markName)
}
