//go:build windows

package winhud

import (
	"context"
	"log/slog"
	"math"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	pulseRadius   = 28 // logical px, design.md: ring expands 0 → 28 px
	pulseDuration = 450 * time.Millisecond
	pulseStroke   = 2.5
	annStroke     = 3
	annMargin     = 12
)

var annSeq atomic.Uint64

type pulse struct {
	hwnd  uintptr
	x, y  int // center, desktop pixels
	scale float64
	start time.Time
	col   rgb
}

type annotation struct {
	a core.Annotation
}

// overlayState is the UI thread's drawings: one click-through window for the annotations and one
// small window per running pulse.
type overlayState struct {
	ann     uintptr
	annOn   bool
	anns    map[string]annotation
	order   []string
	pulses  map[uintptr]*pulse
	animate func()
	hidden  bool
}

func (o *overlayState) destroy() {
	for h := range o.pulses {
		procDestroyWindow.Call(h)
	}
	o.pulses = nil
	if o.ann != 0 {
		procDestroyWindow.Call(o.ann)
		o.ann = 0
	}
}

func annColor(name string) rgb {
	switch name {
	case "warn":
		return colWaiting
	case "ok":
		return colDone
	}
	return colThinking
}

func pulseColor(k core.PulseKind) rgb {
	if k == core.PulseType {
		return colThinking
	}
	return colActing
}

// overlayAPI is core.Overlay on top of the UI. Its methods run on any goroutine and hand the work
// to the UI thread.
type overlayAPI UI

var _ core.Overlay = (*overlayAPI)(nil)

func (o *overlayAPI) ui() *UI { return (*UI)(o) }

// Annotate draws a, returns its id at once and draws it on the UI thread.
func (o *overlayAPI) Annotate(a core.Annotation) string {
	id := "ann-" + strconv.FormatUint(annSeq.Add(1), 10)
	u := o.ui()
	if !u.call(func() { u.addAnnotation(id, a) }) {
		return id
	}
	if a.TTL > 0 {
		time.AfterFunc(a.TTL, func() { u.call(func() { u.ov.clearAnnotations(id); u.redrawAnnotations() }) })
	}
	return id
}

// ClearAnnotations removes one annotation, or all with "".
func (o *overlayAPI) ClearAnnotations(id string) {
	u := o.ui()
	u.call(func() { u.ov.clearAnnotations(id); u.redrawAnnotations() })
}

// Pulse shows the "about to act here" ring at p.
func (o *overlayAPI) Pulse(p desktop.Point, kind core.PulseKind) {
	u := o.ui()
	u.call(func() { u.startPulse(p, kind) })
}

// HideForCapture runs fn with every fazai window out of the picture. Where the window manager
// already excludes them from capture (Windows 10 2004+) nothing changes on screen; otherwise the
// windows hide and fn runs once the compositor has presented the hidden frame.
func (o *overlayAPI) HideForCapture(ctx context.Context, fn func() error) error {
	u := o.ui()
	if u.excluded.Load() {
		return fn()
	}
	hidden := make(chan struct{})
	if !u.call(func() { u.hideAll(); close(hidden) }) {
		return fn()
	}
	defer u.call(u.restoreAll)
	select {
	case <-hidden:
	case <-ctx.Done():
		return ctx.Err()
	}
	return fn()
}

func (u *UI) hideAll() {
	u.hidden++
	if u.hidden > 1 {
		return
	}
	u.hide()
	u.ov.hidden = true
	if u.ov.annOn {
		procShowWindow.Call(u.ov.ann, swHide)
	}
	for h := range u.ov.pulses {
		procShowWindow.Call(h, swHide)
	}
	dwmFlush()
}

func (u *UI) restoreAll() {
	if u.hidden == 0 {
		return
	}
	u.hidden--
	if u.hidden > 0 {
		return
	}
	u.ov.hidden = false
	if u.ov.annOn {
		procShowWindow.Call(u.ov.ann, swShowNoActivate)
	}
	for h := range u.ov.pulses {
		procShowWindow.Call(h, swShowNoActivate)
	}
	u.render()
}

func (o *overlayState) clearAnnotations(id string) {
	if id == "" {
		o.anns = map[string]annotation{}
		o.order = nil
		return
	}
	delete(o.anns, id)
	for i, v := range o.order {
		if v == id {
			o.order = append(o.order[:i], o.order[i+1:]...)
			break
		}
	}
}

func (u *UI) addAnnotation(id string, a core.Annotation) {
	u.ov.anns[id] = annotation{a: a}
	u.ov.order = append(u.ov.order, id)
	u.redrawAnnotations()
}

// annBounds is the area an annotation paints, in desktop pixels.
func annBounds(a core.Annotation) desktop.Rect {
	switch a.Kind {
	case core.AnnArrow:
		x0, y0 := min(a.From.X, a.To.X), min(a.From.Y, a.To.Y)
		return grow(desktop.Rect{X: x0, Y: y0, W: math.Abs(a.To.X - a.From.X), H: math.Abs(a.To.Y - a.From.Y)}, 20)
	case core.AnnLabel:
		return desktop.Rect{X: a.From.X - 4, Y: a.From.Y - 4, W: 440, H: 48}
	case core.AnnHighlight:
		r, _ := monitorRect(monitorAt(a.Rect.Center()))
		return desktop.Rect{X: float64(r.Left), Y: float64(r.Top), W: float64(r.Right - r.Left), H: float64(r.Bottom - r.Top)}
	}
	return grow(a.Rect, annMargin)
}

func grow(r desktop.Rect, d float64) desktop.Rect {
	return desktop.Rect{X: r.X - d, Y: r.Y - d, W: r.W + 2*d, H: r.H + 2*d}
}

func union(a, b desktop.Rect) desktop.Rect {
	if a.Empty() {
		return b
	}
	x0, y0 := min(a.X, b.X), min(a.Y, b.Y)
	x1, y1 := max(a.X+a.W, b.X+b.W), max(a.Y+a.H, b.Y+b.H)
	return desktop.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

func monitorAt(p desktop.Point) uintptr {
	pt := uintptr(uint32(int32(p.X))) | uintptr(uint32(int32(p.Y)))<<32
	hm, _, _ := procMonitorFromPoint.Call(pt, monitorNearest)
	return hm
}

// redrawAnnotations repaints the annotation window over the union of every annotation.
func (u *UI) redrawAnnotations() {
	o := &u.ov
	if len(o.order) == 0 {
		if o.annOn {
			procShowWindow.Call(o.ann, swHide)
			o.annOn = false
		}
		return
	}
	var box desktop.Rect
	for _, id := range o.order {
		box = union(box, annBounds(o.anns[id].a))
	}
	bx, by := int(math.Floor(box.X)), int(math.Floor(box.Y))
	c := newCanvas(int(math.Ceil(box.W))+1, int(math.Ceil(box.H))+1)
	for _, id := range o.order {
		u.paintAnnotation(c, o.anns[id].a, float64(bx), float64(by))
	}
	if err := present(o.ann, c, bx, by); err != nil {
		slog.Warn("winhud: drawing annotations failed", "err", err)
		return
	}
	if !o.annOn && !o.hidden {
		procShowWindow.Call(o.ann, swShowNoActivate)
		o.annOn = true
	}
}

func (u *UI) paintAnnotation(c *canvas, a core.Annotation, ox, oy float64) {
	col := annColor(a.Color)
	_, k := monitorRect(monitorAt(a.Rect.Center()))
	lw := annStroke * k
	r := desktop.Rect{X: a.Rect.X - ox, Y: a.Rect.Y - oy, W: a.Rect.W, H: a.Rect.H}
	switch a.Kind {
	case core.AnnCircle:
		g := grow(r, 6*k)
		c.strokeEllipse(g.X, g.Y, g.W, g.H, lw, col, 1)
	case core.AnnRect:
		g := grow(r, 4*k)
		c.strokeRoundRect(g.X, g.Y, g.W, g.H, 8*k, lw, col, 1)
	case core.AnnArrow:
		x0, y0, x1, y1 := a.From.X-ox, a.From.Y-oy, a.To.X-ox, a.To.Y-oy
		c.line(x0, y0, x1, y1, lw, col, 1)
		ang := math.Atan2(y1-y0, x1-x0)
		for _, d := range []float64{-0.5, 0.5} {
			c.line(x1, y1, x1-14*k*math.Cos(ang+d), y1-14*k*math.Sin(ang+d), lw, col, 1)
		}
	case core.AnnLabel:
		t, err := newTextRenderer(k)
		if err != nil {
			return
		}
		defer t.free()
		s := oneLine(a.Text)
		w, h := t.extent(s, fontTitle)
		w = min(w, c.w-int(16*k))
		x, y := a.From.X-ox, a.From.Y-oy
		c.fillRoundRect(x, y, float64(w)+16*k, float64(h)+12*k, 8*k, colPlate, 0.95)
		c.strokeRoundRect(x, y, float64(w)+16*k, float64(h)+12*k, 8*k, 1.5*k, col, 1)
		t.draw(c, s, fontTitle, colLabel, int(x+8*k), int(y+6*k), h)
	case core.AnnHighlight:
		c.dimExcept(int(r.X), int(r.Y), int(r.W), int(r.H), 0.45)
		c.strokeRoundRect(r.X, r.Y, r.W, r.H, 8*k, lw, col, 1)
	}
}

func (u *UI) startPulse(p desktop.Point, kind core.PulseKind) {
	_, k := monitorRect(monitorAt(p))
	h, err := createLayered(wsExTransparent)
	if err != nil {
		slog.Warn("winhud: pulse window", "err", err)
		return
	}
	excludeFromCapture(h)
	pl := &pulse{hwnd: h, x: int(p.X), y: int(p.Y), scale: k, start: time.Now(), col: pulseColor(kind)}
	u.ov.pulses[h] = pl
	u.drawPulse(pl, 0)
	if !u.ov.hidden {
		procShowWindow.Call(h, swShowNoActivate)
	}
	if len(u.ov.pulses) == 1 {
		u.ov.animate = u.animatePulses
		procSetTimer.Call(u.ov.ann, timerAnim, frameMs, 0)
	}
}

func (u *UI) drawPulse(p *pulse, t float64) {
	size := int(math.Ceil(2 * (pulseRadius + 4) * p.scale))
	c := newCanvas(size, size)
	r := pulseRadius * p.scale * (1 - math.Pow(1-t, 3)) // ease out
	if r > 0.5 {
		c.strokeEllipse(float64(size)/2-r, float64(size)/2-r, 2*r, 2*r, pulseStroke*p.scale, p.col, 1-t)
	}
	c.fillEllipse(float64(size)/2-3*p.scale, float64(size)/2-3*p.scale, 6*p.scale, 6*p.scale, p.col, 1-t)
	_ = present(p.hwnd, c, p.x-size/2, p.y-size/2)
}

func (u *UI) animatePulses() {
	for h, p := range u.ov.pulses {
		t := float64(time.Since(p.start)) / float64(pulseDuration)
		if t >= 1 {
			procDestroyWindow.Call(h)
			delete(u.ov.pulses, h)
			continue
		}
		u.drawPulse(p, t)
	}
	if len(u.ov.pulses) == 0 {
		procKillTimer.Call(u.ov.ann, timerAnim)
	}
}
