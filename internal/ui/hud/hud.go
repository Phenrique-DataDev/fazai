//go:build linux

// Package hud is the GTK4 capsule: one prewarmed layer-shell overlay window that shows a
// hudmodel.Model. The host installs style.HUDCSS, owns the model, applies events to it and
// calls Refresh; the HUD owns everything after that: input actions against the model, the
// model's timed ticks, motion, capture visibility and teardown. Decisions live in the
// GTK-free layout and dots packages; this package only applies them.
//
// Every method must be called on the GTK main thread.
package hud

import (
	"errors"
	"fmt"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/capture/pointergtk"
	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/layershell"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

var (
	// ErrNilApplication reports a missing GTK application.
	ErrNilApplication = errors.New("hud: a GTK application is required")
	// ErrNilCoordinator reports a missing capture coordinator: every fazai surface must
	// hide for screenshots, so the HUD refuses to exist without one.
	ErrNilCoordinator = errors.New("hud: a capture coordinator is required")
	// ErrNilModel reports a missing model.
	ErrNilModel = errors.New("hud: a model is required")
	// ErrUnsupported reports a compositor without wlr-layer-shell.
	ErrUnsupported = errors.New("hud: the compositor has no layer shell")
)

// namespace is the layer-shell namespace compositors match rules against.
const namespace = "fazai-hud"

// windowClass scopes the HUD's own small stylesheet to its window.
const windowClass = "fazai-hud-window"

// extraCSS is what HUDCSS cannot say because it is scoped under the capsule: the window
// around the capsule is transparent, and the icon-only close box is exactly its target.
const extraCSS = `window.fazai-hud-window { background: none; box-shadow: none; }
.fazai-hud button.fazai-close { min-width: 0; min-height: 0; padding: 0; }
`

// maxTimeout bounds one model timeout; a later deadline is simply rescheduled.
const maxTimeout = time.Hour

// HUD is the capsule window.
type HUD struct {
	model   *hudmodel.Model
	surface *capture.Surface
	pointer *pointergtk.Participant
	w       *widgets
	css     *gtk.CSSProvider
	display *gdk.Display

	edge   layout.Edge
	scene  layout.Scene // the model's current scene
	drawn  layout.Scene // the scene the widgets show; kept while hiding
	pose   layout.Pose
	field  *dots.Field
	tint   layout.Tint
	held   layout.Held
	expand bool // the reply overflows its collapsed lines
	// overflow is that the drawn panel is taller than its capped height; the scrollbar
	// follows once the pose settles.
	overflow bool

	keyboard layout.Keyboard
	tickID   uint
	last     int64 // previous frame time, µs; 0 before the first frame of a run
	sizeW    int
	sizeH    int
	stageW   int
	stageH   int
	opacity  float64
	region   layout.Rect
	syncs    int // frames left to read the capsule's laid-out bounds into the input region

	timeout  coreglib.SourceHandle
	deadline time.Time
	closed   bool

	// The overlay's view of the capsule, see stack.go. mon is the monitor the surface last
	// entered, nil before the first, after it left and once it is unplugged. unplaced counts
	// the frames left before a fresh map, which the compositor puts on an output of its
	// choosing, may take mon as the output it is on. watched is the monitor whose invalidate
	// signal watch is connected to.
	onPlaced func(Placement)
	onMapped func()
	placed   Placement
	mon      *gdk.Monitor
	unplaced int
	watched  *gdk.Monitor
	watch    coreglib.SignalHandle
	resized  coreglib.SignalHandle // watched's geometry notify
}

// New builds the capsule, hidden, as a layer surface on the overlay layer at edge, and registers it with the capture coordinator.
func New(app *gtk.Application, coord *capture.Coordinator, model *hudmodel.Model, edge core.HUDEdge) (*HUD, error) {
	switch {
	case app == nil:
		return nil, ErrNilApplication
	case coord == nil:
		return nil, ErrNilCoordinator
	case model == nil:
		return nil, ErrNilModel
	}
	if !layershell.Supported() {
		return nil, ErrUnsupported
	}
	h := &HUD{
		model:   model,
		w:       buildWidgets(),
		field:   dots.New(),
		tint:    layout.NewTint(style.HUDMuted),
		edge:    layout.ParseEdge(edge),
		opacity: -1,
	}
	// Until the host tracks the capsule, nobody is told.
	h.Track(func(Placement) {}, func() {})
	win := h.w.win
	win.SetApplication(app)
	layershell.Init(win, namespace)
	layershell.SetLayer(win, layershell.LayerOverlay)
	layershell.SetKeyboard(win, layershell.KeyboardNone)
	// Flush against the output edge like the overlay canvases, so the capsule is exactly
	// where the canvases leave it clear. A bar on that edge lies under the capsule.
	layershell.ExclusiveZone(win, -1)
	layershell.SetMonitor(win, nil)
	h.place()

	h.display = win.Widget.Display()
	if h.display != nil {
		h.css = gtk.NewCSSProvider()
		h.css.LoadFromString(extraCSS)
		gtk.StyleContextAddProviderForDisplay(h.display, h.css, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	}

	h.w.field.SetDrawFunc(h.draw)
	h.w.onAnswer = h.answer
	h.connect()

	surface, err := coord.RegisterSurface(h.setMapped)
	if err != nil {
		h.teardown()
		return nil, fmt.Errorf("hud: register capture surface: %w", err)
	}
	h.surface = surface
	pointer, err := pointergtk.NewParticipant(win, h.surface, h.restoreInputRegion)
	if err != nil {
		h.teardown()
		return nil, fmt.Errorf("hud: register pointer participant: %w", err)
	}
	h.pointer = pointer
	return h, nil
}

// Refresh shows the model's current view. It is cheap when nothing visible changed: the
// level feeds the dot field and the rest is compared, not re-laid out.
func (h *HUD) Refresh() {
	if h.closed {
		return
	}
	v := h.model.View()
	h.schedule(v)
	h.field.SetLevel(v.Level)
	s := layout.Present(v)
	if s != h.scene {
		h.apply(s)
	}
	if s.Field == dots.Voice {
		h.animate()
	}
}

// SetEdge moves the capsule to edge.
func (h *HUD) SetEdge(edge core.HUDEdge) {
	if h.closed {
		return
	}
	e := layout.ParseEdge(edge)
	if e == h.edge {
		return
	}
	h.edge = e
	h.place()
}

// Close tears the capsule down: timers and frame callbacks stop, the capture coordinator
// forgets the surface and the window is destroyed. It is idempotent.
func (h *HUD) Close() {
	if h.closed {
		return
	}
	h.teardown()
}

func (h *HUD) teardown() {
	h.report(Placement{})
	h.unwatch()
	h.closed = true
	h.cancelTimeout()
	if h.tickID != 0 {
		h.w.capsule.RemoveTickCallback(h.tickID)
		h.tickID = 0
	}
	if h.pointer != nil {
		h.pointer.Close()
		h.pointer = nil
	}
	if h.surface != nil {
		h.surface.Unregister()
	}
	if h.css != nil && h.display != nil {
		gtk.StyleContextRemoveProviderForDisplay(h.display, h.css)
	}
	h.w.win.Destroy()
}

// place anchors the window to its edge and pads the capsule off it.
func (h *HUD) place() {
	win := h.w.win
	top := h.edge == layout.EdgeTop
	layershell.Anchor(win, layershell.EdgeTop, top)
	layershell.Anchor(win, layershell.EdgeBottom, !top)
	pad := layout.Pad(h.edge)
	h.w.stage.SetMarginTop(pad.Top)
	h.w.stage.SetMarginBottom(pad.Bottom)
	h.w.stage.SetMarginStart(pad.Side)
	h.w.stage.SetMarginEnd(pad.Side)
	if top {
		h.w.capsule.SetVAlign(gtk.AlignStart)
	} else {
		h.w.capsule.SetVAlign(gtk.AlignEnd)
	}
	h.dirtyRegion()
}

// apply moves from the current scene to s.
func (h *HUD) apply(s layout.Scene) {
	prev := h.scene
	h.scene = s
	if s.Shape == layout.Hidden {
		// The widgets keep the last content while it fades out.
		h.setKeyboard(layout.KeyboardNone)
		h.overflow = false
		h.w.setOverflow(false)
		h.pose.Hide()
		h.animate()
		return
	}
	drawn := h.drawn
	h.drawn = s
	h.w.show(drawn, s)

	h.field.SetMode(s.Field)
	// Fresh means gone; a capsule shown again mid-fade morphs from where it is.
	fresh := h.pose.Gone()
	if fresh {
		h.tint.Jump(s.Accent)
	} else {
		h.tint.Set(s.Accent, h.pose.Reduced)
	}

	h.resize(drawn, fresh)
	h.w.field.QueueDraw()

	h.setKeyboard(s.Keyboard)
	h.focus(prev, s)
	if fresh {
		h.surface.SetVisible(true)
	}
	h.animate()
}

// resize sizes the capsule for the drawn scene on the current output. prev is the scene
// the widgets showed before, for telling a streaming reply from a new one.
func (h *HUD) resize(prev layout.Scene, fresh bool) {
	s := h.drawn
	outW, outH := h.output()
	width := layout.Width(s.Shape, outW)
	inner := width - 2*layout.Border
	h.w.content.SetSizeRequest(inner, -1)
	if s.Reply != "" && (!h.expand || !grows(prev, s)) {
		// A streaming reply that already overflows still does; anything else is measured.
		h.expand = h.w.expandable(inner - 2*style.RowInset)
	}
	if s.Reply == "" {
		h.expand = false
	}
	h.w.expand.SetVisible(s.Reply != "" && (h.expand || s.Expanded))
	// Before the panel is measured: a short reply sets the card's height, not its scrollbar.
	h.w.setReplyScrolls(h.expand)

	measured := 0
	if s.Shape == layout.Panel {
		_, measured, _, _ = h.w.content.Measure(gtk.OrientationVertical, inner)
	}
	height := layout.Height(s.Shape, measured, outH)
	h.overflow = overflows(s.Shape, measured, height)
	if !h.overflow {
		// Before the capsule moves: the scrollbar's minimum would hold it open.
		h.w.setOverflow(false)
	}
	h.pose.Show(width, height, fresh)
	h.present()
}

// outputChanged re-bounds a shown capsule once the compositor has put the surface on an
// output, which it only does after the first map, and again whenever it moves.
func (h *HUD) outputChanged() {
	if h.closed || !h.pose.Shown() {
		return
	}
	h.resize(h.drawn, false)
	h.dirtyRegion()
}

// focus puts keyboard focus where the scene needs it. Opening the entry focuses it, empty;
// a new question focuses nothing, so a stray Space cannot press a button for the user.
func (h *HUD) focus(prev, s layout.Scene) {
	switch {
	case s.Entry && !prev.Entry:
		h.w.entry.SetText("")
		h.w.win.SetFocus(h.w.entry)
	case s.Approval.Enabled && (!prev.Approval.Enabled || prev.Approval.ID != s.Approval.ID):
		h.w.win.SetFocus(nil)
	}
}

// setKeyboard asks for keyboard focus only while the entry or a live question is shown.
// Dropping back to none hands focus back to the window the user was in.
func (h *HUD) setKeyboard(k layout.Keyboard) {
	if k == h.keyboard {
		return
	}
	h.keyboard = k
	mode := layershell.KeyboardNone
	if k == layout.KeyboardOnDemand {
		mode = layershell.KeyboardOnDemand
	}
	layershell.SetKeyboard(h.w.win, mode)
	if k == layout.KeyboardNone {
		h.held.Reset()
	}
}

// setMapped is the capture participant: it maps or unmaps the window, on the main loop.
// A fresh map lets the compositor place the surface on the focused output.
func (h *HUD) setMapped(visible bool) {
	if h.closed || visible == h.w.win.Visible() {
		return
	}
	if visible {
		layershell.SetMonitor(h.w.win, nil)
		h.unplaced = layoutLag
	}
	h.w.win.SetVisible(visible)
	if visible {
		// A remapped surface starts with no input region of its own.
		h.region = layout.Rect{}
		h.dirtyRegion()
	}
}

// output is the size of the output the surface is on, or zero before it is placed.
func (h *HUD) output() (w, ht int) {
	native := h.w.win.Widget.Native()
	if native == nil || h.display == nil {
		return 0, 0
	}
	surface := native.Surface()
	if surface == nil {
		return 0, 0
	}
	monitor := h.display.MonitorAtSurface(surface)
	if monitor == nil {
		return 0, 0
	}
	g := monitor.Geometry()
	return g.Width(), g.Height()
}

// schedule arms one timeout for the model's next deadline, replacing a different one.
func (h *HUD) schedule(v hudmodel.View) {
	if !v.HasDeadline {
		h.cancelTimeout()
		return
	}
	if h.timeout != 0 && v.NextDeadline.Equal(h.deadline) {
		return
	}
	h.cancelTimeout()
	wait := min(maxTimeout, max(0, time.Until(v.NextDeadline)))
	// Round up so the model sees its deadline as passed when the timeout fires.
	ms := uint((wait+time.Millisecond-1)/time.Millisecond) + 1
	h.deadline = v.NextDeadline
	h.timeout = coreglib.TimeoutAdd(ms, func() bool {
		h.timeout = 0
		if h.closed {
			return false
		}
		h.model.Tick()
		h.Refresh()
		return false
	})
}

func (h *HUD) cancelTimeout() {
	if h.timeout != 0 {
		coreglib.SourceRemove(h.timeout)
		h.timeout = 0
	}
}
