//go:build !windows

package canvas

import (
	"errors"
	"fmt"
	"math"

	"github.com/diamondburned/gotk4/pkg/cairo"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/layershell"
)

var (
	// ErrNilApplication reports a missing GTK application.
	ErrNilApplication = errors.New("canvas: a GTK application is required")
	// ErrNilCoordinator reports a missing capture coordinator: every canvas must hide for
	// captures.
	ErrNilCoordinator = errors.New("canvas: a capture coordinator is required")
	// ErrNilPaint reports a missing paint callback.
	ErrNilPaint = errors.New("canvas: a paint callback is required")
	// ErrNoDisplay reports that GTK has no display open.
	ErrNoDisplay = errors.New("canvas: no display")
	// ErrUnsupported reports a compositor without wlr-layer-shell.
	ErrUnsupported = errors.New("canvas: the compositor does not offer layer-shell")

	errMonitorGone = errors.New("monitor is gone")
)

// Paint draws one output's canvas: out as last reported, w and h the canvas size in
// logical pixels. It runs inside the GTK draw and must not change state.
type Paint func(out desktop.Output, cr *cairo.Context, w, h int)

// surfaceName is the layer-shell namespace and the windows' CSS class.
const surfaceName = "fazai-canvas"

const css = `window.` + surfaceName + `, window.` + surfaceName + ` > drawingarea { background: none; box-shadow: none; }`

// New observes the display's monitors and returns their canvas set, with no window built
// yet. It must run on the GTK main thread after GTK is initialized.
func New(app *gtk.Application, coord *capture.Coordinator, paint Paint, cb Callbacks) (*Set, error) {
	switch {
	case app == nil:
		return nil, ErrNilApplication
	case coord == nil:
		return nil, ErrNilCoordinator
	case paint == nil:
		return nil, ErrNilPaint
	}
	display := gdk.DisplayGetDefault()
	if display == nil {
		return nil, ErrNoDisplay
	}
	if !layershell.Supported() {
		return nil, ErrUnsupported
	}
	p := &gtkPlatform{
		app:     app,
		coord:   coord,
		paint:   paint,
		display: display,
		list:    display.Monitors(),
		css:     gtk.NewCSSProvider(),
		w:       newMonitorWatch(idle),
	}
	p.css.LoadFromString(css)
	gtk.StyleContextAddProviderForDisplay(display, p.css, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	return newSet(p, cb), nil
}

// MonitorKey returns the key of m's output, matched by monitor identity rather than by
// geometry, so mirrored or overlapping outputs never stand in for each other. It reports
// false for a nil monitor, one the set does not track and after Close.
func (s *Set) MonitorKey(m *gdk.Monitor) (string, bool) {
	if m == nil || m.Object == nil {
		return "", false
	}
	return s.keyOf(m.Object.Native())
}

func idle(fn func()) func() {
	h := coreglib.IdleAdd(fn)
	return func() { coreglib.SourceRemove(h) }
}

type gtkPlatform struct {
	app     *gtk.Application
	coord   *capture.Coordinator
	paint   Paint
	display *gdk.Display
	list    *gio.ListModel
	css     *gtk.CSSProvider
	w       *monitorWatch
	// mons holds every monitor in the list, usable or not. The reference keeps each
	// GObject, and so its address (the id), alive while it is tracked.
	mons map[uintptr]*gdk.Monitor
}

func (p *gtkPlatform) monitors() []monitor {
	n := p.list.NItems()
	mons := make(map[uintptr]*gdk.Monitor, n)
	items := make([]watchItem, 0, n)
	var out []monitor
	for i := uint(0); i < n; i++ {
		obj := p.list.Item(i)
		if obj == nil {
			continue
		}
		m := &gdk.Monitor{Object: obj}
		id := obj.Native()
		mons[id] = m
		items = append(items, watchItem{id: id, src: gdkMonitor{m}})
		if mon, ok := describe(id, m); ok {
			out = append(out, mon)
		}
	}
	p.mons = mons
	p.w.sync(items)
	return out
}

// describe reads a monitor that is valid and has complete metrics. GDK can list a monitor
// before its geometry or scale arrive; it is left out, and watched, until they do.
func describe(id uintptr, m *gdk.Monitor) (monitor, bool) {
	if !m.IsValid() {
		return monitor{}, false
	}
	g := m.Geometry()
	scale := m.Scale()
	if g == nil || g.Width() <= 0 || g.Height() <= 0 || !(scale > 0) || math.IsInf(scale, 0) {
		return monitor{}, false
	}
	return monitor{
		id:   id,
		base: baseKey(m.Connector(), m.Description()),
		out: desktop.Output{
			Label:   m.Description(),
			Logical: desktop.Rect{X: float64(g.X()), Y: float64(g.Y()), W: float64(g.Width()), H: float64(g.Height())},
			Scale:   scale,
		},
	}, true
}

func (p *gtkPlatform) watch(changed func()) func() {
	p.w.start(changed)
	h := p.list.ConnectItemsChanged(func(_, _, _ uint) { p.w.now() })
	return func() {
		p.list.HandlerDisconnect(h)
		p.w.close()
		p.mons = nil
		gtk.StyleContextRemoveProviderForDisplay(p.display, p.css)
	}
}

func (p *gtkPlatform) newWindow(m monitor, h hooks) (window, error) {
	gm := p.mons[m.id]
	if gm == nil || !gm.IsValid() {
		return nil, errMonitorGone
	}
	s, err := newGTKSurface(p.app, gm)
	if err != nil {
		return nil, err
	}
	w, err := newCanvasWindow(s, p.coord, h)
	if err != nil {
		return nil, fmt.Errorf("register capture surface: %w", err)
	}
	s.bind(w, func(cr *cairo.Context, width, height int) { p.paint(h.output(), cr, width, height) })
	return w, nil
}

type gdkMonitor struct{ m *gdk.Monitor }

func (g gdkMonitor) subscribe(now, later func()) func() {
	o := g.m.Object
	hs := []coreglib.SignalHandle{g.m.ConnectInvalidate(now)}
	for _, prop := range []string{"geometry", "scale", "scale-factor", "connector", "description"} {
		hs = append(hs, o.NotifyProperty(prop, later))
	}
	return func() {
		for _, h := range hs {
			o.HandlerDisconnect(h)
		}
	}
}

// gtkSurface is a transparent overlay-layer window pinned to one monitor: all edges
// anchored, ignoring exclusive zones, never focused or targeted, with no input region.
type gtkSurface struct {
	win   *gtk.Window
	area  *gtk.DrawingArea
	empty *cairo.Region // built once; GDK copies it
	conns []coreglib.SignalHandle
}

var _ surface = (*gtkSurface)(nil)

func newGTKSurface(app *gtk.Application, m *gdk.Monitor) (*gtkSurface, error) {
	empty, err := cairo.RegionCreate()
	if err != nil {
		return nil, fmt.Errorf("empty input region: %w", err)
	}
	area := gtk.NewDrawingArea()
	area.SetHExpand(true)
	area.SetVExpand(true)
	area.SetCanTarget(false)
	area.SetFocusable(false)

	win := gtk.NewWindow()
	win.SetApplication(app)
	win.SetDecorated(false)
	win.SetFocusable(false)
	win.SetCanFocus(false)
	win.SetCanTarget(false)
	win.AddCSSClass(surfaceName)
	win.SetChild(area)

	layershell.Init(win, surfaceName)
	layershell.SetLayer(win, layershell.LayerOverlay)
	for _, e := range []layershell.Edge{layershell.EdgeLeft, layershell.EdgeRight, layershell.EdgeTop, layershell.EdgeBottom} {
		layershell.Anchor(win, e, true)
	}
	layershell.ExclusiveZone(win, -1)
	layershell.SetKeyboard(win, layershell.KeyboardNone)
	layershell.SetMonitor(win, m)
	return &gtkSurface{win: win, area: area, empty: empty}, nil
}

// bind connects the window's lifecycle to w and the draw to paint.
func (s *gtkSurface) bind(w *canvasWindow, paint func(cr *cairo.Context, width, height int)) {
	s.area.SetDrawFunc(func(_ *gtk.DrawingArea, cr *cairo.Context, width, height int) {
		if !w.dead {
			paint(cr, width, height)
		}
	})
	s.conns = append(s.conns,
		s.win.ConnectRealize(w.onRealize),
		s.win.ConnectMap(w.onMap),
		s.win.ConnectUnmap(w.onUnmap),
	)
}

func (s *gtkSurface) setMapped(on bool) { s.win.SetVisible(on) }
func (s *gtkSurface) visible() bool     { return s.win.Visible() }
func (s *gtkSurface) queueDraw()        { s.area.QueueDraw() }

func (s *gtkSurface) clearInput() {
	if native := s.win.Widget.Native(); native != nil {
		if sf := native.Surface(); sf != nil {
			gdk.BaseSurface(sf).SetInputRegion(s.empty)
		}
	}
}

func (s *gtkSurface) addTick(fn func(micros int64)) func() {
	id := s.area.AddTickCallback(func(_ gtk.Widgetter, clock gdk.FrameClocker) bool {
		fn(gdk.BaseFrameClock(clock).FrameTime())
		return true
	})
	return func() { s.area.RemoveTickCallback(id) }
}

func (s *gtkSurface) destroy() {
	o := coreglib.BaseObject(s.win)
	for _, h := range s.conns {
		o.HandlerDisconnect(h)
	}
	s.conns = nil
	// The draw closure holds the window and the hooks: release it so a destroyed canvas
	// does not keep them reachable through the GObject's callback box.
	s.area.SetDrawFunc(nil)
	s.win.Destroy()
}
