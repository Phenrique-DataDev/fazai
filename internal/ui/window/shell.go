//go:build !windows

package window

import (
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// navItem is one sidebar entry: its copy and a restrained symbolic icon from the icon theme.
type navItem struct {
	label copybook.Key
	icon  string
}

var navItems = [pageCount]navItem{
	PageConversations: {copybook.WindowNavConversations, "document-open-recent-symbolic"},
	PageSettings:      {copybook.WindowNavSettings, "preferences-system-symbolic"},
	PageSetup:         {copybook.WindowNavSetup, "applications-utilities-symbolic"},
}

// navPressName names the page buttons' press gesture, apart from GtkButton's own.
const navPressName = "fazai-nav-press"

// shell is the window's widget tree: a SidebarW sidebar with the brand row (which is also
// the window's drag handle and carries the window controls) and the page buttons, then the
// raised panel holding the pages. Pages own their header and scrolling; the shell never
// scrolls, so each page scrolls on its own.
type shell struct {
	root   *gtk.Box
	nav    [pageCount]*gtk.ToggleButton
	stack  *gtk.Stack
	cur    PageID // -1 before the first page is shown
	closed bool   // set by close: deferred work finds the widgets gone
}

// newShell builds the tree. pressed runs when a page button is pressed or activated from
// the keyboard; it must make that page current (see selectPage).
func newShell(pressed func(PageID)) *shell {
	s := &shell{cur: -1}

	content := gtk.NewBox(gtk.OrientationVertical, 0)
	content.AddCSSClass(style.ClassSidebar)
	content.SetSizeRequest(style.SidebarW, -1)
	content.Append(brandRow())
	content.Append(s.navList(pressed))
	// A scrolled window that never scrolls and does not propagate its child's natural size
	// asks for the child's minimum as its natural size too: the column is SidebarW wide
	// whatever the labels or the window controls would like, as long as they can shrink to
	// it (the name ellipsizes, the controls are compact).
	sidebar := gtk.NewScrolledWindow()
	sidebar.SetPolicy(gtk.PolicyNever, gtk.PolicyNever)
	sidebar.SetPropagateNaturalWidth(false)
	sidebar.SetPropagateNaturalHeight(false)
	sidebar.SetHExpand(false)
	sidebar.SetChild(content)

	// The panel stays clear of the window edge by the same step on every free side, and
	// clips its pages to its rounded corners.
	panel := gtk.NewBox(gtk.OrientationVertical, 0)
	panel.AddCSSClass(style.ClassPanel)
	panel.SetHExpand(true)
	panel.SetVExpand(true)
	panel.SetMarginTop(style.Space8)
	panel.SetMarginEnd(style.Space8)
	panel.SetMarginBottom(style.Space8)
	panel.SetOverflow(gtk.OverflowHidden)

	// Not homogeneous: only the visible page is measured, so a page shown once never
	// inflates the window's size. No transition: navigation is instant.
	s.stack = gtk.NewStack()
	s.stack.SetHhomogeneous(false)
	s.stack.SetVhomogeneous(false)
	s.stack.SetInterpolateSize(false)
	s.stack.SetTransitionType(gtk.StackTransitionTypeNone)
	s.stack.SetHExpand(true)
	s.stack.SetVExpand(true)
	panel.Append(s.stack)

	s.root = gtk.NewBox(gtk.OrientationHorizontal, 0)
	s.root.Append(sidebar)
	s.root.Append(panel)
	return s
}

// brandRow is the sidebar's top row: the product name between the window controls GTK
// places by the desktop's decoration layout. It is the window's drag handle, so the window
// needs no titlebar. The name ellipsizes before it can widen the sidebar.
func brandRow() gtk.Widgetter {
	row := gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	row.SetSizeRequest(-1, style.HeaderH)
	// Level with the page header, which starts at the panel's top margin.
	row.SetMarginTop(style.Space8)
	row.SetMarginStart(style.Space8 + style.Space12) // the nav icons' column
	row.SetMarginEnd(style.Space8)

	start := gtk.NewWindowControls(gtk.PackStart)
	start.SetVAlign(gtk.AlignCenter)
	name := gtk.NewLabel(copybook.Text(copybook.WindowTitle))
	name.AddCSSClass(style.ClassTitle)
	name.SetXAlign(0)
	name.SetEllipsize(pango.EllipsizeEnd)
	name.SetHExpand(true)
	name.SetVAlign(gtk.AlignCenter)
	end := gtk.NewWindowControls(gtk.PackEnd)
	end.SetVAlign(gtk.AlignCenter)
	row.Append(start)
	row.Append(name)
	row.Append(end)

	handle := gtk.NewWindowHandle()
	handle.SetChild(row)
	return handle
}

// navList builds the grouped page buttons. Grouped toggle buttons give assistive
// technology a pressed state on the current page; selection lands on press.
func (s *shell) navList(pressed func(PageID)) gtk.Widgetter {
	list := gtk.NewBox(gtk.OrientationVertical, style.Space2)
	list.SetMarginStart(style.Space8)
	list.SetMarginEnd(style.Space8)
	accessibleLabel(list, copybook.Text(copybook.WindowNav))

	for i, item := range navItems {
		id := PageID(i)
		b := gtk.NewToggleButton()
		b.AddCSSClass(style.ClassNav)
		b.SetChild(navContent(item))
		accessibleLabel(b, copybook.Text(item.label))
		if id > 0 {
			b.SetGroup(s.nav[0])
		}

		// Capture phase, so the page changes on press, before the button sees the release.
		click := gtk.NewGestureClick()
		click.SetName(navPressName)
		click.SetButton(1)
		click.SetPropagationPhase(gtk.PhaseCapture)
		click.ConnectPressed(func(int, float64, float64) { pressed(id) })
		b.AddController(click)

		// Keyboard activation turns a button on. A button turning off is the group handing
		// the selection to another one, which happens before the new one is on, so it is
		// checked once that is settled (see reassert), never from inside the toggle.
		b.ConnectToggled(func() {
			if b.Active() {
				pressed(id)
				return
			}
			coreglib.IdleAdd(func() { s.reassert(id) })
		})
		s.nav[id] = b
		list.Append(b)
	}
	return list
}

func navContent(item navItem) gtk.Widgetter {
	row := gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	icon := gtk.NewImageFromIconName(item.icon)
	icon.SetPixelSize(style.IconSize)
	label := gtk.NewLabel(copybook.Text(item.label))
	label.SetXAlign(0)
	label.SetEllipsize(pango.EllipsizeEnd)
	label.SetHExpand(true)
	row.Append(icon)
	row.Append(label)
	return row
}

// reassert turns a page button back on if it is still the current page's: grouped toggle
// buttons never untoggle the active one on click, and this keeps that true whatever GTK
// does. A button that went off because another page became current stays off.
func (s *shell) reassert(id PageID) {
	if !s.closed && s.cur == id && !s.nav[id].Active() {
		s.nav[id].SetActive(true)
	}
}

// selectPage marks id as current in the sidebar and shows its root in the panel. The
// router calls it after the current page changed, so the toggle this causes finds id
// already current and does nothing.
func (s *shell) selectPage(id PageID, root gtk.Widgetter) {
	s.cur = id
	for i, b := range s.nav {
		if PageID(i) == id {
			b.AddCSSClass(style.ClassSelected)
		} else {
			b.RemoveCSSClass(style.ClassSelected)
		}
	}
	if !s.nav[id].Active() {
		s.nav[id].SetActive(true)
	}
	s.stack.SetVisibleChild(root)
}

// attach adds a freshly built page's root to the panel.
func (s *shell) attach(root gtk.Widgetter) {
	s.stack.AddChild(root)
}

func accessibleLabel(a interface {
	UpdateProperty([]gtk.AccessibleProperty, []coreglib.Value)
}, text string) {
	a.UpdateProperty([]gtk.AccessibleProperty{gtk.AccessiblePropertyLabel}, []coreglib.Value{*coreglib.NewValue(text)})
}
