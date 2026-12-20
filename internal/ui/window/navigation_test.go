//go:build !windows

package window

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
)

// fakePage records every call the router makes on it into a shared journal.
type fakePage struct {
	id  PageID
	log *[]string
}

func (p *fakePage) Root() gtk.Widgetter { return nil }
func (p *fakePage) Open()               { p.note("open") }
func (p *fakePage) Close()              { p.note("close") }
func (p *fakePage) Apply(ev core.Event) { p.note("apply " + ev.Text) }
func (p *fakePage) note(s string)       { *p.log = append(*p.log, p.id.String()+" "+s) }

// routerRig is a router over fake pages; its journal interleaves builds, attaches,
// selections and page calls in the order they happened.
type routerRig struct {
	r   *router
	log []string
}

func newRig(t *testing.T) *routerRig {
	t.Helper()
	g := &routerRig{}
	factory := func(id PageID) Factory {
		return func() Page {
			g.log = append(g.log, id.String()+" build")
			return &fakePage{id: id, log: &g.log}
		}
	}
	r, err := newRouter(Factories{
		Conversations: factory(PageConversations),
		Settings:      factory(PageSettings),
		Setup:         factory(PageSetup),
	}, func(id PageID, p Page) {
		if p.(*fakePage).id != id {
			t.Errorf("attach of %v got the %v page", id, p.(*fakePage).id)
		}
		g.log = append(g.log, id.String()+" attach")
	}, func(id PageID) {
		g.log = append(g.log, id.String()+" select")
	})
	if err != nil {
		t.Fatal(err)
	}
	g.r = r
	return g
}

// take returns the journal since the last take and clears it.
func (g *routerRig) take() []string {
	out := g.log
	g.log = nil
	return out
}

func (g *routerRig) expect(t *testing.T, step string, want ...string) {
	t.Helper()
	if got := g.take(); !slices.Equal(got, want) {
		t.Fatalf("%s:\n got  %q\n want %q", step, got, want)
	}
}

func TestRouterRejectsMissingFactories(t *testing.T) {
	page := func() Page { return nil }
	for _, c := range []struct {
		name string
		f    Factories
	}{
		{"conversations", Factories{Settings: page, Setup: page}},
		{"settings", Factories{Conversations: page, Setup: page}},
		{"setup", Factories{Conversations: page, Settings: page}},
	} {
		_, err := newRouter(c.f, func(PageID, Page) {}, func(PageID) {})
		if err == nil || !strings.Contains(err.Error(), c.name) {
			t.Errorf("missing %s factory: got %v, want an error naming it", c.name, err)
		}
	}
	if _, err := newRouter(Factories{}, func(PageID, Page) {}, func(PageID) {}); err == nil {
		t.Error("no factories: got nil error")
	}
}

func TestRouterBuildsNothingUntilShown(t *testing.T) {
	g := newRig(t)
	g.r.apply(core.Event{Kind: core.EvNotice, Text: "early"})
	g.r.hide()
	g.expect(t, "before the first show")

	g.r.show()
	g.expect(t, "first show", "conversations build", "conversations attach", "conversations select", "conversations open")
	g.r.show()
	g.expect(t, "show while shown")
}

func TestRouterBuildsEachPageOnceAndOpensOnEachVisit(t *testing.T) {
	g := newRig(t)
	g.r.show()
	g.take()

	g.r.navigate(PageSettings)
	g.expect(t, "to settings", "settings build", "settings attach", "settings select", "settings open")
	g.r.navigate(PageSettings)
	g.expect(t, "settings again")
	g.r.navigate(PageConversations)
	g.expect(t, "back to conversations", "conversations select", "conversations open")
	g.r.navigate(PageSettings)
	g.expect(t, "settings, built", "settings select", "settings open")
	g.r.navigate(PageID(-1))
	g.r.navigate(pageCount)
	g.expect(t, "invalid pages")
	if g.r.current != PageSettings {
		t.Fatalf("current is %v after invalid navigation, want settings", g.r.current)
	}
}

func TestRouterHiddenNavigationOpensOnShow(t *testing.T) {
	g := newRig(t)
	// OpenSetup before the window was ever shown: Setup is the first page, not Conversations.
	g.r.navigate(PageSetup)
	g.expect(t, "hidden navigate", "setup build", "setup attach", "setup select")
	g.r.show()
	g.expect(t, "show", "setup open")

	g.r.hide()
	g.r.navigate(PageSettings)
	g.expect(t, "navigate while hidden", "settings build", "settings attach", "settings select")
	g.r.show()
	g.expect(t, "show again", "settings open")
}

func TestRouterAppliesOnlyToBuiltPagesInOrder(t *testing.T) {
	g := newRig(t)
	g.r.show()
	g.r.navigate(PageSetup)
	g.take()

	for i := range 3 {
		g.r.apply(core.Event{Kind: core.EvNotice, Text: fmt.Sprint(i)})
	}
	g.expect(t, "apply", "conversations apply 0", "setup apply 0", "conversations apply 1", "setup apply 1",
		"conversations apply 2", "setup apply 2")

	// Hidden pages and a hidden window keep receiving events.
	g.r.hide()
	g.r.apply(core.Event{Kind: core.EvHealth, Text: "h"})
	g.expect(t, "apply while hidden", "conversations apply h", "setup apply h")
}

func TestRouterCloseClosesBuiltPagesOnce(t *testing.T) {
	g := newRig(t)
	g.r.show()
	g.r.navigate(PageSettings)
	g.take()

	g.r.close()
	g.expect(t, "close", "conversations close", "settings close")

	g.r.close()
	g.r.show()
	g.r.navigate(PageSetup)
	g.r.apply(core.Event{Kind: core.EvNotice, Text: "late"})
	g.r.hide()
	g.expect(t, "calls after close")
	if g.r.shown {
		t.Fatal("a closed router reports shown")
	}
}
