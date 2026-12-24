// Package tools implements the MCP tools fazai exposes to Claude: screenshot, pointer and
// keyboard input, window listing/focus, app/URL/clipboard conveniences, overlay annotations,
// wait and run_command. A Registry validates and grounds each call into a
// Prepared step; the orchestrator decides admission, approval and takeover gating, then calls Run.
//
// Image coordinates: pointer tools take x,y as pixels in the last screenshot of an output; the
// registry maps them back to desktop logical coordinates and revalidates the output's geometry at
// effect time, so a screenshot taken before a layout change cannot steer clicks. Coordinates are
// never clamped: anything outside the image is an error.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	// maxImageEdge caps a screenshot's long edge, per the model's vision budget.
	maxImageEdge = 1280
	// pulseDelay is the pause between the overlay pulse and the injected input: the user's last
	// chance to grab the mouse or press Esc before fazai acts.
	pulseDelay = 300 * time.Millisecond
)

// Dependencies are the desktop services tools act through. Overlay may be nil (no drawing);
// Screen, Input, Windows and A11y are required by their respective tools and fail clearly when
// absent.
type Dependencies struct {
	Screen  desktop.Screen
	Input   desktop.Input
	Windows desktop.Windows
	A11y    desktop.A11y
	Overlay core.Overlay
	// Browser is the daemon-owned browser session bridge. Browser tools are always listed, even
	// when it is nil; calls fail clearly while no extension is connected.
	Browser *browser.Bridge

	// ShowOverlay reports whether pulse markers should be drawn (Settings.ShowOverlay).
	// Nil means always draw. The pre-input delay happens either way.
	ShowOverlay func() bool

	// Exec configures spawned processes (run_command, launch_app, open_url, clipboard tools).
	// The zero value runs real processes; tests inject a Runner.
	Exec Exec
}

// Prepared is a validated, grounded tool call. The orchestrator emits Step, gates on the flags,
// then invokes Run with a cancelable context.
type Prepared struct {
	Step              core.Step
	Mutates           bool // changes the desktop or sends input
	Consequential     bool // the model declared this sends/deletes/buys/submits/…
	MandatoryApproval bool // always ask first (e.g. run_command)
	RequiresTakeover  bool // refuse when the physical-input watcher is unhealthy
	// Trace says in one line what a changing step acted on, for a saved routine (see traceFor);
	// empty for a step that only reads.
	Trace string
	Run   func(ctx context.Context) (mcp.CallResult, error)
}

// shot is the retained metadata of one output's last screenshot: enough to map image pixels back
// to logical coordinates and to detect geometry changes. The pixels themselves are never kept.
//
// A zoomed screenshot shows only part of its output: rect is that part, out the whole output.
// Pointer pixels map through rect; geometry checks compare out, so a zoom never makes an
// unchanged output look moved.
type shot struct {
	rect   desktop.Rect    // logical rectangle the image shows: the whole output or a zoomed area
	out    desktop.Rect    // whole output logical rectangle at capture time
	scale  float64         // output scale at capture time
	nat    image.Rectangle // native capture pixels the image covers, relative to the capture's Min
	nw, nh int             // native capture size of the whole output
	w, h   int             // image pixels sent to the model
	rev    uint64          // bump on every recorded screenshot; supersedes earlier shots
}

func (s shot) toLogical(x, y float64) desktop.Point {
	return desktop.Point{
		X: s.rect.X + x*s.rect.W/float64(s.w),
		Y: s.rect.Y + y*s.rect.H/float64(s.h),
	}
}

// ground is a prepared call's grounding: which output's screenshot it used and the registry
// generation it was prepared in. A Reset or a newer screenshot invalidates it.
type ground struct {
	out string
	s   shot
	gen uint64
}

// Registry holds the tool definitions and the per-output screenshot map.
type Registry struct {
	deps   Dependencies
	defs   []*toolDef
	byName map[string]*toolDef

	delay time.Duration // pulse → input pause; tests shorten it

	mu      sync.Mutex
	shots   map[string]shot
	last    string    // most recently captured output name
	snap    *a11ySnap // latest accessibility snapshot in this generation
	snapRev uint64    // bumps on every recorded accessibility snapshot
	snapSeq uint64    // monotonic sequence assigned when an elements capture starts
	gen     uint64    // bumps on Reset
	rev     uint64    // bumps on every recorded shot
	effects uint64    // bumps after every mutating tool run; dates an accessibility snapshot
}

// New builds the registry. The screenshot map starts empty: input tools require a screenshot of
// the target output first. Tool schemas are built eagerly; a failure is fatal since a listed
// tool must always be callable.
func New(deps Dependencies) (*Registry, error) {
	if deps.Overlay == nil {
		deps.Overlay = core.NopOverlay{}
	}
	r := &Registry{
		deps:   deps,
		byName: map[string]*toolDef{},
		delay:  pulseDelay,
		shots:  map[string]shot{},
	}
	for _, d := range append(toolDefs(), browserDefs(deps.Browser)...) {
		raw, err := buildSchema(d)
		if err != nil {
			return nil, err
		}
		d.schemaJSON = raw
		r.defs = append(r.defs, d)
		r.byName[d.name] = d
	}
	return r, nil
}

// noteEffect records that a mutating tool ran (or tried to), so an accessibility snapshot taken
// before it no longer describes the screen for the coordinate-click hint.
func (r *Registry) noteEffect() {
	r.mu.Lock()
	r.effects++
	r.mu.Unlock()
}

// Reset drops the screenshot and accessibility snapshot maps and bumps the generation, so calls
// prepared before a conversation reset can never inject input or perform accessibility actions
// afterwards.
func (r *Registry) Reset() {
	r.mu.Lock()
	r.shots = map[string]shot{}
	r.last = ""
	r.snap = nil
	r.gen++
	r.mu.Unlock()
}

// List returns fresh MCP tool descriptors in registration order.
func (r *Registry) List() []mcp.Tool {
	out := make([]mcp.Tool, 0, len(r.defs))
	for _, d := range r.defs {
		out = append(out, mcp.Tool{
			Name:        d.name,
			Description: d.desc,
			InputSchema: append(json.RawMessage(nil), d.schemaJSON...),
		})
	}
	return out
}

// Prepare validates name and arguments and grounds the target. It performs no overlay or desktop
// side effects beyond reads needed for grounding (output geometry, window titles).
func (r *Registry) Prepare(ctx context.Context, name string, raw json.RawMessage) (Prepared, error) {
	d, ok := r.byName[name]
	if !ok {
		return Prepared{}, fmt.Errorf("tools: unknown tool %q", name)
	}
	args, err := d.decode(raw)
	if err != nil {
		return Prepared{}, err
	}
	if argBool(args, "consequential") && strings.TrimSpace(argStr(args, "detail")) == "" {
		return Prepared{}, fmt.Errorf("tools: %s: \"detail\" is required when \"consequential\" is true", name)
	}
	p, err := d.prepare(r, ctx, args)
	if err != nil {
		return Prepared{}, err
	}
	p.Mutates = d.mutates
	if d.mutates && p.Run != nil {
		run := p.Run
		p.Run = func(ctx context.Context) (mcp.CallResult, error) {
			defer r.noteEffect()
			return run(ctx)
		}
	}
	p.RequiresTakeover = d.mutates || d.takeover
	p.Consequential = argBool(args, "consequential")
	if d.mutates {
		if p.Trace == "" {
			p.Trace = traceFor(name, args)
		}
		if p.Consequential {
			p.Trace += " (consequential)"
		}
	}
	return p, nil
}

// shotOutput resolves which captured output an input tool refers to: the explicit "output"
// argument, else the output of the most recent screenshot.
func (r *Registry) shotOutput(args map[string]any) (string, error) {
	if s := argStr(args, "output"); s != "" {
		return s, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == "" {
		return "", errors.New("tools: no screenshot yet; call screenshot first")
	}
	return r.last, nil
}

// shotFor returns the stored screenshot of output name and the current generation.
func (r *Registry) shotFor(name string) (shot, uint64, error) {
	r.mu.Lock()
	s, ok := r.shots[name]
	gen := r.gen
	r.mu.Unlock()
	if !ok {
		return shot{}, 0, fmt.Errorf("tools: no screenshot of output %q yet; call screenshot first", name)
	}
	return s, gen, nil
}

func (r *Registry) generation() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen
}

// recordShot stores the capture metadata of a screenshot run after the image is fully encoded.
// Under the lock it rejects a canceled context or a generation that was reset mid-capture, so a
// stale or interrupted capture can never populate the map. A zoom passes the revision of the shot
// its box was drawn on as base (0 for a full screenshot): if that output got another screenshot
// meanwhile, the zoom is refused instead of replacing the newer image.
func (r *Registry) recordShot(ctx context.Context, gen uint64, name string, s shot, base uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if gen != r.gen {
		return errors.New("tools: conversation reset during capture")
	}
	if base != 0 && r.shots[name].rev != base {
		return fmt.Errorf("tools: output %q got a newer screenshot during the zoom; zoom again on the new one", name)
	}
	r.rev++
	s.rev = r.rev
	r.shots[name] = s
	r.last = name
	return nil
}

// groundPixel maps image pixel (x,y) of the stored screenshot of output name to logical
// coordinates, validating finite bounds; it never clamps.
func groundPixel(s shot, name string, x, y float64) (desktop.Point, error) {
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return desktop.Point{}, fmt.Errorf("tools: coordinates must be finite, got (%v, %v)", x, y)
	}
	if x < 0 || x >= float64(s.w) || y < 0 || y >= float64(s.h) {
		return desktop.Point{}, fmt.Errorf("tools: point (%v, %v) is outside the %s screenshot (%dx%d)", x, y, name, s.w, s.h)
	}
	p := s.toLogical(x, y)
	if !p.Finite() || !s.rect.Contains(p) || !s.out.Contains(p) {
		return desktop.Point{}, fmt.Errorf("tools: point (%v, %v) overflows output %q", x, y, name)
	}
	return p, nil
}

// verifyTarget confirms a prepared call's grounding is still valid at effect time: the
// conversation was not reset, no newer screenshot superseded the shot, and the output's logical
// rectangle and scale still match what the image showed. Generation and revision are checked
// again after the Outputs read — a Reset or a new screenshot can land during it. An empty
// g.out means an ungrounded call (keyboard input): only the generation is verified.
func (r *Registry) verifyTarget(ctx context.Context, g ground) error {
	r.mu.Lock()
	reset := g.gen != r.gen
	cur, ok := r.shots[g.out]
	r.mu.Unlock()
	if reset {
		return errors.New("tools: conversation reset since this call was prepared; prepare again")
	}
	if g.out == "" {
		return nil
	}
	if r.deps.Screen == nil {
		return errors.New("tools: screen is unavailable")
	}
	if !ok || cur.rev != g.s.rev {
		return fmt.Errorf("tools: screenshot of %q changed since this call was prepared; call screenshot again", g.out)
	}
	outs, err := r.deps.Screen.Outputs(ctx)
	if err != nil {
		return fmt.Errorf("tools: list outputs: %w", err)
	}
	// The read may have raced a cancel, a reset or a newer screenshot: re-verify.
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	stale := g.gen != r.gen || r.shots[g.out].rev != g.s.rev
	r.mu.Unlock()
	if stale {
		return fmt.Errorf("tools: screenshot of %q changed while checking geometry; take a new one", g.out)
	}
	for _, o := range outs {
		if o.Name == g.out {
			if o.Logical != g.s.out || o.Scale != g.s.scale {
				return fmt.Errorf("tools: output %q moved or rescaled since the screenshot; take a new one", g.out)
			}
			return nil
		}
	}
	return fmt.Errorf("tools: output %q is gone; take a new screenshot", g.out)
}

// beforeInput shows the pulse marker (when enabled) and waits the pre-input delay, cancelable by
// ctx. After the timer fires the context is checked once more.
func (r *Registry) beforeInput(ctx context.Context, target *desktop.Point, kind core.PulseKind) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if target != nil && r.showOverlay() {
		r.deps.Overlay.Pulse(*target, kind)
	}
	t := time.NewTimer(r.delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return ctx.Err()
	}
}

// passThrough runs a pointer action with every fazai surface ignoring the pointer, so a target
// under the HUD gets the click instead of the HUD.
func (r *Registry) passThrough(ctx context.Context, fn func() error) error {
	if r.deps.Overlay == nil {
		return fn()
	}
	return r.deps.Overlay.PassThrough(ctx, fn)
}

// keyboardInput runs a keyboard action. On Windows it takes the same barrier as pointer actions:
// fazai's tray callbacks are suppressed only while PassThrough runs, and injected keys could
// otherwise trigger them. Elsewhere keys go straight to the focused window, with no barrier.
func (r *Registry) keyboardInput(ctx context.Context, windows bool, fn func() error) error {
	if !windows {
		return fn()
	}
	return r.passThrough(ctx, fn)
}

func (r *Registry) showOverlay() bool {
	return r.deps.ShowOverlay == nil || r.deps.ShowOverlay()
}

// textResult wraps a single text block.
func textResult(s string) mcp.CallResult {
	return mcp.CallResult{Content: []mcp.Content{{Type: "text", Text: s}}}
}
