package winhud

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// HUD is fazai's face on macOS: the capsule and the overlay that guards captures and pointer
// input, all on the process's main thread, the only one AppKit works on.
//
// Run must be called from main.main, whose goroutine internal/ui/cocoa keeps on that thread. Any
// other goroutine reaches the HUD by posting to its queue, which never waits; the guards wait,
// off the main thread, for passes they posted. So the main thread never waits for another
// goroutine while the HUD runs, and nothing can deadlock on it.
type HUD struct {
	opts  Options
	host  macHost
	q     *uiQueue
	ov    *overlay
	ovErr error
	ran   atomic.Bool
	// quitting is set before the signal that has the main thread end Run.
	quitting atomic.Bool

	// Main-thread state.
	plat   *macPlatform
	loop   *hudLoop
	menu   *macTray // nil without a menu bar item
	prompt *macPrompt
	prefs  *macSettings
	hotKey hotKeyOps // the shortcut that opens the prompt, nil when it is off or taken
	busy   bool      // a pass runs: one that comes inside it waits for the next
}

// Options are the HUD's choices that core.Settings has no field for.
type Options struct {
	// Shortcut opens the prompt from anywhere: a chord such as "ctrl+alt+space". "" is
	// DefaultShortcut and NoShortcut takes none.
	Shortcut string
	// Permissions are shown in the settings window, which asks for one only when the user clicks
	// its button.
	Permissions []Permission
	// AgentProblem says why an agent can't run on this Mac, "" when it can. The settings window
	// says so and doesn't offer it. nil offers every agent.
	AgentProblem func(core.AgentKind) string
	// TakeoverRequired shows takeover detection as a setting that can't be turned off.
	TakeoverRequired bool
}

// New makes the HUD. It touches no AppKit: the overlay exists at once, so the core can hold it
// before Run, and anything it posts waits for the main thread.
func New() *HUD { return NewWith(Options{}) }

// NewWith is New with choices of the caller's.
func NewWith(o Options) *HUD { return newHUD(cocoaHost{}, o) }

func newHUD(host macHost, o Options) *HUD {
	h := &HUD{opts: o, host: host, q: newUIQueue()}
	h.plat = &macPlatform{host: host, shown: newMacPresenter(host.windows)}
	h.ov, h.ovErr = newOverlay(overlayDeps{
		Post:       h.q.post,
		Done:       h.q.done(),
		NewPassive: func() (surfaceOps, error) { return h.plat.newSurface(rolePassive, nil) },
		Platform:   h.plat.shown,
		NewText:    newText,
		Now:        time.Now,
	})
	if err := host.available(); err != nil {
		h.ovErr = errors.Join(h.ovErr, err)
	}
	if h.ovErr != nil {
		h.ov = nil
		h.q.stop()
	}
	return h
}

// Overlay is the HUD's overlay. When it could not be made, every guard fails and never runs
// its function, so nothing is captured or clicked with the HUD unprotected; Run reports why.
func (h *HUD) Overlay() core.Overlay {
	if h.ovErr != nil {
		return unavailableOverlay{err: h.ovErr}
	}
	return h.ov
}

// Show opens the prompt for "hud" and the settings for "window" or "settings", from any
// goroutine. Before Run it waits for the HUD.
func (h *HUD) Show(what string) {
	switch what {
	case "hud":
		h.later("open the prompt", func() {
			if h.prompt != nil {
				h.prompt.open()
			}
		})
	case "window", "settings":
		h.later("open the settings", func() {
			if h.prefs != nil {
				h.prefs.open()
			}
		})
	default:
		slog.Debug("winhud: nothing to show", "what", what)
	}
}

// Run shows the HUD until ctx ends or it fails. It owns the main thread meanwhile.
func (h *HUD) Run(ctx context.Context, ctl core.Controller) error {
	if !h.ran.CompareAndSwap(false, true) {
		return errors.New("winhud: the HUD already ran")
	}
	if h.ovErr != nil {
		return fmt.Errorf("winhud: start the overlay: %w", h.ovErr)
	}
	if ctl == nil || !h.host.onMain() {
		h.q.stop()
		if ctl == nil {
			return errors.New("winhud: no controller")
		}
		return errors.New("winhud: the HUD must run on the main thread, from main.main")
	}
	if ctx.Err() != nil {
		h.q.stop()
		return nil
	}
	return h.run(ctx, ctl)
}

// quit has Run return, from any goroutine.
func (h *HUD) quit() {
	h.quitting.Store(true)
	h.host.signal()
}

// pass is one batch of work on the main thread: do, then whatever was posted, then the loop's
// step. Should AppKit run events from inside a pass, the pass in them is put off and its do is
// dropped: only tick has one, and it checks first.
func (h *HUD) pass(do func()) {
	if h.busy {
		h.host.signal()
		return
	}
	h.busy = true
	defer func() { h.busy = false }()
	if h.quitting.Load() {
		// An open menu runs a loop of its own inside Run, which would not return before the user
		// closed it.
		if h.menu != nil {
			h.menu.cancel()
		}
		h.host.stop()
		return
	}
	if do != nil {
		do()
	}
	h.q.drain()
	h.loop.settle()
}

// tick is the loop's deadline arriving.
func (h *HUD) tick() {
	if h.busy {
		// Not lost, only late.
		if err := h.host.setTimer(minTimer); err != nil {
			slog.Debug("winhud: put the HUD timer off", "err", err)
		}
		return
	}
	h.pass(h.loop.timer)
}

// run is the HUD's life on the main thread. Cleanup order matters: the context watcher and the
// pump have returned before anything closes, the loop's panels go before the overlay closes
// (failing its waiters), and the queue stops (waking the rest through done) last.
func (h *HUD) run(ctx context.Context, ctl core.Controller) (err error) {
	var (
		mu      sync.Mutex
		failure []error
		unsub   func()
		stopAll = make(chan struct{})
		helpers sync.WaitGroup
	)
	fail := func(e error) {
		mu.Lock()
		failure = append(failure, e)
		mu.Unlock()
		h.quit()
	}
	l := newHUDLoop(h.plat, overlayLink{h.ov}, ctl, time.Now, fail)
	h.loop = l
	h.prompt = newMacPrompt(h, ctl)
	defer func() {
		if h.hotKey != nil {
			if e := h.hotKey.Close(); e != nil {
				slog.Warn("winhud: release the shortcut", "err", e)
			}
		}
		h.prompt.free()
		if h.prefs != nil {
			h.prefs.free()
		}
		if h.menu != nil {
			h.menu.close()
			// Last, once nothing else needs the main thread: joins a settings save in flight.
			defer h.menu.model.close()
		}
		close(stopAll)
		if unsub != nil {
			unsub()
		}
		helpers.Wait()
		errs := []error{err, l.close(), h.ov.close()}
		h.q.stop()
		h.host.finish()
		mu.Lock()
		errs = append(errs, failure...)
		mu.Unlock()
		err = errors.Join(errs...)
	}()

	if err := h.host.start(cocoa.Handler{
		Wake:  func() { h.pass(nil) },
		Timer: h.tick,
		// Queued, not a pass of its own: one that came inside another would be lost.
		Screens: func() {
			h.later("follow the displays", func() {
				h.prompt.close() // its place is the old display's
				l.displaysChanged()
			})
		},
		Quit: h.quit,
	}); err != nil {
		return fmt.Errorf("winhud: %w", err)
	}
	helpers.Go(func() {
		select {
		case <-ctx.Done():
			h.quit()
		case <-stopAll:
		}
	})
	if err := h.q.attach(func() error { h.host.signal(); return nil }); err != nil {
		return err
	}
	// Subscribe before reading Status so no event falls between the seed and the stream.
	ch, stop := ctl.Subscribe()
	unsub = stop
	st := ctl.Status()
	if err := l.start(st); err != nil {
		return err
	}
	h.prefs = newMacSettings(h, ctl, st)
	h.startMenu(ctl, st)
	h.startShortcut()
	pump := &eventPump{post: h.q.post, apply: h.apply, fail: fail, ended: func() {
		// A stream that closes as the daemon shuts down, or as the user quits, is expected;
		// otherwise the HUD would sit on stale state, so it stops.
		if ctx.Err() == nil && !h.quitting.Load() {
			fail(errStreamEnded)
		}
	}}
	helpers.Go(func() { pump.run(ch, stopAll) })
	if err := h.host.run(); err != nil {
		return fmt.Errorf("winhud: %w", err)
	}
	return nil
}

// startMenu puts fazai in the menu bar. The HUD works the same without it, so a failure is only
// logged.
func (h *HUD) startMenu(ctl core.Controller, st core.Status) {
	m, err := newTrayModel(trayModelDeps{
		Ctl:     ctl,
		Quit:    h.quit,
		Gate:    h.ov.menuGate,
		Refused: refusalNotice(h.q.post, h.apply),
		Open:    func() { h.Show("window") },
		Type:    func() { h.Show("hud") },
	}, st)
	if err == nil {
		h.menu, err = newMacTray(h.host, m, h.q.post)
	}
	if err != nil {
		slog.Warn("winhud: no menu bar item", "err", err)
		return
	}
	h.ov.attachMenu(h.menu)
	h.loop.trayChanged = h.menu.changed
}

// apply takes one controller event. Main thread.
func (h *HUD) apply(ev core.Event) {
	h.loop.apply(ev)
	h.prompt.follow(ev)
	h.prefs.follow(ev)
}

// overlayLink adapts the overlay's registration to the loop's view of it.
type overlayLink struct{ *overlay }

func (o overlayLink) register(role surfaceRole, ops surfaceOps) (intent, error) {
	ref, err := o.overlay.register(role, ops)
	if err != nil {
		return nil, err
	}
	return ref, nil
}

// macPlatform is the loop's OS: displays, panels, Core Text and the main loop's timer.
type macPlatform struct {
	host  macHost
	shown *macPresenter

	last   []cocoa.Screen // the displays last seen
	layout macLayout
}

// screens lists the displays. There can be none for a moment, as when a laptop closed on an
// external display changes to its own: the last ones stand until some come back.
func (p *macPlatform) screens() ([]screen, error) {
	raw, err := p.host.screens()
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		raw = p.last
	}
	ss, layout, err := layoutScreens(raw)
	if err != nil {
		return nil, err
	}
	p.last, p.layout = raw, layout
	p.shown.setFPS(slowestFPS(raw))
	return ss, nil
}

func (p *macPlatform) newSurface(role surfaceRole, in pointerSink) (surfaceOps, error) {
	m, err := newMacPanel(p, role, in)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (p *macPlatform) newText(sc scale) (textRaster, func() error, error) { return newText(sc) }

func (p *macPlatform) setTimer(d time.Duration) error { return p.host.setTimer(d) }

func (p *macPlatform) stopTimer() error { return p.host.stopTimer() }

func (p *macPlatform) inputClock() uint64 { return p.host.uptime() }
