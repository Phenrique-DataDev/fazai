//go:build !windows

package hud

import (
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/layershell"
)

// The overlay canvases share the HUD's layer (both must cover fullscreen windows), and a
// layer surface stacks above everything already mapped on its layer when it maps. The
// overlay keeps out of the capsule's way with what this file reports: where the capsule is,
// so it can leave that area clear, and when the window maps, so it can call Raise after a
// canvas mapped later.

// Placement is where the capsule is. The zero Placement means the capsule is gone.
type Placement struct {
	// Monitor is the monitor the window is on.
	Monitor *gdk.Monitor
	// Edge is the monitor edge the window is anchored to.
	Edge layout.Edge
	// WinW × WinH is the window's size and Rect the capsule as last laid out in it (the
	// input region), all in logical px.
	WinW, WinH int
	Rect       layout.Rect
}

// On is the capsule on a monitor monW × monH logical px, with the origin at its top-left
// corner. It follows the monitor's current size, so a monitor resized under a still window
// recentres it.
func (p Placement) On(monW, monH int) layout.Rect {
	return layout.OnMonitor(p.Edge, monW, monH, p.WinW, p.WinH, p.Rect)
}

// Track reports the capsule to the overlay: placed with every new Placement, mapped each
// time the window maps. Both run on the GTK main thread and must not be nil. A capture that
// hides the window keeps the placement, since the capsule comes back where it was. It is
// cleared once the capsule has faded out.
func (h *HUD) Track(placed func(Placement), mapped func()) {
	h.onPlaced, h.onMapped = placed, mapped
}

// Raise maps the shown window again, on the monitor it is on, so it stacks above canvases
// that mapped after it. It does nothing, and reports false, unless the window is mapped
// now. A window hidden for a capture, one that has faded out and a closed HUD stay as they
// are. A capsule still fading out is raised, as it is on screen until it is gone. The
// keyboard mode, the focused widget and the entry's text survive the remap. Right after a
// fresh map the monitor is not known yet, so the remap leaves the output to the compositor
// as that map did.
func (h *HUD) Raise() bool {
	win := h.w.win
	if h.closed || !win.Visible() || h.pose.Gone() {
		return false
	}
	mon := h.mon
	focus := win.Focus()
	win.SetVisible(false)
	// Pinned while unmapped, so the map puts the window back where it was and not on the
	// focused output. An unknown monitor keeps what the last map was given, and the remap
	// waits for its output again.
	if mon != nil && h.unplaced == 0 {
		layershell.SetMonitor(win, mon)
	} else {
		h.unplaced = layoutLag
	}
	win.SetVisible(true)
	if focus != nil {
		win.SetFocus(focus)
	}
	h.region = layout.Rect{}
	h.dirtyRegion()
	return true
}

// mapped is the window's map signal.
func (h *HUD) mapped() {
	if !h.closed {
		h.onMapped()
	}
}

// entered and left follow the monitor the surface is on from GDK's signals, so nothing on
// the frame path asks GDK for it. Sway sends no leave when the window unmaps, so a fresh map
// on the same output enters nothing either.
func (h *HUD) entered(m *gdk.Monitor) {
	h.mon = m
	h.unplaced = 0
	h.watchMonitor(m)
	h.outputChanged()
}

func (h *HUD) left(m *gdk.Monitor) {
	if monitorID(m) == monitorID(h.mon) {
		h.mon = nil
	}
}

// watchMonitor forgets m once it is unplugged, which a hidden window learns from no other
// signal. Raise never pins a monitor that is gone. A resize of m sends the surface no enter,
// so its geometry is watched too: a shown capsule is bounded again for the new size.
func (h *HUD) watchMonitor(m *gdk.Monitor) {
	if monitorID(m) == monitorID(h.watched) {
		return
	}
	h.unwatch()
	h.watched = m
	h.watch = m.ConnectInvalidate(func() {
		if monitorID(h.mon) == monitorID(m) {
			h.mon = nil
		}
		h.unwatch()
	})
	h.resized = m.NotifyProperty("geometry", func() {
		if monitorID(h.mon) == monitorID(m) {
			h.outputChanged()
		}
	})
}

func (h *HUD) unwatch() {
	if h.watched != nil {
		h.watched.HandlerDisconnect(h.watch)
		h.watched.HandlerDisconnect(h.resized)
		h.watched, h.watch, h.resized = nil, 0, 0
	}
}

// locate reports the capsule's bounds r, in surface coordinates. Until the compositor has
// put the surface on a monitor, including the first frames of a fresh map, the last
// placement stands.
func (h *HUD) locate(surface gdk.Surfacer, r layout.Rect) {
	if h.mon == nil || h.unplaced > 0 || r.Empty() {
		return
	}
	s := gdk.BaseSurface(surface)
	h.report(Placement{Monitor: h.mon, Edge: h.edge, WinW: s.Width(), WinH: s.Height(), Rect: r})
}

// report hands p to the overlay when it differs from the last report. Monitors are compared
// by object, as GDK may hand out a new wrapper for the same monitor.
func (h *HUD) report(p Placement) {
	last := h.placed
	if monitorID(p.Monitor) == monitorID(last.Monitor) && p.Edge == last.Edge &&
		p.WinW == last.WinW && p.WinH == last.WinH && p.Rect == last.Rect {
		return
	}
	h.placed = p
	h.onPlaced(p)
}

func monitorID(m *gdk.Monitor) uintptr {
	if m == nil || m.Object == nil {
		return 0
	}
	return m.Object.Native()
}
