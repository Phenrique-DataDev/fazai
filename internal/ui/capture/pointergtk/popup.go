//go:build linux

package pointergtk

import (
	"errors"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

// errPopupStillMapped reports a popup native that did not reach its local unmap
// before the parent commit that proves compositor processing may start.
var errPopupStillMapped = errors.New("pointergtk: a popup is still mapped")

// popupTarget is one mapped native popup found in the window's widget tree. A
// GtkPopover is closed through its owning API. Other native popups, notably
// GTK's private tooltip window, are hidden through the public widget API.
type popupTarget struct {
	widget  *gtk.Widget
	popover *gtk.Popover
	surface *gdk.Surface
}

// collectPopups walks the widget tree once in postorder, so nested popups are
// closed before their parents without a sorting pass. Unmapped subtrees cannot
// present a compositor surface and are left untouched.
func collectPopups(root gtk.Widgetter) []*popupTarget {
	var targets []*popupTarget
	collectPopupBranch(popupBaseWidget(root), &targets)
	return targets
}

func collectPopupBranch(base *gtk.Widget, targets *[]*popupTarget) {
	if base == nil || !base.Mapped() {
		return
	}
	child := base.FirstChild()
	for child != nil {
		childBase := popupBaseWidget(child)
		if childBase == nil {
			break
		}
		collectPopupBranch(childBase, targets)
		child = childBase.NextSibling()
	}
	if target, ok := newPopupTarget(base); ok {
		*targets = append(*targets, target)
	}
}

func popupBaseWidget(widget gtk.Widgetter) *gtk.Widget {
	if widget == nil {
		return nil
	}
	base := gtk.BaseWidget(widget)
	if !widgetLive(base) {
		return nil
	}
	return base
}

func widgetLive(widget *gtk.Widget) bool {
	return widget != nil && widget.Object != nil && widget.Object.Native() != 0
}

// newPopupTarget recognizes native popup widgets by public GType interfaces.
// The concrete tooltip class is private, but it is a GtkNative with a GdkPopup
// surface, so no private type, reflection or type walk is needed.
func newPopupTarget(base *gtk.Widget) (*popupTarget, bool) {
	object := base.Object
	if !object.IsA(gtk.GTypeNativeSurface) {
		return nil, false
	}
	native := base.Native()
	if native == nil {
		return nil, false
	}
	surfacer := native.Surface()
	if surfacer == nil {
		return nil, false
	}
	surface := gdk.BaseSurface(surfacer)
	if !surfaceLive(surface) || !surface.Object.IsA(gdk.GTypePopup) {
		return nil, false
	}

	var popover *gtk.Popover
	if object.IsA(gtk.GTypePopover) {
		casted := object.CastType(gtk.GTypePopover)
		if casted != nil {
			popover, _ = casted.(*gtk.Popover)
		}
	}
	return &popupTarget{widget: base, popover: popover, surface: surface}, true
}

func surfaceLive(surface *gdk.Surface) bool {
	return surface != nil && surface.Object != nil && surface.Object.Native() != 0 && !surface.IsDestroyed()
}

func (t *popupTarget) needsClose() bool {
	if t == nil || !widgetLive(t.widget) {
		return false
	}
	return t.widget.Visible() || t.widget.Mapped() || surfaceMapped(t.surface)
}

func (t *popupTarget) close() {
	if t == nil || !widgetLive(t.widget) {
		return
	}
	if t.popover != nil {
		t.popover.Popdown()
		return
	}
	t.widget.SetVisible(false)
}

func (t *popupTarget) unmapped() bool {
	if t == nil {
		return true
	}
	if widgetLive(t.widget) && t.widget.Mapped() {
		return false
	}
	return !surfaceMapped(t.surface)
}

func surfaceMapped(surface *gdk.Surface) bool {
	return surfaceLive(surface) && surface.Mapped()
}

// dismissPopups closes every acquisition-time target before any confirming
// parent commit starts. GTK's popover and widget hide paths unmap synchronously;
// a native left mapped after those paths is a safe acquisition failure, never
// something the participant may acknowledge early or wait for without bound.
func (p *Participant) dismissPopups(pending *pendingApply) {
	targets := collectPopups(p.win)
	if len(targets) == 0 {
		return
	}
	pending.popupClose = true
	defer func() { pending.popupClose = false }()

	for _, target := range targets {
		if target.needsClose() {
			target.close()
		}
		// Closing a popup can synchronously emit application or GTK callbacks that
		// unmap the parent, supersede the apply, or tear the participant down.
		if p.closed || p.pending != pending {
			return
		}
	}
	if err := verifyPopupsUnmapped(targets); err != nil {
		p.finishPending(err)
	}
}

func verifyPopupsUnmapped(targets []*popupTarget) error {
	for _, target := range targets {
		if !target.unmapped() {
			return errPopupStillMapped
		}
	}
	return nil
}
