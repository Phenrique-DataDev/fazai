//go:build !windows

package window

import (
	"fmt"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
)

// PageID names one of the window's pages, in sidebar order.
type PageID int

const (
	PageConversations PageID = iota
	PageSettings
	PageSetup

	pageCount
)

func (id PageID) valid() bool { return id >= 0 && id < pageCount }

func (id PageID) String() string {
	switch id {
	case PageConversations:
		return "conversations"
	case PageSettings:
		return "settings"
	case PageSetup:
		return "setup"
	}
	return fmt.Sprintf("page(%d)", int(id))
}

// Page is one pane of the window. The window calls every method on the GTK main thread.
// Open runs each time the page becomes the one shown while the window is shown; Apply
// receives controller events once the page exists, also while it or the window is hidden;
// Close runs once, when the window is closed for good, and must release every callback
// the page holds.
type Page interface {
	Root() gtk.Widgetter
	Open()
	Apply(core.Event)
	Close()
}

// Factory builds a page. It runs on the GTK main thread the first time the page is shown,
// never before, and at most once per window.
type Factory func() Page

// Factories builds the window's pages. Every one is required.
type Factories struct {
	Conversations Factory
	Settings      Factory
	Setup         Factory
}

func (f Factories) byID() [pageCount]Factory {
	return [pageCount]Factory{
		PageConversations: f.Conversations,
		PageSettings:      f.Settings,
		PageSetup:         f.Setup,
	}
}

// router owns page lifetime and which page is current, apart from GTK so it can be tested
// without a display. attach puts a freshly built page's root into the window; selected
// tells the window which page is current after it changed.
type router struct {
	factories [pageCount]Factory
	built     [pageCount]Page
	current   PageID // -1 until the first page is chosen
	shown     bool
	closed    bool

	attach   func(PageID, Page)
	selected func(PageID)
}

func newRouter(f Factories, attach func(PageID, Page), selected func(PageID)) (*router, error) {
	r := &router{factories: f.byID(), current: -1, attach: attach, selected: selected}
	for id, build := range r.factories {
		if build == nil {
			return nil, fmt.Errorf("window: the %s page factory is required", PageID(id))
		}
	}
	return r, nil
}

// page returns the built page for id, building and attaching it on first use.
func (r *router) page(id PageID) Page {
	if p := r.built[id]; p != nil {
		return p
	}
	p := r.factories[id]()
	r.built[id] = p
	r.attach(id, p)
	return p
}

// navigate makes id the current page, built if it wasn't. The page opens now if the
// window is shown, otherwise when it is.
func (r *router) navigate(id PageID) {
	if r.closed || !id.valid() || id == r.current {
		return
	}
	p := r.page(id)
	r.current = id
	r.selected(id)
	if r.shown {
		p.Open()
	}
}

// show marks the window shown and opens the current page, Conversations at first.
// Showing a shown window changes nothing.
func (r *router) show() {
	if r.closed || r.shown {
		return
	}
	r.shown = true
	if r.current < 0 {
		r.navigate(PageConversations)
		return
	}
	r.built[r.current].Open()
}

// hide marks the window hidden; pages stay built and keep receiving events.
func (r *router) hide() { r.shown = false }

// apply forwards ev to the pages built so far, in sidebar order. It never builds one.
func (r *router) apply(ev core.Event) {
	if r.closed {
		return
	}
	for _, p := range r.built {
		if p != nil {
			p.Apply(ev)
		}
	}
}

// close closes every built page once. Every later call is a no-op.
func (r *router) close() {
	if r.closed {
		return
	}
	r.closed = true
	r.shown = false
	for id, p := range r.built {
		if p != nil {
			r.built[id] = nil
			p.Close()
		}
	}
}
