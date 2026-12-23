//go:build linux

package hud

import (
	"log/slog"
	"math"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// layoutLag is how many frames a size change takes to reach the capsule's allocation:
// set in one frame's update phase, laid out in that frame, readable in the next.
const layoutLag = 2

// animate runs the frame clock until the pose, the field, the tint and the input region
// settle. Nothing ticks at rest.
func (h *HUD) animate() {
	if h.closed || h.tickID != 0 {
		return
	}
	h.last = 0
	h.tickID = h.w.capsule.AddTickCallback(h.tick)
}

// dirtyRegion asks the next frames to read the capsule's bounds into the input region,
// after a change the pose does not see: a remap, a new output, a new edge.
func (h *HUD) dirtyRegion() {
	h.syncs = layoutLag
	h.animate()
}

func (h *HUD) tick(_ gtk.Widgetter, clock gdk.FrameClocker) bool {
	if h.closed {
		h.tickID = 0
		return false
	}
	now := gdk.BaseFrameClock(clock).FrameTime()
	var dt time.Duration
	if h.last != 0 && now > h.last {
		dt = time.Duration(now-h.last) * time.Microsecond
	}
	h.last = now

	if !h.pose.Settled() {
		h.pose.Step(dt)
		h.present()
	}
	// An overflowing panel earns its scrollbar once it stops moving, so the scrollbar's
	// minimum height never bends a morph.
	if h.overflow && h.pose.Settled() {
		h.w.setOverflow(true)
	}
	// Draw every frame the mark moved, including the one it settled in.
	if !h.field.Settled() || !h.tint.Done() {
		h.field.Advance(dt)
		h.tint.Advance(dt)
		h.w.field.QueueDraw()
	}
	// wlroots sends a fresh surface its enter-monitor with the commit that shows it, ahead of
	// the frame callbacks that drive this clock. Once layoutLag frames passed without one, the
	// surface is on the output it was on before.
	if h.unplaced > 0 {
		h.unplaced--
	}
	if h.syncs > 0 {
		h.syncs--
		h.syncRegion()
	}

	if h.pose.Gone() {
		h.surface.SetVisible(false)
		h.report(Placement{})
		h.tickID = 0
		return false
	}
	if h.pose.Settled() && h.field.Settled() && h.tint.Done() && h.syncs == 0 {
		h.tickID = 0
		return false
	}
	return true
}

// present pushes the pose to the widgets, touching only what changed this frame. A size
// change queues the input region to follow the new layout.
func (h *HUD) present() {
	sw, sh := h.pose.Stage()
	if sw != h.stageW || sh != h.stageH {
		h.stageW, h.stageH = sw, sh
		h.w.stage.SetSizeRequest(sw, sh)
		h.syncs = layoutLag
	}
	w, ht := h.pose.Size()
	if w != h.sizeW || ht != h.sizeH {
		h.sizeW, h.sizeH = w, ht
		h.w.capsule.SetSizeRequest(w, ht)
		h.syncs = layoutLag
	}
	if op := h.pose.Opacity.Value(); op != h.opacity {
		h.opacity = op
		h.w.capsule.SetOpacity(op)
	}
}

// syncRegion limits pointer input to the capsule as last laid out, so the transparent
// room around it never eats clicks meant for the windows below.
func (h *HUD) syncRegion() {
	native := h.w.win.Widget.Native()
	if native == nil {
		return
	}
	surface := native.Surface()
	if surface == nil {
		return // not realized yet; the next map marks the region dirty again
	}
	bounds, ok := h.w.capsule.ComputeBounds(h.w.win)
	if !ok {
		return
	}
	tx, ty := native.SurfaceTransform()
	r := layout.RoundOut(float64(bounds.X())+tx, float64(bounds.Y())+ty, float64(bounds.Width()), float64(bounds.Height()))
	if r != h.region {
		if h.surface != nil && h.surface.PointerSuppressed() {
			// Suppressed frames still track the visual capsule. The capture participant
			// owns the actual input region and restores these newest bounds, not the
			// bounds the capsule had when suppression began.
			h.region = r
		} else {
			region, err := capsuleInputRegion(r)
			if err != nil {
				// Keep the old cache key so the next layout retries the failed write.
				slog.Warn("hud: input region", "err", err)
				return
			}
			gdk.BaseSurface(surface).SetInputRegion(region)
			h.region = r
		}
	}
	// Every sync, not only a new region: the window can grow or move to another monitor
	// with the capsule at the same place inside it.
	h.locate(surface, r)
}

// draw paints the dot field from the read-only simulation output.
func (h *HUD) draw(_ *gtk.DrawingArea, cr *cairo.Context, width, height int) {
	gr, gg, gb := unit(h.tint.Color())
	wr, wg, wb := unit(style.HUDLabel)
	ox := (float64(width) - dots.Width) / 2
	oy := (float64(height) - dots.Height) / 2
	for i, d := range h.field.Dots() {
		x, y := dots.Center(i%dots.Columns, i/dots.Columns)
		x, y = x+ox, y+oy
		p := d.Power
		if p < 0.04 {
			// The unlit grid: a faint texture that keeps the mark's shape at rest.
			cr.SetSourceRGBA(wr, wg, wb, 0.07)
			cr.Arc(x, y, 0.6, 0, 2*math.Pi)
			cr.Fill()
			continue
		}
		// Fresh light burns whiter at the core; the trail keeps the state's glow.
		k := 0.2 + 0.6*d.Fresh*p
		r, g, b := gr+(wr-gr)*k, gg+(wg-gg)*k, gb+(wb-gb)*k
		if p > 0.55 {
			cr.SetSourceRGBA(r, g, b, 0.2*(p-0.55)/0.45)
			cr.Arc(x, y, 1.9, 0, 2*math.Pi)
			cr.Fill()
		}
		cr.SetSourceRGBA(r, g, b, min(1, 0.25+0.75*p))
		cr.Arc(x, y, 0.55+0.6*p, 0, 2*math.Pi)
		cr.Fill()
	}
}

func unit(c style.RGB) (r, g, b float64) {
	return float64(c.R) / 255, float64(c.G) / 255, float64(c.B) / 255
}
