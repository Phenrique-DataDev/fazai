//go:build linux

// Package pointergtk applies capture pointer suppression to one GTK native surface.
package pointergtk

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gdkwayland/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/capture"
)

// confirmationTimeout is a failure deadline, never a success heuristic: an occluded
// surface may never receive another frame callback, so the wait must not be unbounded.
const confirmationTimeout = 2 * time.Second

var (
	// ErrNoWaylandSurface reports that the native surface cannot use GDK's public
	// Wayland commit forcing API. fazai is Wayland-only; other backends are unsupported
	// rather than silently pretending the barrier exists.
	ErrNoWaylandSurface = errors.New("pointergtk: GDK Wayland surface is unavailable")
	// errUnconfirmed reports that the compositor did not confirm the commit carrying an
	// input-region change before the asynchronous deadline.
	errUnconfirmed = errors.New("pointergtk: input region commit was not confirmed")
	errNoClock     = errors.New("pointergtk: native surface has no frame clock")
	errClosed      = errors.New("pointergtk: participant is closed")
)

// RestoreRegion produces the surface's normal input region on the GTK main thread. A nil
// region means GDK's default, the whole surface. The callback may queue layout work whose
// result must be committed in the same frame; the participant confirms that commit.
type RestoreRegion func() (*cairo.Region, error)

type pendingApply struct {
	ignore  bool
	done    func(error)
	timings *gdk.FrameTimings
	queued  bool

	// popupClose is true for the whole synchronous acquisition-time popup
	// dismissal, including callbacks it reenters, so none of those callbacks
	// can start the confirming parent commit early.
	popupClose bool
}

// Participant is the GTK half of one capture.Surface pointer participant. It is not
// thread-safe: every method is called on the GTK main thread, directly or by the capture
// coordinator's main-thread dispatch.
type Participant struct {
	win     *gtk.Window
	reg     *capture.Surface
	restore RestoreRegion
	timeout time.Duration

	empty *cairo.Region

	winHandles   []coreglib.SignalHandle
	surface      *gdk.Surface
	wayland      *gdkwayland.WaylandSurface
	clock        *gdk.FrameClock
	layoutHandle coreglib.SignalHandle
	mappedHandle coreglib.SignalHandle
	beforeHandle coreglib.SignalHandle
	updateHandle coreglib.SignalHandle
	updating     bool
	pending      *pendingApply
	timer        coreglib.SourceHandle
	registered   bool
	closed       bool
}

// NewParticipant registers p as surface's pointer handler. restore must be stable for the
// life of win and is called only on the GTK main thread.
func NewParticipant(win *gtk.Window, surface *capture.Surface, restore RestoreRegion) (*Participant, error) {
	switch {
	case win == nil:
		return nil, errors.New("pointergtk: a GTK window is required")
	case surface == nil:
		return nil, errors.New("pointergtk: a capture surface is required")
	case restore == nil:
		return nil, errors.New("pointergtk: an input region restore callback is required")
	}
	empty, err := cairo.RegionCreate()
	if err != nil {
		return nil, fmt.Errorf("pointergtk: empty input region: %w", err)
	}
	p := &Participant{
		win:     win,
		reg:     surface,
		restore: restore,
		timeout: confirmationTimeout,
		empty:   empty,
	}
	p.winHandles = append(p.winHandles,
		win.ConnectRealize(p.prepareNative),
		win.ConnectMap(p.prepareNative),
		win.ConnectUnmap(p.unmapped),
		win.ConnectUnrealize(p.unrealized),
	)
	p.attachSurface()
	if err := surface.SetPointerHandler(p.apply); err != nil {
		p.disconnectWindow()
		p.detachSurface()
		return nil, fmt.Errorf("pointergtk: register pointer handler: %w", err)
	}
	p.registered = true
	return p, nil
}

// Close removes the participant and every per-object callback. It is idempotent.
func (p *Participant) Close() {
	if p == nil || p.closed {
		return
	}
	p.closed = true
	if p.registered {
		// Coordinator shutdown can already have removed every handler; removal is
		// idempotent and its error is not useful during teardown.
		_ = p.reg.SetPointerHandler(nil)
		p.registered = false
	}
	p.disconnectWindow()
	p.detachSurface()
}

func (p *Participant) disconnectWindow() {
	for _, handle := range p.winHandles {
		p.win.HandlerDisconnect(handle)
	}
	p.winHandles = nil
}

// apply is the capture.PointerHandler. A newer intent supersedes an unconfirmed older one:
// the coordinator has already moved to a newer generation, so completing the stale apply
// nil is safer than reporting an intentional supersede as a user-visible failure.
func (p *Participant) apply(ignore bool, done func(error)) {
	if p.closed {
		done(errClosed)
		return
	}
	p.attachSurface()
	p.syncLayoutHook(ignore)
	p.finishPending(nil)

	pending := &pendingApply{ignore: ignore, done: done}
	p.pending = pending
	p.armTimer()
	if ignore {
		p.dismissPopups(pending)
	}
	p.continueApply(pending)
}

// continueApply starts the region commit only after any acquisition-time popup
// dismissal has locally unmapped every popup native. If the participant was
// torn down or the apply was superseded reentrantly, the stale continuation is inert.
func (p *Participant) continueApply(pending *pendingApply) {
	if p.closed || p.pending != pending || pending.popupClose {
		return
	}
	mapped := p.surface != nil && p.surface.Mapped()
	if p.surface != nil && !mapped {
		if err := p.writeRegion(pending.ignore); err != nil {
			p.finishPending(err)
			return
		}
	}
	if !mapped {
		// Hidden surfaces cannot receive pointer input. The write above is pending
		// wl_surface state and the realize/map hooks repeat it before the first visible
		// commit. A visible but still unconfigured surface is kept pending instead: its
		// first frame may already be in flight, so only a post-map commit is proof.
		if p.surface == nil || !p.win.Visible() {
			p.finishPending(nil)
		}
		return
	}
	p.commitPending()
}

// prepareNative runs before the first frame of a realize or remap. A suppressed region is
// double-buffered wl_surface state, so writing it here makes the first visible commit carry
// it atomically; if the surface is already mapped, commitPending forces a later commit.
// Normal regions are left to their owners unless a restore apply is already pending.
func (p *Participant) prepareNative() {
	if p.closed {
		return
	}
	p.attachSurface()
	suppressed := p.reg.PointerSuppressed()
	p.syncLayoutHook(suppressed)
	// A mapped native surface forces its input region through commitPending so the
	// double-buffered write is committed and confirmed by the compositor. Writing here
	// first would only make commitPending repeat the same region write.
	if p.pending != nil && p.surface != nil && p.surface.Mapped() {
		p.commitPending()
		return
	}
	// Before the first visible commit, writing the double-buffered region is enough:
	// that commit carries it atomically. An unmapped pending apply still gets its
	// region written so the first frame after it maps starts with the right shape.
	ignore := suppressed
	if p.pending != nil {
		ignore = p.pending.ignore
	}
	if p.pending == nil && !ignore {
		return
	}
	if err := p.writeRegion(ignore); err != nil {
		if p.pending != nil {
			p.finishPending(err)
		} else {
			slog.Warn("pointergtk: prepare input region", "err", err)
		}
	}
}

func (p *Participant) unmapped() {
	p.finishPending(nil)
}

func (p *Participant) unrealized() {
	p.detachSurface()
}

func (p *Participant) attachSurface() {
	if p.closed {
		return
	}
	native := p.win.Widget.Native()
	if native == nil {
		return
	}
	nativeSurface := native.Surface()
	if nativeSurface == nil {
		return
	}
	surface := gdk.BaseSurface(nativeSurface)
	if p.surface != nil && p.surface.Object.Native() == surface.Object.Native() {
		return
	}
	p.detachSurface()

	p.surface = surface
	p.wayland = castWayland(surface)
	p.mappedHandle = surface.NotifyProperty("mapped", p.mappedChanged)
	p.clock = frameClock(surface)
}

// syncLayoutHook connects the native layout hook only while this participant's suppression
// has actually been pushed. Idle native layouts then never call into the participant or
// take the coordinator lock; restoration, teardown and surface replacement remove it. It
// must run on the GTK main thread.
func (p *Participant) syncLayoutHook(ignore bool) {
	if p.closed || p.surface == nil || !ignore {
		p.removeLayoutHook()
		return
	}
	if p.layoutHandle == 0 {
		// ConnectAfter is required, not just stylistic: GtkNative's own layout handler can
		// rewrite a decorated toplevel's hit bounds, and suppression must win that same frame.
		p.layoutHandle = p.surface.ConnectAfter("layout", func(_, _ int) { p.layoutChanged() })
	}
}

func (p *Participant) removeLayoutHook() {
	if p.layoutHandle == 0 {
		return
	}
	if p.surface != nil {
		p.surface.HandlerDisconnect(p.layoutHandle)
	}
	p.layoutHandle = 0
}

// frameClock guards the binding as well as the nil case: gotk4 panics if the native getter
// returns NULL. Realized GDK surfaces normally have a clock, but a missing one must become
// an asynchronous apply error rather than crash the GTK thread.
func frameClock(surface *gdk.Surface) (clock *gdk.FrameClock) {
	defer func() {
		if recover() != nil {
			clock = nil
		}
	}()
	clocker := surface.FrameClock()
	if clocker == nil {
		return nil
	}
	return gdk.BaseFrameClock(clocker)
}

func (p *Participant) detachSurface() {
	p.finishPending(nil)
	p.removeLayoutHook()
	if p.surface != nil && p.mappedHandle != 0 {
		p.surface.HandlerDisconnect(p.mappedHandle)
		p.mappedHandle = 0
	}
	p.surface = nil
	p.wayland = nil
	p.clock = nil
}

func castWayland(surface *gdk.Surface) *gdkwayland.WaylandSurface {
	if surface == nil || surface.Object == nil || !surface.Object.IsA(gdkwayland.GTypeWaylandSurface) {
		return nil
	}
	casted, ok := surface.Object.CastType(gdkwayland.GTypeWaylandSurface).(*gdkwayland.WaylandSurface)
	if !ok {
		return nil
	}
	return casted
}

// layoutChanged runs after GTK's native layout handler while suppression is installed. It
// makes the last pre-paint input-region write empty again and forces that frame to commit.
func (p *Participant) layoutChanged() {
	if p.closed || p.surface == nil {
		return
	}
	p.surface.SetInputRegion(p.empty)
	if p.wayland != nil {
		p.wayland.ForceNextCommit()
	}
	p.surface.QueueRender()
}

func (p *Participant) mappedChanged() {
	if p.closed || p.surface == nil {
		return
	}
	if !p.surface.Mapped() {
		p.finishPending(nil)
		return
	}
	p.commitPending()
}

func (p *Participant) writeRegion(ignore bool) error {
	if p.surface == nil {
		return nil
	}
	region := p.empty
	if !ignore {
		var err error
		region, err = p.restore()
		if err != nil {
			return fmt.Errorf("pointergtk: restore input region: %w", err)
		}
	}
	p.surface.SetInputRegion(region)
	return nil
}

func (p *Participant) commitPending() {
	pending := p.pending
	if pending == nil || pending.queued || pending.popupClose || p.surface == nil || !p.surface.Mapped() {
		return
	}
	if p.wayland == nil {
		p.finishPending(ErrNoWaylandSurface)
		return
	}
	if p.clock == nil {
		p.finishPending(errNoClock)
		return
	}
	if err := p.writeRegion(pending.ignore); err != nil {
		p.finishPending(err)
		return
	}
	p.watchClock()
	p.wayland.ForceNextCommit()
	p.surface.QueueRender()
	pending.queued = true
}

// watchClock installs frame observers only for the lifetime of one mapped confirmation.
// They are disconnected in finishPending even when the apply ends by timeout or unmap.
func (p *Participant) watchClock() {
	if p.clock == nil || p.beforeHandle != 0 || p.updateHandle != 0 {
		return
	}
	p.beforeHandle = p.clock.ConnectBeforePaint(p.beforePaint)
	p.updateHandle = p.clock.ConnectUpdate(p.update)
	p.clock.BeginUpdating()
	p.updating = true
}

func (p *Participant) unwatchClock() {
	if p.clock == nil {
		return
	}
	if p.beforeHandle != 0 {
		p.clock.HandlerDisconnect(p.beforeHandle)
		p.beforeHandle = 0
	}
	if p.updateHandle != 0 {
		p.clock.HandlerDisconnect(p.updateHandle)
		p.updateHandle = 0
	}
	if p.updating {
		p.clock.EndUpdating()
		p.updating = false
	}
}

func (p *Participant) beforePaint() {
	pending := p.pending
	if pending == nil || !pending.queued || pending.timings != nil || p.clock == nil {
		return
	}
	// before-paint is inside the frame that will carry the already-pending input-region
	// state. Keeping this timings object avoids guessing whether the mutation happened
	// before or after the frame counter advanced.
	pending.timings = p.clock.CurrentTimings()
}

func (p *Participant) update() {
	pending := p.pending
	if pending == nil || pending.timings == nil || p.clock == nil {
		return
	}
	timings := pending.timings
	if !timings.Complete() || p.clock.FrameCounter() <= timings.FrameCounter() {
		return
	}
	p.finishPending(nil)
}

func (p *Participant) armTimer() {
	ms := uint((p.timeout + time.Millisecond - 1) / time.Millisecond)
	if ms == 0 {
		ms = 1
	}
	p.timer = coreglib.TimeoutAdd(ms, func() bool {
		p.timer = 0
		p.finishPending(errUnconfirmed)
		return false
	})
}

func (p *Participant) cancelTimer() {
	if p.timer != 0 {
		coreglib.SourceRemove(p.timer)
		p.timer = 0
	}
}

// finishPending resolves done exactly once. State is cleared before the callback so a
// synchronous coordinator reaction cannot observe or reuse the finished apply.
func (p *Participant) finishPending(err error) {
	pending := p.pending
	if pending == nil {
		return
	}
	p.pending = nil
	p.cancelTimer()
	p.unwatchClock()
	pending.done(err)
}
