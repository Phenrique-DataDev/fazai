//go:build linux

// Package ui hosts fazai's GTK4 daemon lifecycle, main-loop event dispatch,
// capture-safe surface overlay and HUD integration.
package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/gtkcss"
	"github.com/nathabonfim59/fazai/internal/ui/hud"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/layershell"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

const appID = "io.github.nathabonfim59.fazai"

var (
	// ErrLayerShellUnsupported reports that the compositor does not expose wlr-layer-shell.
	ErrLayerShellUnsupported = errors.New("compositor doesn't support wlr-layer-shell (use niri or sway, or run with --headless)")
	// ErrNoDisplay reports that GTK could not open a graphical display.
	ErrNoDisplay = errors.New("no graphical display available (check WAYLAND_DISPLAY or run with --headless)")
)

// hudSurface is the subset of *hud.HUD driven by the daemon host on the GTK main thread.
// The overlay tracks it to stay stacked below it. SetEdge moves it after a saved settings
// change and does nothing when the edge is unchanged. SetReduced passes on the desktop's
// reduced-motion setting from the host's one watch.
type hudSurface interface {
	hudTracker
	Refresh()
	SetEdge(edge core.HUDEdge)
	SetReduced(on bool)
	Close()
}

type hudFactory func(model *hudmodel.Model, edge core.HUDEdge) (hudSurface, error)

type mainLoopRunner func(
	ctx context.Context,
	onActivate func(makeHUD hudFactory) error,
	onShutdown func(),
) error

// App is fazai's GTK UI host. Overlay is stable before Run; Show is safe from any
// goroutine before, during and after Run; Run owns the GTK main thread until ctx
// is cancelled or GTK shuts down.
type App struct {
	dispatch *dispatcher
	surfaces *surfaceOverlay
	runLoop  mainLoopRunner

	runMu   sync.Mutex
	running bool

	// canvases builds the overlay canvases at activation; gtkApp is what gtkCanvases builds
	// them on, set by the GTK main loop before activation.
	canvases canvasFactory
	gtkApp   *gtk.Application

	// windows builds the main window the first time it is shown (gtkWindow in production).
	windows windowFactory

	// Main-thread state owned between activate and shutdown. ctl is set at activation and
	// cleared at shutdown, so main-loop work queued around those edges finds it nil.
	ctl      core.Controller
	model    *hudmodel.Model
	settings settingsSync
	hud      hudSurface
	win      mainWindow
	tray     *trayHost

	// reduced is the desktop's reduced-motion setting, seeded by the GTK loop before
	// activation and kept by its one watch, which unwatchAnimations disconnects. Main thread.
	reduced           bool
	unwatchAnimations func()
}

// NewApp constructs a GTK UI host with a stable Overlay ready before Run. It
// also limits GLib's diagnostics in the daemon's log (see installGLibLogFilter);
// the daemon calls it before starting its core and socket workers.
func NewApp() *App {
	installGLibLogFilter()
	return newApp(
		func(fn func()) { glib.IdleAdd(fn) },
		defaultDisplaySync,
		nil,
	)
}

func newApp(schedule mainLoopSchedule, displaySync capture.Sync, runLoop mainLoopRunner) *App {
	d := newDispatcher(schedule)
	var capDispatch capture.Dispatch
	if schedule != nil {
		capDispatch = func(fn func()) { d.Post(fn) }
	}
	a := &App{
		dispatch: d,
		surfaces: newSurfaceOverlay(d.Post, capDispatch, displaySync),
		runLoop:  runLoop,
	}
	if a.runLoop == nil {
		a.runLoop = a.runGTKLoop
	}
	a.canvases = a.gtkCanvases
	a.windows = a.gtkWindow
	return a
}

// Overlay returns the stable core.Overlay instance for this UI host.
func (a *App) Overlay() core.Overlay { return a.surfaces }

// Show presents a named UI surface. "hud" opens the text entry when idle; "window"
// presents the main window, built on its first show and reused after that. Calls before
// Run are buffered until activation; calls after shutdown do nothing.
func (a *App) Show(what string) {
	switch what {
	case "hud":
		a.dispatch.Post(func() {
			if a.model == nil || a.hud == nil {
				return
			}
			if a.model.OpenEntry() {
				a.hud.Refresh()
			}
		})
	case "window":
		a.dispatch.Post(a.presentWindow)
	default:
		slog.Debug("ui: ignoring unknown show target", "what", what)
	}
}

// Run starts the GTK main loop on the caller's thread, seeds the HUD from ctl,
// streams controller events through the coalescing dispatcher and exits cleanly
// when ctx is cancelled.
func (a *App) Run(ctx context.Context, ctl core.Controller) error {
	if err := a.surfaces.Err(); err != nil {
		return err
	}
	if ctl == nil {
		return errors.New("ui: controller is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	a.runMu.Lock()
	if a.running {
		a.runMu.Unlock()
		return errors.New("ui: app has already been started")
	}
	a.running = true
	a.runMu.Unlock()

	var (
		pumpStop chan struct{}
		unsub    func()
		pumpWG   sync.WaitGroup
		tearOnce sync.Once
	)

	onShutdown := func() {
		tearOnce.Do(func() {
			if pumpStop != nil {
				close(pumpStop)
			}
			if unsub != nil {
				unsub()
			}
			if a.tray != nil {
				a.tray.stop()
			}
			a.dispatch.Close()
			// The window unregisters from capture and closes its pages before the
			// coordinator and the overlay go.
			if a.win != nil {
				a.win.Close()
				a.win = nil
			}
			a.surfaces.Close()
			if a.hud != nil {
				a.hud.Close()
				a.hud = nil
			}
			a.model = nil
			a.settings = settingsSync{}
			a.ctl = nil
		})
	}
	defer func() {
		onShutdown()
		if a.tray != nil {
			a.tray.wait()
			a.tray = nil
		}
		pumpWG.Wait()
	}()

	if ctx.Err() != nil {
		return nil
	}

	onActivate := func(makeHUD hudFactory) error {
		// Subscribe before reading Status so no event is missed across the seed boundary.
		evCh, stopSub := ctl.Subscribe()
		status := ctl.Status()

		model := hudmodel.New(status, ctl, nil)

		// The activation status sets the HUD edge and the overlay until a save changes them.
		h, err := makeHUD(model, hudEdge(status.Settings))
		if err != nil {
			stopSub()
			return fmt.Errorf("ui: create HUD: %w", err)
		}

		a.ctl = ctl
		a.model = model
		a.settings = seedSettingsSync(status.Settings)
		a.hud = h
		unsub = stopSub
		pumpStop = make(chan struct{})

		// The overlay host must exist before buffered Annotate and Pulse calls drain.
		a.surfaces.attach(a.canvases, status.Settings.ShowOverlay)
		a.surfaces.bindHUD(h)
		// Motion is settled before the first frame of the HUD or a ring.
		a.pushReduced()

		// Render the initial seeded state (hidden at idle, visible if active or waiting).
		a.hud.Refresh()

		// Drain buffered early Show and HideForCapture requests in arrival order.
		a.dispatch.Start(
			func(ev core.Event) {
				if ev.Kind == core.EvSettings && a.ctl != nil {
					a.applySettings(a.ctl.Settings())
				}
				if ev.Kind == core.EvState && a.tray != nil {
					a.tray.setState(ev.State)
				}
				if a.model != nil {
					a.model.Apply(ev)
					if endsTurn(ev) {
						a.surfaces.turnEnded(ev, a.model.View())
					}
				}
				if a.win != nil && windowEvent(ev.Kind) {
					a.win.Apply(ev)
				}
			},
			func() {
				if a.hud != nil {
					a.hud.Refresh()
				}
			},
		)

		pumpWG.Add(1)
		go func() {
			defer pumpWG.Done()
			for {
				select {
				case <-pumpStop:
					return
				case ev, ok := <-evCh:
					if !ok {
						return
					}
					a.dispatch.EnqueueEvent(ev)
				}
			}
		}()

		return nil
	}

	return a.runLoop(ctx, onActivate, onShutdown)
}

func (a *App) runGTKLoop(
	ctx context.Context,
	onActivate func(makeHUD hudFactory) error,
	onShutdown func(),
) error {
	// Check display availability before gtk.Application.Run so missing display returns
	// an error instead of aborting in gtk_init.
	if !gtk.InitCheck() {
		return ErrNoDisplay
	}

	gtkApp := gtk.NewApplication(appID, gio.ApplicationNonUnique)

	var (
		held        bool
		activated   bool
		startErr    error
		cssDisplay  *gdk.Display
		cssProvider *gtk.CSSProvider
		shutDown    atomic.Bool
	)

	gtkApp.ConnectActivate(func() {
		if activated {
			return
		}
		// Hold keeps the daemon running with zero windows while the HUD stays hidden at idle.
		gtkApp.Hold()
		held = true
		activated = true

		if ctx.Err() != nil {
			gtkApp.Quit()
			return
		}
		display := gdk.DisplayGetDefault()
		if display == nil {
			startErr = ErrNoDisplay
			gtkApp.Quit()
			return
		}
		if !layershell.Supported() {
			startErr = ErrLayerShellUnsupported
			gtkApp.Quit()
			return
		}

		// A parse error is logged, and the rules GTK could parse are still installed.
		provider, cssErr := gtkcss.Load(style.HUDCSS())
		if cssErr != nil {
			slog.Warn("ui: hud css parsing error", "err", cssErr)
		}
		gtk.StyleContextAddProviderForDisplay(display, provider, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
		cssDisplay = display
		cssProvider = provider
		a.gtkApp = gtkApp
		// One watch, connected before the HUD exists: the seed is read once and every later
		// change arrives on this thread. Shutdown disconnects it, on every exit path.
		a.reduced, a.unwatchAnimations = watchAnimations(gtk.SettingsGetDefault(), a.setReduced)

		err := onActivate(func(model *hudmodel.Model, edge core.HUDEdge) (hudSurface, error) {
			return hud.New(gtkApp, a.surfaces.Coordinator(), model, edge)
		})
		if err != nil {
			startErr = err
			gtkApp.Quit()
			return
		}
		// Tray actions already execute on this thread, so Quit needs no further marshaling.
		a.startTray(gtkApp.Quit, tray.Run)
	})

	gtkApp.ConnectShutdown(func() {
		shutDown.Store(true)
		// Before the HUD and the overlay go, so a late change reaches neither.
		a.stopAnimations()
		onShutdown()
		if cssProvider != nil && cssDisplay != nil {
			gtk.StyleContextRemoveProviderForDisplay(cssDisplay, cssProvider)
			cssProvider = nil
			cssDisplay = nil
		}
		if held {
			held = false
			gtkApp.Release()
		}
	})

	watchDone := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		select {
		case <-ctx.Done():
			a.dispatch.ScheduleDirect(func() {
				if !shutDown.Load() {
					gtkApp.Quit()
				}
			})
		case <-watchDone:
		}
	}()

	exitCode := gtkApp.Run(nil)
	shutDown.Store(true)
	a.stopAnimations() // in case GTK returned without its shutdown signal
	close(watchDone)
	watchWG.Wait()

	if startErr != nil {
		return startErr
	}
	if ctx.Err() != nil {
		return nil
	}
	if !activated || exitCode != 0 {
		return fmt.Errorf("ui: GTK exited with status %d (check WAYLAND_DISPLAY or run with --headless)", exitCode)
	}
	return nil
}

func defaultDisplaySync() {
	if display := gdk.DisplayGetDefault(); display != nil {
		display.Sync()
	}
}
