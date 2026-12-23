//go:build linux

package hud

import (
	"context"
	"fmt"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// TestLiveHUDPointerRestore proves the HUD integration with the virtual pointer: the same
// panel point hits before suppression, is blocked while the pass is inside fn even though a
// morph moves the capsule, and hits again only after the confirmed restore. The probe is
// well inside the panel and well outside the old island rect mapped through Placement.On, so
// restoring the stale island rect cannot pass.
func TestLiveHUDPointerRestore(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	l := startLiveHUD(t)
	h := l.h
	out := env.Layout[env.Focus]
	display := gdk.DisplayGetDefault()
	in := wayland.NewInput()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := in.ReleaseAll(ctx); err != nil {
			t.Errorf("release virtual input: %v", err)
		}
	})
	l.offThread("warm the virtual keyboard", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), commandBudget)
		defer cancel()
		return in.Keys(ctx, []string{"shift"})
	})
	l.offThread("warm the virtual pointer", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), commandBudget)
		defer cancel()
		return in.Move(ctx, desktop.Point{X: out.Logical.X + out.Logical.W - 8, Y: out.Logical.Y + out.Logical.H - 8})
	})
	seat := display.DefaultSeat()
	if seat == nil {
		t.Fatal("the display has no seat")
	}
	seatCaps := func() gdk.SeatCapabilities { return gdk.BaseSeat(seat).Capabilities() }
	waitHUDStage(l, "seat to have keyboard and pointer",
		func() string { return fmt.Sprintf("seatCaps=%v", seatCaps()) },
		func() bool {
			caps := seatCaps()
			return caps.Has(gdk.SeatCapabilityKeyboard) && caps.Has(gdk.SeatCapabilityPointer)
		})

	presses := 0
	controller, handle := gtkPressCounter(h, &presses)
	defer func() {
		coreglib.BaseObject(controller).HandlerDisconnect(handle)
		h.w.win.RemoveController(controller)
	}()

	diag := func(region layout.Rect, sx, sy int) string {
		return hudPointerDiag(h, presses, seatCaps(), region, sx, sy)
	}
	m := h.model
	apply := func(ev core.Event) {
		m.Apply(ev)
		h.Refresh()
	}
	const conv = "pointer-live"
	const beforeID = "ap-pointer-before"
	const suppressedID = "ap-pointer-suppressed"
	ask := func(id string) {
		m.Apply(core.Event{Kind: core.EvState, Conversation: conv, Turn: 1, State: core.StateWaiting})
		m.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: conv, Turn: 1, Approval: &core.Approval{
			ID: id, StepID: "step-" + id, Title: "Star this repository?",
			Detail:  "Click “Star” on github.com/nathabonfim59/fazai",
			Risk:    "Changes something on your GitHub account",
			Expires: time.Now().Add(5 * time.Minute),
		}})
		h.Refresh()
		l.settle(nil)
		if h.scene.Shape != layout.Panel || !h.scene.HasApproval || !h.scene.Approval.Enabled || h.scene.Approval.ID != id {
			t.Fatalf("approval %s scene %+v, want enabled waiting panel", id, h.scene)
		}
	}

	// Real hudmodel transitions: a thinking turn shows the island, then a waiting
	// approval opens the panel whose right extension holds the probe.
	apply(core.Event{Kind: core.EvState, Conversation: conv, Turn: 1, State: core.StateThinking})
	l.settle(nil)
	if h.scene.Shape != layout.Island {
		t.Fatalf("thinking scene shape %d, want island %d (%+v)", h.scene.Shape, layout.Island, h.scene)
	}
	requireHUDPlacement(t, h, env)
	first := h.region
	if first.Empty() {
		t.Fatal("the shown island has an empty input region")
	}
	if h.placed.Rect != first {
		t.Fatalf("HUD placement rect %+v, want the island input region %+v", h.placed.Rect, first)
	}
	baseX, baseY := first.X+first.W/2, first.Y+first.H/2
	islandPoint := hudRegionPoint(t, h, baseX, baseY)
	islandScreen := hudScreenRect(t, h, first)
	requireHUDPick(t, h, baseX, baseY, "island baseline", diag(first, baseX, baseY))
	t.Logf("HUD stage island baseline: %s", diag(first, baseX, baseY))
	clickHUD(l, in, "HUD island baseline", islandPoint)
	expectHUDPresses(l, &presses, 1, "HUD island baseline press", diag(first, baseX, baseY))

	ask(beforeID)
	panelRegion := h.region
	if panelRegion == first || panelRegion.W <= first.W {
		t.Fatalf("HUD panel region %+v, want wider than island %+v", panelRegion, first)
	}
	if h.placed.Rect != panelRegion {
		t.Fatalf("HUD panel placement rect %+v, want newest region %+v", h.placed.Rect, panelRegion)
	}
	panelScreen := hudScreenRect(t, h, panelRegion)
	// Put the probe well inside the panel's right extension, clearly outside the old
	// island on the desktop, then map it back to surface coordinates through placement.
	probeScreenX := (islandScreen.X + islandScreen.W + panelScreen.X + panelScreen.W) / 2
	probeScreenY := panelScreen.Y + panelScreen.H/2
	const probeInset = 16
	if probeScreenX < panelScreen.X+probeInset || probeScreenX >= panelScreen.X+panelScreen.W-probeInset ||
		probeScreenY < panelScreen.Y+probeInset || probeScreenY >= panelScreen.Y+panelScreen.H-probeInset {
		t.Fatalf("panel probe screen (%d,%d) is not well inside panel screen rect %+v", probeScreenX, probeScreenY, panelScreen)
	}
	if probeScreenX < islandScreen.X+islandScreen.W+probeInset {
		t.Fatalf("panel probe screen x %d is not clearly outside old island screen right %d (island %+v, panel %+v)",
			probeScreenX, islandScreen.X+islandScreen.W, islandScreen, panelScreen)
	}
	originX, originY := hudWindowOrigin(t, h)
	probeX, probeY := probeScreenX-originX, probeScreenY-originY
	probe := hudRegionPoint(t, h, probeX, probeY)
	if probe.X != float64(probeScreenX) || probe.Y != float64(probeScreenY) {
		t.Fatalf("probe surface (%d,%d) maps to %+v, want (%d,%d) (window origin %d,%d)",
			probeX, probeY, probe, probeScreenX, probeScreenY, originX, originY)
	}
	// The same surface point must be well inside the panel and well outside the old
	// island's local bounds too.
	if probeX < panelRegion.X+probeInset || probeX >= panelRegion.X+panelRegion.W-probeInset ||
		probeY < panelRegion.Y+probeInset || probeY >= panelRegion.Y+panelRegion.H-probeInset {
		t.Fatalf("probe surface (%d,%d) is not well inside panel region %+v", probeX, probeY, panelRegion)
	}
	if probeX < first.X+first.W+probeInset {
		t.Fatalf("probe surface x %d is not clearly outside island local right %d (first %+v)",
			probeX, first.X+first.W, first)
	}
	panelDiag := diag(panelRegion, probeX, probeY)
	requireHUDAwayFromControls(t, h, probeX, probeY, panelDiag)
	pick := requireHUDPick(t, h, probeX, probeY, "panel probe before suppression", panelDiag)
	t.Logf("HUD stage panel control: surface=(%d,%d) on-screen=%+v panelScreen=%+v islandScreen=%+v pick=%s; %s",
		probeX, probeY, probe, panelScreen, islandScreen, hudWidgetTag(pick), panelDiag)

	// Control: the exact same panel point must hit before any suppression and must not
	// answer or dismiss the live question.
	clickHUD(l, in, "HUD panel control before suppression", probe)
	expectHUDPresses(l, &presses, 2, "HUD panel pre-suppression control press", panelDiag)
	if v := m.View(); !v.HasApproval || v.Approval.ID != beforeID || !h.scene.Answerable(beforeID) {
		t.Fatalf("control click changed the live approval: view approval %+v scene %+v; %s", v.Approval, h.scene, panelDiag)
	}

	// Return to the island through real events so the old bounds are the island again
	// before suppressing.
	m.Apply(core.Event{Kind: core.EvApprovalResolved, Conversation: conv, Turn: 1, Approval: &core.Approval{ID: beforeID, Outcome: core.ApprovalAllowed}})
	m.Apply(core.Event{Kind: core.EvState, Conversation: conv, Turn: 1, State: core.StateThinking})
	h.Refresh()
	l.settle(nil)
	if h.scene.Shape != layout.Island || h.scene.HasApproval {
		t.Fatalf("remorph thinking scene %+v, want island without approval", h.scene)
	}
	islandAgain := h.region
	islandAgainScreen := hudScreenRect(t, h, islandAgain)
	t.Logf("HUD stage remorph island: region=%+v screen=%+v probe surface=(%d,%d) screen=(%d,%d); %s",
		islandAgain, islandAgainScreen, probeX, probeY, probeScreenX, probeScreenY, diag(islandAgain, probeX, probeY))
	if probeX < islandAgain.X+islandAgain.W+probeInset {
		t.Fatalf("probe surface x %d is not clearly outside remorphed island local right %d (island %+v)",
			probeX, islandAgain.X+islandAgain.W, islandAgain)
	}
	if probeScreenX < islandAgainScreen.X+islandAgainScreen.W+probeInset {
		t.Fatalf("probe screen x %d is not clearly outside remorphed island screen right %d (island %+v)",
			probeScreenX, islandAgainScreen.X+islandAgainScreen.W, islandAgainScreen)
	}

	inside := make(chan struct{})
	release := make(chan struct{})
	pass := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*settleBudget)
	defer cancel()
	go func() {
		pass <- l.coord.PassThrough(ctx, func() error {
			close(inside)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	waitHUDStage(l, "PassThrough to enter fn", func() string { return diag(islandAgain, probeX, probeY) }, func() bool {
		select {
		case <-inside:
			return true
		default:
			return false
		}
	})

	ask(suppressedID)
	moved := h.region
	if moved == first || moved.W <= first.W {
		t.Fatalf("HUD motion during suppression: region %+v, want wider than island %+v", moved, first)
	}
	if h.placed.Rect != moved {
		t.Fatalf("HUD placement during suppression = %+v, want newest region %+v", h.placed.Rect, moved)
	}
	movedScreen := hudScreenRect(t, h, moved)
	if probeScreenX < movedScreen.X+probeInset || probeScreenX >= movedScreen.X+movedScreen.W-probeInset ||
		probeScreenY < movedScreen.Y+probeInset || probeScreenY >= movedScreen.Y+movedScreen.H-probeInset {
		t.Fatalf("probe screen (%d,%d) is not well inside moved panel screen rect %+v; %s",
			probeScreenX, probeScreenY, movedScreen, diag(moved, probeX, probeY))
	}
	movedDiag := diag(moved, probeX, probeY)
	requireHUDPick(t, h, probeX, probeY, "panel probe while suppressed", movedDiag)
	t.Logf("HUD stage suppressed probe: %s", movedDiag)
	clickHUD(l, in, "HUD suppressed panel probe", probe)
	waitIdle(l, 250*time.Millisecond)
	if presses != 2 {
		t.Fatalf("HUD received %d presses while suppressed, want still 2; %s", presses, movedDiag)
	}
	if v := m.View(); !v.HasApproval || v.Approval.ID != suppressedID || !h.scene.Answerable(suppressedID) {
		t.Fatalf("suppressed miss changed live approval: view %+v scene %+v; %s", v.Approval, h.scene, movedDiag)
	}
	t.Logf("HUD stage restore release: %s", movedDiag)
	close(release)
	var passErr error
	waitHUDStage(l, "PassThrough to restore", func() string { return diag(h.region, probeX, probeY) }, func() bool {
		select {
		case passErr = <-pass:
			return true
		default:
			return false
		}
	})
	if passErr != nil {
		t.Fatalf("HUD pointer restoration: %v; %s", passErr, diag(h.region, probeX, probeY))
	}
	requireHUDPick(t, h, probeX, probeY, "panel probe after restore", diag(h.region, probeX, probeY))

	t.Logf("HUD stage restored probe: %s", diag(h.region, probeX, probeY))
	clickHUD(l, in, "HUD restored panel probe", probe)
	expectHUDPresses(l, &presses, 3, "HUD restored newest-region press", diag(h.region, probeX, probeY))
	if v := m.View(); !v.HasApproval || v.Approval.ID != suppressedID || !h.scene.Answerable(suppressedID) {
		t.Fatalf("restored click changed live approval: view %+v scene %+v; %s", v.Approval, h.scene, diag(h.region, probeX, probeY))
	}
}

func gtkPressCounter(h *HUD, presses *int) (*gtk.GestureClick, coreglib.SignalHandle) {
	press := gtk.NewGestureClick()
	press.SetPropagationPhase(gtk.PhaseCapture)
	handle := press.ConnectPressed(func(int, float64, float64) {
		*presses++
	})
	h.w.win.AddController(press)
	return press, handle
}

// waitHUDStage logs the stage diagnostic and turns the existing live loop until done.
func waitHUDStage(l *liveHUD, what string, diag func() string, done func() bool) {
	l.t.Helper()
	d := diag()
	l.t.Logf("HUD stage %s: %s", what, d)
	l.iterate(what+"; "+d, done)
}

// expectHUDPresses waits through l.iterate for at least want presses with the diagnostic in
// the timeout text, then asserts the count is exactly want.
func expectHUDPresses(l *liveHUD, presses *int, want int, what, diag string) {
	l.t.Helper()
	l.iterate(fmt.Sprintf("%s (presses>=%d; %s)", what, want, diag), func() bool { return *presses >= want })
	if *presses != want {
		l.t.Fatalf("%s: %d presses, want exactly %d; %s", what, *presses, want, diag)
	}
}

// requireHUDPlacement checks the capsule sits on the layout's focused output at its
// geometry and scale before anything is clicked.
func requireHUDPlacement(t *testing.T, h *HUD, env uitest.OutputEnv) {
	t.Helper()
	p := h.placed
	if p.Monitor == nil {
		t.Fatal("the HUD capsule has no placed monitor")
	}
	if got := p.Monitor.Connector(); got != env.Focus {
		t.Fatalf("the HUD capsule is on %s, want focused output %s", got, env.Focus)
	}
	g := p.Monitor.Geometry()
	if g == nil {
		t.Fatal("the HUD's monitor has no geometry")
	}
	want := env.Layout[env.Focus]
	got := desktop.Rect{X: float64(g.X()), Y: float64(g.Y()), W: float64(g.Width()), H: float64(g.Height())}
	if got != want.Logical {
		t.Fatalf("the HUD monitor is %+v, want %+v", got, want.Logical)
	}
	if p.Monitor.Scale() != want.Scale {
		t.Fatalf("the HUD monitor scale is %v, want %v", p.Monitor.Scale(), want.Scale)
	}
}

// requireHUDAwayFromControls fails if the surface-local probe lies on any mapped control.
func requireHUDAwayFromControls(t *testing.T, h *HUD, x, y int, diag string) {
	t.Helper()
	for _, c := range []struct {
		name string
		b    *gtk.Button
	}{
		{"deny", h.w.deny}, {"allow", h.w.allow}, {"close", h.w.close},
		{"stop", h.w.stop}, {"resume", h.w.resume}, {"expand", h.w.expand},
	} {
		if c.b == nil || !c.b.Mapped() {
			continue
		}
		r, ok := c.b.ComputeBounds(h.w.win)
		if !ok || r.Width() <= 0 || r.Height() <= 0 {
			continue
		}
		if float64(x) >= float64(r.X()) && float64(x) < float64(r.X()+r.Width()) &&
			float64(y) >= float64(r.Y()) && float64(y) < float64(r.Y()+r.Height()) {
			t.Fatalf("probe surface (%d,%d) hits %s control at %.1f,%.1f %.1fx%.1f; %s",
				x, y, c.name, float64(r.X()), float64(r.Y()), float64(r.Width()), float64(r.Height()), diag)
		}
	}
}

// hudOrigin maps the HUD window's top-left onto its monitor through Placement.On.
func hudOrigin(h *HUD) (int, int, bool) {
	p := h.placed
	if p.Monitor == nil {
		return 0, 0, false
	}
	g := p.Monitor.Geometry()
	if g == nil {
		return 0, 0, false
	}
	on := p.On(g.Width(), g.Height())
	if on.Empty() {
		return 0, 0, false
	}
	return g.X() + on.X - p.Rect.X, g.Y() + on.Y - p.Rect.Y, true
}

func hudWindowOrigin(t *testing.T, h *HUD) (int, int) {
	t.Helper()
	ox, oy, ok := hudOrigin(h)
	if !ok {
		t.Fatalf("the HUD capsule %+v has no place on its monitor", h.placed.Rect)
	}
	return ox, oy
}

// hudScreenRect maps a surface-local rectangle to integer desktop logical coordinates
// through the placement, using monitor origin and Placement.On rather than guessing offsets.
func hudScreenRect(t *testing.T, h *HUD, r layout.Rect) layout.Rect {
	t.Helper()
	if r.Empty() {
		t.Fatalf("the HUD region %+v is empty", r)
	}
	ox, oy := hudWindowOrigin(t, h)
	return layout.Rect{X: ox + r.X, Y: oy + r.Y, W: r.W, H: r.H}
}

// hudRegionPoint maps a surface-local point (x,y) through the capsule's placement onto its
// monitor.
func hudRegionPoint(t *testing.T, h *HUD, x, y int) desktop.Point {
	t.Helper()
	ox, oy := hudWindowOrigin(t, h)
	return desktop.Point{X: float64(ox + x), Y: float64(oy + y)}
}

// requireHUDPick verifies the effective GTK hit target at the surface-local point is a
// mapped widget inside the capsule, independent of Wayland input regions.
func requireHUDPick(t *testing.T, h *HUD, x, y int, what, diag string) gtk.Widgetter {
	t.Helper()
	hit := h.w.win.Pick(float64(x), float64(y), gtk.PickDefault)
	if hit == nil {
		t.Fatalf("%s: GTK pick at surface (%d,%d) returned nil; %s", what, x, y, diag)
	}
	base := gtk.BaseWidget(hit)
	if !base.Mapped() {
		t.Fatalf("%s: GTK pick at surface (%d,%d) = %s is not mapped; %s", what, x, y, hudWidgetTag(hit), diag)
	}
	sameCapsule := coreglib.BaseObject(hit).Native() == coreglib.BaseObject(h.w.capsule).Native()
	if !sameCapsule && !base.IsAncestor(h.w.capsule) {
		t.Fatalf("%s: GTK pick at surface (%d,%d) = %s, not inside capsule %s; %s",
			what, x, y, hudWidgetTag(hit), hudWidgetTag(h.w.capsule), diag)
	}
	return hit
}

func hudWidgetTag(w gtk.Widgetter) string {
	if w == nil {
		return "nil"
	}
	return fmt.Sprintf("%T native=%d", w, coreglib.BaseObject(w).Native())
}

func hudPointerDiag(h *HUD, presses int, caps gdk.SeatCapabilities, region layout.Rect, sx, sy int) string {
	p := h.placed
	monitor := "none"
	if p.Monitor != nil {
		if g := p.Monitor.Geometry(); g != nil {
			monitor = fmt.Sprintf("%s %dx%d@%v at (%d,%d)", p.Monitor.Connector(),
				g.Width(), g.Height(), p.Monitor.Scale(), g.X(), g.Y())
		} else {
			monitor = p.Monitor.Connector() + " no-geometry"
		}
	}
	ox, oy, ok := hudOrigin(h)
	if !ok {
		return fmt.Sprintf("presses=%d surface=(%d,%d) no-origin region=%+v placedRect=%+v win=%dx%d placement={edge=%d winW=%d winH=%d rect=%+v monitor=%s} seatCaps=%v",
			presses, sx, sy, region, p.Rect, p.WinW, p.WinH, p.Edge, p.WinW, p.WinH, p.Rect, monitor, caps)
	}
	return fmt.Sprintf("presses=%d surface=(%d,%d) on-screen=(%d,%d) region=%+v screen=%+v placedRect=%+v win=%dx%d placement={edge=%d winW=%d winH=%d rect=%+v monitor=%s} seatCaps=%v",
		presses, sx, sy, ox+sx, oy+sy, region,
		layout.Rect{X: ox + region.X, Y: oy + region.Y, W: region.W, H: region.H},
		p.Rect, p.WinW, p.WinH, p.Edge, p.WinW, p.WinH, p.Rect, monitor, caps)
}

func clickHUD(l *liveHUD, in *wayland.Input, what string, p desktop.Point) {
	l.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		l.t.Fatalf("%s: refusing to send input: %v", what, err)
	}
	l.offThread(what, func() error {
		ctx, cancel := context.WithTimeout(l.t.Context(), commandBudget)
		defer cancel()
		return in.Click(ctx, p, desktop.ButtonLeft, 1)
	})
}

func waitIdle(l *liveHUD, d time.Duration) {
	end := time.Now().Add(d)
	l.iterate("idle main-loop time", func() bool { return !time.Now().Before(end) })
}
