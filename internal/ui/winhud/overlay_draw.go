package winhud

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// maxAnnotations is the most annotations kept at once; a new one past it drops the oldest.
const maxAnnotations = 64

// liveAnn is an annotation the scene holds, in the order added, to bound how many there are.
type liveAnn struct {
	id      string
	expires time.Time // zero: until cleared or the turn ends
}

// drawState is the overlay's drawings: the shared scene, and per display a layer for the static
// annotations and one for the pulse rings, each its own passive surface made on first use.
// UI-thread state. Changes only update the scene and mark it dirty; tick draws.
type drawState struct {
	model *scene.Model
	show  bool
	live  []liveAnn
	views []*displayView
	// dirty is set by any change; due is the scene's next expiry, zero when none. tick expires
	// the scene only when one of them says so.
	dirty bool
	due   time.Time
}

// displayView is one display's drawing state.
type displayView struct {
	d     display
	marks layer
	rings layer
	// drawn is the draw list last drawn when valid is set; a scene change makes a new list.
	drawn *scene.DrawList
	valid bool
	buf   []scene.Ring

	text      textRaster
	textClose func() error
	textDPI   int
}

// layer is one passive surface and its reused pixels.
type layer struct {
	ref *surfaceRef
	ops surfaceOps
	c   canvas
}

func (d *drawState) init() { d.model = scene.New() }

// annotate adds a under id when drawings are shown and a is valid, dropping the oldest past
// maxAnnotations.
func (d *drawState) annotate(id string, a core.Annotation, at time.Time) {
	if !d.show || !d.model.Add(id, a, at) {
		return
	}
	d.dirty = true
	d.live = slices.DeleteFunc(d.live, func(l liveAnn) bool { return l.id == id })
	var exp time.Time
	if a.TTL > 0 {
		exp = at.Add(a.TTL)
	}
	d.live = append(d.live, liveAnn{id, exp})
	for len(d.live) > maxAnnotations {
		d.model.Clear(d.live[0].id)
		d.live = d.live[1:]
	}
}

func (d *drawState) clear(id string) {
	d.model.Clear(id)
	d.dirty = true
	if id == "" {
		d.live = d.live[:0]
		return
	}
	d.live = slices.DeleteFunc(d.live, func(l liveAnn) bool { return l.id == id })
}

// pulse starts a ring when drawings are shown and fewer than maxPulses run.
func (d *drawState) pulse(p desktop.Point, kind core.PulseKind, at time.Time) {
	if !d.show || d.model.RingCap() >= maxPulses {
		return
	}
	if d.model.Pulse(p, kind, at) {
		d.dirty = true
	}
}

func (d *drawState) setShow(on bool) {
	d.show = on
	d.dirty = true
	if !on {
		d.reset()
	}
}

func (d *drawState) reset() {
	d.model.Reset()
	d.live = d.live[:0]
	d.dirty = true
}

// setDisplays applies a new layout: each display is checked, kept views follow their monitor
// and redraw, and views of monitors that left free their surfaces and fonts. A display of any
// size is accepted: layers are sized to what is drawn and bounded when drawn.
func (d *drawState) setDisplays(ds []display) error {
	outs := make([]desktop.Output, 0, len(ds))
	seen := make(map[string]bool, len(ds))
	for _, x := range ds {
		if x.Out.Name == "" || seen[x.Out.Name] {
			return fmt.Errorf("winhud: display %q is unnamed or repeated", x.Out.Name)
		}
		if x.Dev.empty() || x.Sc.dpi < minDPI || x.Sc.dpi > maxDPI {
			return fmt.Errorf("winhud: display %q has no area or a bad DPI", x.Out.Name)
		}
		seen[x.Out.Name] = true
		outs = append(outs, x.Out)
	}
	var errs []error
	old := make(map[string]*displayView, len(d.views))
	for _, v := range d.views {
		if seen[v.d.Out.Name] {
			old[v.d.Out.Name] = v
			continue
		}
		errs = append(errs, v.close())
	}
	views := make([]*displayView, 0, len(ds))
	for _, x := range ds {
		v := old[x.Out.Name]
		if v == nil {
			v = &displayView{}
		}
		v.d, v.valid = x, false
		views = append(views, v)
	}
	d.views = views
	d.model.SetOutputs(outs)
	d.dirty = true
	return errors.Join(errs...)
}

// tick expires the scene when it changed or a deadline came, draws every display and returns
// the next deadline. Between expiries a frame only samples rings.
func (d *drawState) tick(o *overlay, now time.Time) (time.Time, error) {
	if d.dirty || (!d.due.IsZero() && !now.Before(d.due)) {
		d.due, _ = d.model.Tick(now)
		d.dirty = false
		d.live = slices.DeleteFunc(d.live, func(l liveAnn) bool {
			return !l.expires.IsZero() && !now.Before(l.expires)
		})
	}
	var errs []error
	running := false
	for _, v := range d.views {
		if err := v.drawMarks(o, d); err != nil {
			errs = append(errs, err)
		}
		n, err := v.drawRings(o, d, now)
		if err != nil {
			errs = append(errs, err)
		}
		running = running || n > 0
	}
	next := d.due
	if running {
		if f := now.Add(pulseFrame); next.IsZero() || f.Before(next) {
			next = f
		}
	}
	return next, errors.Join(errs...)
}

// close frees every view's surfaces and fonts.
func (d *drawState) close() error {
	var errs []error
	for _, v := range d.views {
		errs = append(errs, v.close())
	}
	d.views = nil
	d.reset()
	return errors.Join(errs...)
}

// drawMarks brings the annotation layer in line with the display's draw list, only when it
// changed: preparation (fonts, layout, text), pure painting, then presentation. A drawing too
// large to show is hidden and reported once; any other failure is retried at the next tick.
func (v *displayView) drawMarks(o *overlay, d *drawState) error {
	list := d.model.List(v.d.Out.Name)
	if !d.show {
		list = nil
	}
	if v.valid && list == v.drawn {
		return nil
	}
	v.drawn, v.valid = list, true
	list = v.d.inPixels(list)
	box, labels, err := v.prepareMarks(o, list)
	if err == nil && !box.empty() {
		clear(v.marks.c.pix)
		paintMarks(&v.marks.c, box.x0, box.y0, list, labels, v.d.Sc)
		err = v.marks.present(o, v.d.Dev.x0+box.x0, v.d.Dev.y0+box.y0)
	} else if err == nil {
		err = v.marks.hide()
	}
	if err != nil {
		// Only a refusal whose hide was confirmed is final for this list; anything else,
		// including a failed hide, is retried at the next tick.
		herr := v.marks.hide()
		v.valid = errors.Is(err, errDrawingTooLarge) && herr == nil
		return errors.Join(err, herr)
	}
	return nil
}

// prepareMarks lays out list and sizes the layer's pixels for it, making fonts for the display's
// DPI when it has labels. An empty box means nothing to show.
func (v *displayView) prepareMarks(o *overlay, list *scene.DrawList) (pxRect, []annLabel, error) {
	var t textRaster
	if hasLabels(list) {
		var err error
		if t, err = v.textFor(o); err != nil {
			return pxRect{}, nil, err
		}
	}
	box, labels, err := layoutMarks(list, v.d.Dev.w(), v.d.Dev.h(), v.d.Sc, t)
	if err != nil || box.empty() {
		return pxRect{}, nil, err
	}
	if err := v.marks.c.resize(box.w(), box.h()); err != nil {
		return pxRect{}, nil, err
	}
	return box, labels, nil
}

// drawRings draws this frame's rings and reports how many ran.
func (v *displayView) drawRings(o *overlay, d *drawState, now time.Time) (int, error) {
	if !d.show || d.model.RingCap() == 0 {
		return 0, v.rings.hide()
	}
	if n := d.model.RingCap(); cap(v.buf) < n {
		v.buf = make([]scene.Ring, 0, 2*n)
	}
	v.buf = d.model.Rings(v.d.Out.Name, now, v.buf[:0])
	if per := v.d.perUnit(); per != 1 {
		for i := range v.buf {
			v.buf[i].X, v.buf[i].Y = v.buf[i].X*per, v.buf[i].Y*per
		}
	}
	box := ringsBox(v.buf, v.d.Dev.w(), v.d.Dev.h(), v.d.Sc)
	if len(v.buf) == 0 || box.empty() {
		return len(v.buf), v.rings.hide()
	}
	if err := v.rings.c.resize(box.w(), box.h()); err != nil {
		return len(v.buf), errors.Join(overlayWarning{fmt.Errorf("%w: %w", errDrawingTooLarge, err)}, v.rings.hide())
	}
	clear(v.rings.c.pix)
	paintRings(&v.rings.c, box.x0, box.y0, v.buf, v.d.Sc)
	return len(v.buf), v.rings.present(o, v.d.Dev.x0+box.x0, v.d.Dev.y0+box.y0)
}

// perUnit is d's device pixels in one unit of the desktop's layout.
func (d display) perUnit() float64 {
	if d.Per > 0 {
		return d.Per
	}
	return 1
}

// inPixels is list, which the scene lays out in the desktop's units, in d's device pixels. Where
// they are the same it is list itself, which is shared and never changed.
func (d display) inPixels(list *scene.DrawList) *scene.DrawList {
	per := d.perUnit()
	if list == nil || per == 1 {
		return list
	}
	point := func(p desktop.Point) desktop.Point { return desktop.Point{X: p.X * per, Y: p.Y * per} }
	rect := func(r desktop.Rect) desktop.Rect {
		return desktop.Rect{X: r.X * per, Y: r.Y * per, W: r.W * per, H: r.H * per}
	}
	out := *list
	out.Items, out.Holes = slices.Clone(list.Items), slices.Clone(list.Holes)
	for i := range out.Items {
		it := &out.Items[i]
		it.Rect, it.From, it.To = rect(it.Rect), point(it.From), point(it.To)
		it.HeadL, it.HeadR = point(it.HeadL), point(it.HeadR)
	}
	for i := range out.Holes {
		out.Holes[i] = rect(out.Holes[i])
	}
	return &out
}

func hasLabels(list *scene.DrawList) bool {
	if list == nil {
		return false
	}
	for _, it := range list.Items {
		if it.Kind == core.AnnLabel {
			return true
		}
	}
	return false
}

// textFor returns fonts for the display's DPI, made on first use and remade when it changes.
func (v *displayView) textFor(o *overlay) (textRaster, error) {
	if v.text != nil && v.textDPI == v.d.Sc.dpi {
		return v.text, nil
	}
	if err := v.closeText(); err != nil {
		return nil, err
	}
	t, closeFn, err := o.d.NewText(v.d.Sc)
	if err != nil {
		return nil, fmt.Errorf("winhud: label fonts: %w", err)
	}
	if t == nil || closeFn == nil {
		return nil, errNoText
	}
	v.text, v.textClose, v.textDPI = t, closeFn, v.d.Sc.dpi
	return t, nil
}

func (v *displayView) closeText() error {
	if v.textClose == nil {
		return nil
	}
	err := v.textClose()
	v.text, v.textClose, v.textDPI = nil, nil, 0
	return err
}

func (v *displayView) close() error {
	return errors.Join(v.marks.close(), v.rings.close(), v.closeText())
}

// present shows the layer's pixels at device (x, y) and shows it, making its surface first
// when needed. The frame is presented before the show, so the first one seen is current. A
// guard in effect keeps it hidden through the registry.
func (l *layer) present(o *overlay, x, y int) error {
	if l.ref == nil {
		ops, err := o.d.NewPassive()
		if err != nil {
			return fmt.Errorf("winhud: make an overlay surface: %w", err)
		}
		if ops == nil {
			return errors.New("winhud: make an overlay surface: no surface")
		}
		ref, err := o.register(rolePassive, ops)
		if err != nil {
			return errors.Join(err, ops.destroy())
		}
		l.ref, l.ops = ref, ops
	}
	if err := l.ops.present(&l.c, x, y); err != nil {
		return errors.Join(fmt.Errorf("winhud: present overlay: %w", err), l.hide())
	}
	return l.ref.setIntended(true)
}

// hide takes the layer off screen, keeping its surface for reuse. It always goes through the
// registry, which skips the call only when a hidden state was confirmed, so a hide that failed
// before is tried again.
func (l *layer) hide() error {
	if l.ref == nil {
		return nil
	}
	return l.ref.setIntended(false)
}

// close hides, unregisters and destroys the layer's surface.
func (l *layer) close() error {
	if l.ref == nil {
		return nil
	}
	err := errors.Join(l.ref.setIntended(false), l.ref.unregister(), l.ops.destroy())
	l.ref, l.ops = nil, nil
	l.c = canvas{}
	return err
}
