package main

// Part A (backend lead) owns this file: it builds the real orchestrator and its desktop services,
// registers the daemon-side tool methods `fazai mcp` calls, and owns the takeover watcher's
// lifecycle.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const (
	// watcherFaultEvery re-sends a failed watcher's fault so the controller keeps the specific
	// message instead of its generic "stopped responding" once the heartbeat goes stale.
	watcherFaultEvery = 200 * time.Millisecond
	// watcherRetryAfter is how long a failed watcher stays down before it is started again (a
	// keyboard may be plugged in, or the permission fixed after a relogin that restarts the daemon).
	watcherRetryAfter = 5 * time.Second
	// maxWatcherBackoff caps the retry pause at this many times watcherRetryAfter (5 s → 60 s).
	maxWatcherBackoff = 12
	// coreCloseTimeout bounds how long Close waits for background work.
	coreCloseTimeout = 5 * time.Second
)

// watcher is the physical-input watcher (takeover.Runner in production).
type watcher interface {
	Run(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error
}

var _ watcher = (*takeover.Runner)(nil)

// rearmer is a watcher that can renew its input watch on demand (Windows, whose hooks can be
// removed silently). evdev has nothing to renew.
type rearmer interface{ Rearm() }

// backends is the platform's desktop services for the daemon core, built by desktopBackends in
// platform_<os>.go: Wayland, niri and AT-SPI on Linux; Win32 (DXGI capture, SendInput) and UI
// Automation on Windows. buildCore owns whichever of Screen and A11y implement io.Closer and
// closes them on a failed construction and at shutdown.
type backends struct {
	Screen  desktop.Screen
	Input   desktop.Input
	Windows desktop.Windows
	A11y    desktop.A11y
}

// coreDeps is everything the daemon core drives. Production fills it from the real desktop in
// newCore; tests fill it with fakes. Both go through buildCore, so a test exercises the same
// wiring the daemon runs.
type coreDeps struct {
	Settings core.Settings
	// Screen captures the desktop. When it also implements io.Closer (win32.Screen keeps DXGI
	// duplications), the core owns it like A11y: it is closed after the controller and the
	// background work have stopped, and when construction fails.
	Screen  desktop.Screen
	Input   desktop.Input
	Windows desktop.Windows
	Overlay core.Overlay // nil draws nothing

	// A11y backs elements, click_element and set_text; nil leaves them reporting that
	// accessibility is unavailable. When it also implements io.Closer, the core owns it: the core
	// closes it after the controller and the background work have stopped, and when construction
	// fails.
	A11y desktop.A11y

	// Browser is the extension host bridge the core owns; nil constructs the production bridge.
	// Tests pass the exact bridge so ownership, construction-failure cleanup and Close are
	// observable without replacing any package-global wiring.
	Browser *browser.Bridge

	// Exec configures spawned processes (run_command, launch_app, open_url, clipboard). The zero
	// value runs real processes; tests inject a recording Runner so nothing is ever started.
	Exec tools.Exec

	// Store persists settings and history (nil: memory only). The controller reads the saved
	// history once while it is built and writes only from its own background worker.
	Store orchestrator.Store
	// Memory keeps the user's app notes and routines (nil: off).
	Memory orchestrator.Memory
	// CheckHealth runs the setup probes for Run's first check and every Recheck, for the
	// selected agent kind it is given (nil: Health follows only the live watcher and input
	// release). Tests inject a fake: the real probes run commands and dial sockets.
	CheckHealth func(ctx context.Context, kind core.AgentKind) health.Report
	// ListModels reads one agent CLI's vision-capable model catalog. Tests inject a
	// fake: production may exec the agent CLI or query its catalog service.
	ListModels func(ctx context.Context, kind core.AgentKind) ([]core.ModelInfo, error)

	Voice    orchestrator.VoiceStarter
	NewAgent orchestrator.AgentFactory
	Agent    agent.Options // Executable, MCPExecutable, Socket, Env and timeouts
	Watcher  watcher
	Timing   orchestrator.Timing

	// The zero values take production defaults.
	WatcherRetry time.Duration
	FaultEvery   time.Duration
	CloseTimeout time.Duration
}

// newCore builds the production core: the platform's desktop backends (platform_<os>.go: Wayland,
// niri and AT-SPI on Linux; Win32 and UI Automation on Windows), Hex, the selected agent, the
// takeover watcher, the settings and history store and the setup probes. Nothing is started or
// opened here (the saved history is read); the first screenshot or dictation reports a missing
// compositor protocol or Hex in plain words, and the probes run once Run starts.
func newCore(ctx context.Context, overlay core.Overlay, _ daemonOptions) (corePart, error) {
	store, err := config.New(config.Dirs{})
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	settings, err := store.LoadSettings()
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	settings = platformSettings(settings)
	// A cleaner that cannot verify the root it would clean (a memory-only runtime directory on
	// Linux, a private per-user folder on Windows) leaves everything in place. Startup continues
	// either way; the diagnostic carries no auth data or session contents.
	if err := agent.CleanupStaleOpenCodeDirs(nil); err != nil {
		slog.Warn("stale OpenCode session cleanup incomplete", "err", agent.SanitizeDiag(err.Error()))
	}
	// The backends open nothing until first use. From here on buildCore owns the closable ones
	// (the screen's capture state, the accessibility backend) and closes them on every path.
	b := desktopBackends()
	return buildCore(ctx, coreDeps{
		Settings:    settings,
		Screen:      b.Screen,
		Input:       b.Input,
		Windows:     b.Windows,
		Overlay:     overlay,
		A11y:        b.A11y,
		Store:       store,
		Memory:      store,
		CheckHealth: daemonHealthCheck,
		ListModels:  agent.ListModels,
		Voice:       orchestrator.HexVoice(hexapi.New(hexapi.Options{})),
		NewAgent:    orchestrator.StartAgent,
		Agent:       agent.Options{Socket: ipc.SocketPath()},
		Watcher:     takeover.New(),
	})
}

// daemonHealthCheck builds the probe set for the agent snapshot of one controller probe run.
func daemonHealthCheck(ctx context.Context, kind core.AgentKind) health.Report {
	return daemonChecker(kind).Run(ctx)
}

// daemonChecker is doctor's probe set without takeover or browser: the daemon's own watcher and
// bridge report those live, and a takeover probe would open the input devices a second time. The
// selected agent is chosen again for every run so a settings switch never answers with the
// previous CLI. The desktop probes come from platform_<os>.go; the accessibility probe dials a
// connection of its own, separate from the backend the tools use.
func daemonChecker(kind core.AgentKind) *health.Checker {
	return &health.Checker{Probes: append([]health.Probe{
		health.AgentProbe(kind),
		health.HexProbe(health.HexOptions{}),
	}, desktopProbes()...)}
}

// buildCore is the one constructor of the daemon core. ctx is the daemon's lifetime; the core
// derives its own from it and Close ends it even when the UI returned first.
func buildCore(ctx context.Context, d coreDeps) (_ *daemonCore, err error) {
	// The core owns the browser bridge, a closable Screen and a closable A11y from here on: a
	// failed construction must not leak any of them.
	bridge := d.Browser
	if bridge == nil {
		bridge = browser.New()
	}
	screenCloser, _ := d.Screen.(io.Closer)
	closer, _ := d.A11y.(io.Closer)
	defer func() {
		if err == nil {
			return
		}
		if cerr := bridge.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("core: closing browser bridge after construction failure: %w", cerr))
		}
		if screenCloser != nil {
			if cerr := screenCloser.Close(); cerr != nil {
				err = errors.Join(err, fmt.Errorf("core: closing screen capture after construction failure: %w", cerr))
			}
		}
		if closer != nil {
			// A cleanup failure is reported next to the cause, not instead of it.
			if cerr := closer.Close(); cerr != nil {
				err = errors.Join(err, fmt.Errorf("core: closing accessibility after construction failure: %w", cerr))
			}
		}
	}()
	if d.Watcher == nil {
		return nil, errors.New("core: a takeover watcher is required")
	}
	overlay := d.Overlay
	if overlay == nil {
		overlay = core.NopOverlay{}
	}
	var ctlRef atomic.Pointer[orchestrator.Controller]
	reg, err := tools.New(tools.Dependencies{
		Screen:  d.Screen,
		Input:   d.Input,
		Windows: d.Windows,
		A11y:    d.A11y,
		Overlay: overlay,
		Browser: bridge,
		Exec:    d.Exec,
		// Read live so a settings change applies to the next click marker.
		ShowOverlay: func() bool {
			if c := ctlRef.Load(); c != nil {
				return c.Settings().ShowOverlay
			}
			return d.Settings.ShowOverlay
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: tools: %w", err)
	}
	var turnStarted func()
	if r, ok := d.Watcher.(rearmer); ok {
		turnStarted = r.Rearm
	}
	life, cancel := context.WithCancel(ctx)
	ctl, err := orchestrator.New(life, orchestrator.Dependencies{
		NewAgent:      d.NewAgent,
		Agent:         d.Agent,
		StartVoice:    d.Voice,
		Tools:         reg,
		Input:         d.Input,
		Overlay:       overlay,
		Store:         d.Store,
		Memory:        d.Memory,
		CheckHealth:   d.CheckHealth,
		BrowserStatus: bridge.Status,
		ListModels:    d.ListModels,
		Timing:        d.Timing,
		TurnStarted:   turnStarted,
	}, d.Settings)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("core: %w", err)
	}
	if lerr := ctl.LoadErr(); lerr != nil {
		// The UI hears it from Run's notice and Conversations; the log keeps the file names.
		slog.Warn("history: some saved conversations couldn't be read", "err", lerr)
	}
	ctlRef.Store(ctl)
	c := &daemonCore{
		ctl: ctl, watcher: d.Watcher, life: life, cancel: cancel, screen: screenCloser, a11y: closer, browser: bridge,
		retry: d.WatcherRetry, faultEvery: d.FaultEvery, closeTimeout: d.CloseTimeout,
	}
	if c.retry <= 0 {
		c.retry = watcherRetryAfter
	}
	if c.faultEvery <= 0 {
		c.faultEvery = watcherFaultEvery
	}
	if c.closeTimeout <= 0 {
		c.closeTimeout = coreCloseTimeout
	}
	return c, nil
}

// daemonCore is the corePart: the controller plus the background work around it.
type daemonCore struct {
	ctl     *orchestrator.Controller
	watcher watcher
	browser *browser.Bridge

	life   context.Context // ends at Close or when the daemon's context ends
	cancel context.CancelFunc
	screen io.Closer // the screen's capture state when the core owns it; closed before a11y
	a11y   io.Closer // the accessibility backend when the core owns one; closed last

	retry, faultEvery, closeTimeout time.Duration

	mu      sync.Mutex
	running bool
	closed  bool
	wg      sync.WaitGroup // Run calls; Add is ordered before Close's Wait by mu
}

var _ corePart = (*daemonCore)(nil)

func (c *daemonCore) Controller() core.Controller { return c.ctl }

// Run keeps the controller's heartbeat check and the takeover watcher going until ctx or Close
// ends them, then waits (bounded) for both. A watcher failure never ends Run: it is reported as an
// unhealthy takeover and the daemon stays available.
func (c *daemonCore) Run(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	if c.running {
		c.mu.Unlock()
		return errors.New("core: already running")
	}
	c.running = true
	c.wg.Add(1)
	c.mu.Unlock()
	defer c.wg.Done()

	rctx, cancel := context.WithCancel(c.life)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	var bg sync.WaitGroup
	bg.Add(2)
	go func() { defer bg.Done(); _ = c.ctl.Run(rctx) }()
	go func() { defer bg.Done(); c.superviseWatcher(rctx) }()

	<-rctx.Done()
	done := make(chan struct{})
	go func() { bg.Wait(); close(done) }()
	t := time.NewTimer(c.closeTimeout)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
		return errors.New("core: takeover watcher did not stop in time")
	}
}

// superviseWatcher runs the watcher. When it fails, the latest fault it reported (else its error)
// keeps being reported so the HUD says why, and it starts again after a pause that doubles with
// each consecutive failure up to maxWatcherBackoff times the base. A run that reported healthy
// resets the pause, and so does a missing macOS permission. The fault text stays identical across retries, so Health changes only when
// the cause does.
func (c *daemonCore) superviseWatcher(ctx context.Context) {
	var mu sync.Mutex // report may be called from the watcher's own goroutines
	delay := c.retry
	var last string // the watcher's own latest fault; "" once it reported healthy
	report := func(h takeover.Health) {
		mu.Lock()
		if h.Fault != "" {
			last = h.Fault
		} else if h.OK() {
			last = ""
			delay = c.retry
		}
		mu.Unlock()
		c.ctl.ReportTakeover(h)
	}
	for ctx.Err() == nil {
		err := c.watcher.Run(ctx, c.ctl.HandleTakeover, report)
		if ctx.Err() != nil {
			return
		}
		mu.Lock()
		fault, pause := last, delay
		mu.Unlock()
		if fault == "" {
			fault = "Takeover detection stopped"
			if err != nil {
				fault += ": " + err.Error()
			}
		}
		if !c.holdFault(ctx, fault, pause) {
			return
		}
		mu.Lock()
		if errors.Is(err, takeover.ErrInputMonitoring) {
			delay = c.retry // the user may be allowing it right now, and asking again costs little
		} else {
			delay = min(delay*2, c.retry*maxWatcherBackoff)
		}
		mu.Unlock()
	}
}

// holdFault reports fault until the pause ends; false means ctx ended first. Re-reporting an
// unchanged fault publishes nothing; it only keeps the heartbeat from reading as stale.
func (c *daemonCore) holdFault(ctx context.Context, fault string, pause time.Duration) bool {
	retry := time.NewTimer(pause)
	defer retry.Stop()
	tick := time.NewTicker(c.faultEvery)
	defer tick.Stop()
	for {
		c.ctl.ReportTakeover(takeover.Health{Fault: fault})
		select {
		case <-ctx.Done():
			return false
		case <-retry.C:
			return true
		case <-tick.C:
		}
	}
}

// Close stops the controller (cancelling the turn, releasing input and reaping Claude), then the
// background work, each bounded. It is idempotent.
func (c *daemonCore) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()

	var errs []error
	if err := c.ctl.Close(); err != nil {
		errs = append(errs, err)
	}
	c.cancel()
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	t := time.NewTimer(c.closeTimeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		errs = append(errs, errors.New("core: background work did not stop in time"))
	}
	// The controller and background work have stopped, so tool cleanup no longer needs the
	// bridge. Close it before the accessibility bus, which stays last because closing it can
	// interrupt a stuck bus call owned by tool cleanup.
	if err := c.browser.Close(); err != nil {
		errs = append(errs, fmt.Errorf("core: closing browser bridge: %w", err))
	}
	if c.screen != nil {
		if err := c.screen.Close(); err != nil {
			errs = append(errs, fmt.Errorf("core: closing screen capture: %w", err))
		}
	}
	if c.a11y != nil {
		if err := c.a11y.Close(); err != nil {
			errs = append(errs, fmt.Errorf("core: closing accessibility: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Register adds the core's private socket methods: the browser host bridge, the notes and routine
// commands of `fazai ctl` and the tool methods `fazai mcp` calls. The controller checks the
// session capability and request id of every tool call: the socket is same-user only, and nothing
// here grants a client more than that capability.
func (c *daemonCore) Register(srv *ipc.Server) {
	c.browser.Register(srv)
	registerNotes(srv, c.ctl)
	registerRoutines(srv, c.ctl)
	srv.Handle("tools.list", func(context.Context, json.RawMessage) (any, error) {
		ts := c.ctl.ListTools()
		if ts == nil {
			ts = []mcp.Tool{}
		}
		return map[string]any{"tools": ts}, nil
	})
	srv.Handle("tools.call", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p mcp.CallParams
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("tools.call: %w", err)
		}
		res, err := c.ctl.CallTool(ctx, p)
		if err != nil {
			return nil, err
		}
		return res, nil
	})
	srv.Handle("tools.cancel", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p mcp.CancelParams
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("tools.cancel: %w", err)
		}
		if err := c.ctl.CancelTool(p); err != nil {
			return nil, err
		}
		return nil, nil
	})
}

// decodeStrict decodes exactly one JSON object into v: no unknown fields, no trailing data, and
// no missing or null params.
func decodeStrict(raw json.RawMessage, v any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("missing params")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad params: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("bad params: unexpected data after the object")
	}
	return nil
}
