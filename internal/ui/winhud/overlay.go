package winhud

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// overlayDeps is what the loop gives the overlay. Post queues fn on the UI thread, FIFO,
// without blocking or waiting for it, and reports a queue that will never run it; before the
// loop runs it only queues. Done closes when the loop terminates. NewPassive makes a hidden,
// no-activate, topmost layered window for the overlay's drawings. NewText makes one DPI's fonts
// and their closer. Now is the clock.
type overlayDeps struct {
	Post       func(func()) error
	Done       <-chan struct{}
	NewPassive func() (surfaceOps, error)
	Platform   overlayPlatform
	NewText    func(scale) (textRaster, func() error, error)
	Now        func() time.Time
}

// overlayWarning marks an error the loop may report and carry on from: a drawing too large to
// show, or a restoration tick will retry. Only those are wrapped, where they arise; any error
// joined beside one (a failed hide, say) stays bare and fatal.
type overlayWarning struct{ error }

func (w overlayWarning) Unwrap() error { return w.error }

// display is one monitor as the overlay draws on it. win32.Screen reports outputs in device
// pixels (Logical is the device rectangle, Scale 1); Dev is that rectangle checked and narrowed
// by the loop, and Sc the monitor DPI, used only to size strokes, text and pulses.
type display struct {
	Out desktop.Output
	Dev pxRect
	Sc  scale
	// Per is the device pixels in one unit of the desktop's layout, where they differ; 0 is 1.
	Per float64
}

// overlay is core.Overlay for the Windows HUD and the registry of every fazai surface. Its
// core methods run on any goroutine and only queue work, except the guards, which wait for
// their pass to be acknowledged (bounded by ctx, Done and close). Everything else runs on the
// UI thread.
type overlay struct {
	d   overlayDeps
	ids scene.IDs

	mu       sync.Mutex
	closed   bool
	closing  chan struct{} // closed by close, wakes every waiter
	guards   [guardKinds]guardState
	inputGen uint64

	beforeGuard func() error // UI thread: must succeed before a guard's callback may run

	// UI-thread state.
	uiClosed bool
	held     [guardKinds]bool // a guard's suppression is in effect
	hideAll  bool             // the capture in effect hides every surface: exclusion was incomplete
	surfaces []*surfaceRef
	draw     drawState
	menu     transientMenu // the tray menu, nil without a tray
}

var _ core.Overlay = (*overlay)(nil)

// newOverlay checks deps and makes the overlay. Build it before the loop runs, register every
// surface before its first show, and drive it with tick.
func newOverlay(d overlayDeps) (*overlay, error) {
	if d.Post == nil || d.Done == nil || d.NewPassive == nil || d.Platform == nil || d.NewText == nil || d.Now == nil {
		return nil, errors.New("winhud: overlay needs post, done, passive surfaces, a platform, text and a clock")
	}
	o := &overlay{d: d, closing: make(chan struct{})}
	o.draw.init()
	return o, nil
}

// HideForCapture runs fn with every fazai surface out of any capture. See guard.
func (o *overlay) HideForCapture(ctx context.Context, fn func() error) error {
	return o.guard(ctx, guardCapture, fn)
}

// PassThrough runs fn with every fazai surface out of the pointer's way. See guard.
func (o *overlay) PassThrough(ctx context.Context, fn func() error) error {
	return o.guard(ctx, guardPointer, fn)
}

// Annotate queues a and returns its id at once; its TTL counts from now. A closed overlay
// draws nothing and returns "".
func (o *overlay) Annotate(a core.Annotation) string {
	if o.isClosed() {
		return ""
	}
	id, at := o.ids.Next(), o.d.Now()
	o.post("annotate", func() { o.draw.annotate(id, a, at) })
	return id
}

// ClearAnnotations queues removing one annotation, or all with "".
func (o *overlay) ClearAnnotations(id string) {
	o.post("clear annotations", func() { o.draw.clear(id) })
}

// Pulse queues a ring at p; it starts now, so queueing does not delay it.
func (o *overlay) Pulse(p desktop.Point, kind core.PulseKind) {
	at := o.d.Now()
	o.post("pulse", func() { o.draw.pulse(p, kind, at) })
}

// post queues a drawing change. A drawing that cannot be queued is dropped: the loop is
// stopping, and it owns reporting that.
func (o *overlay) post(what string, fn func()) {
	if o.isClosed() {
		return
	}
	if err := o.d.Post(func() {
		if !o.uiClosed {
			fn()
		}
	}); err != nil {
		slog.Debug("winhud: overlay change dropped", "change", what, "err", err)
	}
}

func (o *overlay) isClosed() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.closed
}

// inputAllowed reports that the HUD may act on a press now: no guard is held, being acquired
// or still owed a restoration, and the overlay is open. UI thread.
func (o *overlay) inputAllowed() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.openLocked() && !o.held[guardCapture] && !o.held[guardPointer]
}

// openLocked reports the overlay open with no guard held, being acquired or owed a restoration.
// The caller holds o.mu.
func (o *overlay) openLocked() bool {
	for k := range o.guards {
		if o.guards[k].active > 0 || o.guards[k].owed {
			return false
		}
	}
	return !o.closed
}

// menuGate is inputGeneration and whether no guard holds, read together, for the tray thread: it
// takes only the locked state, from any goroutine. A guard's hold on the surfaces lasts no
// longer than its callers and the restoration they owe, so those cover it.
func (o *overlay) menuGate() (generation uint64, open bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.inputGen, o.openLocked()
}

// attachMenu puts the tray menu under the guards, including any already in effect. UI thread.
func (o *overlay) attachMenu(m transientMenu) {
	o.menu = m
	for k := range guardKinds {
		if o.held[k] {
			m.hold(k, true)
		}
	}
}

// inputGeneration changes when any guard starts, when its last caller leaves and when its
// restoration applies, so the loop can drop a press that began before or during a guard
// cycle. UI thread.
func (o *overlay) inputGeneration() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.inputGen
}

// setDisplays applies the monitor layout. UI thread.
func (o *overlay) setDisplays(ds []display) error {
	if o.uiClosed {
		return errOverlayClosed
	}
	return o.draw.setDisplays(ds)
}

// setShow applies Settings.ShowOverlay, which covers the drawings only: off drops every
// annotation and pulse and hides their surfaces at the next tick. UI thread.
func (o *overlay) setShow(on bool) error {
	if o.uiClosed {
		return errOverlayClosed
	}
	o.draw.setShow(on)
	return nil
}

// endTurn drops every annotation and pulse, for a finished, failed or cancelled turn or a
// reset conversation. UI thread.
func (o *overlay) endTurn() error {
	if o.uiClosed {
		return errOverlayClosed
	}
	o.draw.reset()
	return nil
}

// tick retries any restoration still owed, expires the scene as of now, draws what changed and
// returns when it next needs a tick: soon while a restoration is owed, the next frame while a
// pulse runs, else the next expiry, zero when nothing is pending. The loop calls it after
// draining its queue and when the returned deadline comes. UI thread.
func (o *overlay) tick(now time.Time) (time.Time, error) {
	if o.uiClosed {
		return time.Time{}, errOverlayClosed
	}
	owed, rerr := o.retryOwed()
	next, derr := o.draw.tick(o, now)
	if owed {
		if r := now.Add(restoreRetry); next.IsZero() || r.Before(next) {
			next = r
		}
	}
	return next, errors.Join(rerr, derr)
}

// close shuts the overlay on the UI thread: every waiting or later guard fails, queued drawing
// is dropped, and the overlay's own surfaces and fonts are freed. The loop destroys the
// surfaces it registered. Later calls do nothing.
func (o *overlay) close() error {
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil
	}
	o.closed = true
	close(o.closing)
	for k := range o.guards {
		if s := o.guards[k].session; s != nil {
			s.finishLocked(errOverlayClosed)
		}
	}
	o.mu.Unlock()

	o.uiClosed = true
	err := o.draw.close()
	o.surfaces = nil
	if err != nil {
		return fmt.Errorf("winhud: close overlay: %w", err)
	}
	return nil
}
