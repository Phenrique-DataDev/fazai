//go:build linux

package pointergtk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const participantLiveBudget = 8 * time.Second

type participantPass struct {
	err error
	ran bool
}

// TestLiveParticipantCommitBarrier exercises the real frame barrier on a mapped GTK
// toplevel: suppression and restoration finish asynchronously, a remap inside the pass is
// prepared before its first visible frame, and restoration after that remap still confirms.
// Input-hit proof belongs to the end-to-end capture gate; this test isolates the GTK commit
// lifecycle that gate depends on.
func TestLiveParticipantCommitBarrier(t *testing.T) {
	uitest.Live(t)
	uitest.RequirePrivateWayland(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	app := gtk.NewApplication("dev.fazai.PointerGTKLiveTest", gio.ApplicationNonUnique)
	ctx, cancel := context.WithTimeout(t.Context(), participantLiveBudget)
	defer cancel()
	if err := app.Register(ctx); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()
	reg, err := coord.RegisterSurface(func(bool) {})
	if err != nil {
		t.Fatalf("register capture surface: %v", err)
	}
	defer reg.Unregister()

	win := gtk.NewWindow()
	win.SetApplication(app)
	win.SetTitle("pointergtk frame barrier")
	win.SetDefaultSize(240, 160)
	win.SetChild(gtk.NewLabel("frame barrier target"))
	restore := func() (*cairo.Region, error) {
		return RestoreNormal(win)
	}
	participant, err := NewParticipant(win, reg, restore)
	if err != nil {
		win.Destroy()
		t.Fatalf("NewParticipant: %v", err)
	}
	defer win.Destroy()
	defer participant.Close()

	win.Present()
	waitParticipant(t, "the test window to map", func() bool { return participantMapped(win) })
	if participant.layoutHandle != 0 {
		t.Fatal("layout hook installed at baseline before any suppression")
	}

	inside := make(chan struct{})
	release := make(chan struct{})
	first := startParticipantPass(coord, func(ctx context.Context) error {
		close(inside)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	waitParticipant(t, "PassThrough to enter fn", func() bool {
		select {
		case <-inside:
			return true
		default:
			return false
		}
	})
	if participant.layoutHandle == 0 {
		t.Fatal("layout hook absent while suppression is pushed")
	}
	close(release)
	gotFirst := waitParticipantPass(t, first)
	if gotFirst.err != nil {
		t.Fatalf("mapped suppression/restoration: %v", gotFirst.err)
	}
	if !gotFirst.ran {
		t.Fatal("PassThrough did not run fn after suppression was acknowledged")
	}
	if participant.layoutHandle != 0 {
		t.Fatal("layout hook survived restoration")
	}

	remapInside := make(chan struct{})
	remapRelease := make(chan struct{})
	remap := startParticipantPass(coord, func(ctx context.Context) error {
		close(remapInside)
		select {
		case <-remapRelease:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	waitParticipant(t, "PassThrough to enter fn", func() bool {
		select {
		case <-remapInside:
			return true
		default:
			return false
		}
	})
	win.SetVisible(false)
	waitParticipant(t, "the test window to unmap", func() bool { return !win.Mapped() })
	win.Present()
	waitParticipant(t, "the test window to remap", func() bool { return participantMapped(win) })
	if participant.layoutHandle == 0 {
		t.Fatal("layout hook not reinstalled on a suppressed remap")
	}
	close(remapRelease)
	got := waitParticipantPass(t, remap)
	if got.err != nil {
		t.Fatalf("restoration after a suppressed remap: %v", got.err)
	}
	if !got.ran {
		t.Fatal("remap PassThrough did not run fn")
	}
	if participant.layoutHandle != 0 {
		t.Fatal("layout hook survived restoration after a suppressed remap")
	}
}

type participantInput struct {
	t        *testing.T
	env      uitest.OutputEnv
	in       *wayland.Input
	coord    *capture.Coordinator
	app      *gtk.Application
	win      *gtk.Window
	root     *gtk.Box
	receiver *gtk.Button
	title    string
}

// TestLiveParticipantInputRegions uses the harness's virtual pointer, not emitted GTK
// signals: a press is counted only when sway really delivers it to the target surface. It
// proves that a mapped toplevel stops receiving presses while suppressed and receives them
// again after the confirmed restore, and that a moving custom hit region restores its newest
// bounds rather than the bounds it had when suppression began.
func TestLiveParticipantInputRegions(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	app := gtk.NewApplication("dev.fazai.PointerGTKInputLiveTest", gio.ApplicationNonUnique)
	ctx, cancel := context.WithTimeout(t.Context(), participantLiveBudget)
	defer cancel()
	if err := app.Register(ctx); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()
	out := env.Layout[env.Focus]
	x := &participantInput{
		t: t, env: env, in: wayland.NewInput(), coord: coord, app: app,
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := x.in.ReleaseAll(ctx); err != nil {
			t.Errorf("release virtual input: %v", err)
		}
	}()
	x.off("warm the virtual keyboard", func(ctx context.Context) error { return x.in.Keys(ctx, []string{"shift"}) })
	x.off("warm the virtual pointer", func(ctx context.Context) error {
		return x.in.Move(ctx, desktop.Point{X: out.Logical.X + 4, Y: out.Logical.Y + 4})
	})
	seat := display.DefaultSeat()
	if seat == nil {
		t.Fatal("the display has no seat")
	}
	waitParticipant(t, "the seat to have keyboard and pointer capabilities", func() bool {
		caps := gdk.BaseSeat(seat).Capabilities()
		return caps.Has(gdk.SeatCapabilityKeyboard) && caps.Has(gdk.SeatCapabilityPointer)
	})

	x.checkNormalToplevel()
	x.checkLatestCustomRegion()
}

func (x *participantInput) checkNormalToplevel() {
	x.t.Helper()
	restore := func(win *gtk.Window) RestoreRegion {
		return func() (*cairo.Region, error) {
			// The same shared normal-window path the shell window uses: force allocation
			// and let GtkWindow reinstall its exact decorated hit bounds before the
			// confirmed paint.
			return RestoreNormal(win)
		}
	}
	win, reg, participant, presses, node := x.openTarget("pointergtk normal input", restore)
	center := desktop.Point{X: float64(node.x + node.w/2), Y: float64(node.y + node.h/2)}

	x.click("normal baseline", center)
	x.waitPresses(presses, 1, "the normal window baseline press")
	x.suppressedClick(center, presses, 1, "the normal window")
	x.click("normal restored", center)
	x.waitPresses(presses, 2, "the normal window restored press")
	x.closeTarget(win, reg, participant)
}

func (x *participantInput) checkLatestCustomRegion() {
	x.t.Helper()
	title := "pointergtk moving input"
	regionX := 0
	restore := func() (*cairo.Region, error) {
		return participantCustomRegion(regionX)
	}
	win, reg, participant, presses, node := x.openTarget(title, func(*gtk.Window) RestoreRegion { return restore })
	left := desktop.Point{X: float64(node.x + 40), Y: float64(node.y + 100)}
	right := desktop.Point{X: float64(node.x + 200), Y: float64(node.y + 100)}

	initial, err := participantCustomRegion(0)
	if err != nil {
		participant.Close()
		reg.Unregister()
		win.Destroy()
		x.clearTarget()
		x.t.Fatalf("initial custom region: %v", err)
	}
	x.installRegion(win, participant, initial, "initial left custom region")
	x.click("custom baseline", left)
	x.waitPresses(presses, 1, "the initial custom left-region press")
	x.click("custom right baseline", right)
	x.idle(250 * time.Millisecond)
	if *presses != 1 {
		x.t.Fatalf("the initial right baseline received a press (%d total), want still 1 outside the left region", *presses)
	}
	x.refocus("after initial right baseline miss")

	release, pass := x.startBlockedPass()
	regionX = 160 // motion while suppressed: restoration must use these newest bounds
	x.click("custom suppressed", right)
	x.idle(250 * time.Millisecond)
	if *presses != 1 {
		x.t.Fatalf("the suppressed custom surface received %d presses, want still 1", *presses)
	}
	close(release)
	if got := waitParticipantPass(x.t, pass); got.err != nil {
		x.t.Fatalf("custom region restore: %v", got.err)
	}
	x.refocus("after custom suppressed miss")

	x.click("custom newest restored", right)
	x.waitPresses(presses, 2, "the newest custom region restored press")
	x.click("custom stale region", left)
	x.idle(250 * time.Millisecond)
	if *presses != 2 {
		x.t.Fatalf("the stale custom region received a press (%d total), want only the newest region", *presses)
	}
	x.closeTarget(win, reg, participant)
}

func (x *participantInput) openTarget(title string, restoreFor func(*gtk.Window) RestoreRegion) (*gtk.Window, *capture.Surface, *Participant, *int, participantWindow) {
	x.t.Helper()
	win := gtk.NewWindow()
	win.SetApplication(x.app)
	win.SetTitle(title)
	win.SetDefaultSize(240, 160)
	// Keep CSD shadow and resize edges without a title bar, like the shell window, so the
	// root box and the full-window receiver button cover the content area.
	titlebar := gtk.NewBox(gtk.OrientationHorizontal, 0)
	titlebar.SetVisible(false)
	win.SetTitlebar(titlebar)
	root := gtk.NewBox(gtk.OrientationVertical, 0)
	root.SetHExpand(true)
	root.SetVExpand(true)
	receiver := gtk.NewButtonWithLabel("input target")
	receiver.SetHExpand(true)
	receiver.SetVExpand(true)
	root.Append(receiver)
	win.SetChild(root)
	presses := new(int)
	press := gtk.NewGestureClick()
	press.SetButton(0) // count every button: the popup test secondary-clicks the entry
	press.SetPropagationPhase(gtk.PhaseCapture)
	press.ConnectPressed(func(int, float64, float64) {
		*presses++
	})
	win.AddController(press)

	reg, err := x.coord.RegisterSurface(func(bool) {})
	if err != nil {
		win.Destroy()
		x.t.Fatalf("register capture surface: %v", err)
	}
	participant, err := NewParticipant(win, reg, restoreFor(win))
	if err != nil {
		reg.Unregister()
		win.Destroy()
		x.t.Fatalf("NewParticipant: %v", err)
	}
	x.win, x.root, x.receiver, x.title = win, root, receiver, title
	win.Present()
	waitParticipant(x.t, title+" to map", func() bool { return participantMapped(win) })
	waitPainted(x.t, win)
	node := x.waitArmed()
	x.t.Logf("target %q ready: sway %+v; GTK mapped %v active %v size %dx%d", title, node, win.Mapped(), win.IsActive(), win.Width(), win.Height())
	return win, reg, participant, presses, node
}

func (x *participantInput) closeTarget(win *gtk.Window, reg *capture.Surface, participant *Participant) {
	x.t.Helper()
	participant.Close()
	reg.Unregister()
	win.Destroy()
	x.clearTarget()
	x.idle(100 * time.Millisecond)
}

func (x *participantInput) clearTarget() {
	x.win, x.root, x.receiver, x.title = nil, nil, nil, ""
}

func (x *participantInput) startBlockedPass() (chan struct{}, <-chan participantPass) {
	inside := make(chan struct{})
	release := make(chan struct{})
	pass := startParticipantPass(x.coord, func(ctx context.Context) error {
		close(inside)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	waitParticipant(x.t, "PassThrough to enter fn", func() bool {
		select {
		case <-inside:
			return true
		default:
			return false
		}
	})
	return release, pass
}

func (x *participantInput) suppressedClick(p desktop.Point, presses *int, before int, what string) {
	x.t.Helper()
	release, pass := x.startBlockedPass()
	x.click(what+" suppressed", p)
	x.idle(250 * time.Millisecond)
	if *presses != before {
		x.t.Fatalf("%s received %d presses while suppressed, want still %d", what, *presses, before)
	}
	close(release)
	if got := waitParticipantPass(x.t, pass); got.err != nil {
		x.t.Fatalf("%s suppression/restoration: %v", what, got.err)
	}
	// The deliberate miss hit the desktop, which takes keyboard focus; reacquire it
	// before the restored click, limited to our own process.
	x.refocus(what + " after suppressed miss")
}

func (x *participantInput) waitPresses(presses *int, want int, what string) {
	x.t.Helper()
	deadline := time.Now().Add(participantLiveBudget)
	for *presses < want {
		if time.Now().After(deadline) {
			x.t.Fatalf("%s: %d presses, want at least %d; %s", what, *presses, want, x.diag())
		}
		x.idle(20 * time.Millisecond)
	}
}

func (x *participantInput) diag() string {
	x.t.Helper()
	n := x.swayWindow(x.title)
	active, mapped := false, false
	if x.win != nil {
		active, mapped = x.win.IsActive(), x.win.Mapped()
	}
	return fmt.Sprintf("GTK mapped %v active %v; sway %+v", mapped, active, n)
}

func (x *participantInput) click(what string, p desktop.Point) {
	x.t.Helper()
	x.armed(what, p)
	x.off(what, func(ctx context.Context) error { return x.in.Click(ctx, p, desktop.ButtonLeft, 1) })
}

// armed mirrors interaction_live_test.go: before every click the private session, sway's
// focused window and GTK's active state must all hold, and the point must lie inside the
// receiver button's actual placed bounds.
func (x *participantInput) armed(what string, p desktop.Point) {
	x.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		x.t.Fatalf("%s: refusing to send input: %v", what, err)
	}
	if x.win == nil || x.root == nil || x.receiver == nil {
		x.t.Fatalf("%s: no target window", what)
	}
	n := x.swayWindow(x.title)
	if !n.found || !n.focused || n.otherFocused != "" {
		x.t.Fatalf("%s: refusing to click %+v: sway does not focus %q (%+v); GTK mapped %v active %v",
			what, p, x.title, n, x.win.Mapped(), x.win.IsActive())
	}
	if !x.win.Mapped() || !x.win.IsActive() {
		x.t.Fatalf("%s: refusing to click %+v: GTK target mapped %v active %v; sway %+v",
			what, p, x.win.Mapped(), x.win.IsActive(), n)
	}
	b, ok := x.receiver.ComputeBounds(x.root)
	if !ok || b.Width() <= 0 || b.Height() <= 0 {
		x.t.Fatalf("%s: receiver button has no placed bounds (ok %v)", what, ok)
	}
	rx, ry := float64(n.x)+float64(b.X()), float64(n.y)+float64(b.Y())
	rw, rh := float64(b.Width()), float64(b.Height())
	if p.X < rx || p.X >= rx+rw || p.Y < ry || p.Y >= ry+rh {
		x.t.Fatalf("%s: refusing to click %+v: outside receiver %.1f,%.1f %.1fx%.1f; sway %+v; GTK mapped %v active %v",
			what, p, rx, ry, rw, rh, n, x.win.Mapped(), x.win.IsActive())
	}
	if !n.contains(p) {
		x.t.Fatalf("%s: refusing to click %+v: outside sway window %+v; GTK mapped %v active %v",
			what, p, n, x.win.Mapped(), x.win.IsActive())
	}
	x.t.Logf("%s: click logical %+v in receiver %.1f,%.1f %.1fx%.1f; sway %+v; GTK active %v",
		what, p, rx, ry, rw, rh, n, x.win.IsActive())
}

// refocus gives keyboard focus back to the target after a deliberate miss hit the desktop.
// It only ever addresses our own PID on the vetted private sway socket, then runs the same
// armed guard before any further click.
func (x *participantInput) refocus(what string) {
	x.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		x.t.Fatalf("%s: refusing to refocus: %v", what, err)
	}
	if x.win == nil || x.title == "" || x.env.SwaySock == "" {
		x.t.Fatalf("%s: no target window or private sway socket", what)
	}
	n := x.swayWindow(x.title)
	if !n.found || n.w <= 0 || n.h <= 0 {
		x.t.Fatalf("%s: refusing to refocus %q: sway %+v", what, x.title, n)
	}
	if !x.win.Mapped() {
		x.t.Fatalf("%s: refusing to refocus %q: GTK window is not mapped", what, x.title)
	}
	pid := os.Getpid()
	x.off(what+" focus own pid", func(ctx context.Context) error {
		if err := uitest.PrivateWayland(); err != nil {
			return err
		}
		env, err := uitest.LiveOutputs()
		if err != nil {
			return err
		}
		if env.SwaySock != x.env.SwaySock {
			return fmt.Errorf("sway socket changed from %q to %q", x.env.SwaySock, env.SwaySock)
		}
		sock := env.SwaySock
		cmd := exec.CommandContext(ctx, "swaymsg", "-s", sock,
			fmt.Sprintf("[pid=%d] focus", pid))
		cmd.Env = append(os.Environ(), "SWAYSOCK="+sock)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("swaymsg [pid=%d] focus: %w: %s", pid, err, strings.TrimSpace(string(out)))
		}
		return nil
	})
	x.waitArmed()
	x.t.Logf("%s: refocused own pid %d window %q", what, pid, x.title)
}

func (x *participantInput) idle(d time.Duration) {
	end := time.Now().Add(d)
	waitParticipant(x.t, "idle main-loop time", func() bool { return !time.Now().Before(end) })
}

func (x *participantInput) off(what string, fn func(ctx context.Context) error) {
	x.t.Helper()
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(x.t.Context(), participantLiveBudget)
	go func() {
		defer cancel()
		done <- fn(ctx)
	}()
	var err error
	waitParticipant(x.t, what, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	})
	if err != nil {
		x.t.Fatalf("%s: %v", what, err)
	}
}

type participantWindow struct {
	found, focused bool
	otherFocused   string
	x, y, w, h     int
}

func (n participantWindow) contains(p desktop.Point) bool {
	return p.X >= float64(n.x) && p.Y >= float64(n.y) && p.X < float64(n.x+n.w) && p.Y < float64(n.y+n.h)
}

type participantSwayNode struct {
	Name       string                `json:"name"`
	PID        int                   `json:"pid"`
	Focused    bool                  `json:"focused"`
	Rect       participantSwayRect   `json:"rect"`
	WindowRect participantSwayRect   `json:"window_rect"`
	Nodes      []participantSwayNode `json:"nodes"`
	Floating   []participantSwayNode `json:"floating_nodes"`
}

type participantSwayRect struct{ X, Y, Width, Height int }

func (x *participantInput) swayWindow(title string) participantWindow {
	x.t.Helper()
	var n participantWindow
	x.off("sway's tree", func(ctx context.Context) error {
		var err error
		n, err = queryParticipantSway(ctx, x.env.SwaySock, title)
		return err
	})
	return n
}

func (x *participantInput) waitArmed() participantWindow {
	x.t.Helper()
	deadline := time.Now().Add(participantLiveBudget)
	for {
		n := x.swayWindow(x.title)
		if n.found && n.focused && n.otherFocused == "" && n.w > 0 && n.h > 0 &&
			x.win != nil && x.win.Mapped() && x.win.IsActive() {
			return n
		}
		if time.Now().After(deadline) {
			active, mapped := false, false
			var ww, wh int
			if x.win != nil {
				active, mapped = x.win.IsActive(), x.win.Mapped()
				ww, wh = x.win.Width(), x.win.Height()
			}
			x.t.Fatalf("target %q never became ready: sway %+v; GTK mapped %v active %v size %dx%d",
				x.title, n, mapped, active, ww, wh)
		}
		x.idle(50 * time.Millisecond)
	}
}

func participantMapped(win *gtk.Window) bool {
	if !win.Mapped() {
		return false
	}
	native := win.Widget.Native()
	if native == nil {
		return false
	}
	surface := native.Surface()
	if surface == nil {
		return false
	}
	s := gdk.BaseSurface(surface)
	return s.Mapped() && s.Width() > 0 && s.Height() > 0
}

// waitPainted waits until the target has painted two frames, like interaction_live_test's
// settle: a mapped toplevel with a committed buffer before any click is sent.
func waitPainted(t *testing.T, win *gtk.Window) {
	t.Helper()
	clocker := win.FrameClock()
	if clocker == nil {
		t.Fatal("target window has no frame clock")
	}
	fc := gdk.BaseFrameClock(clocker)
	painted := 0
	handle := fc.ConnectAfterPaint(func() {
		painted++
		if painted < 2 {
			win.QueueDraw()
		}
	})
	defer fc.HandlerDisconnect(handle)
	win.QueueDraw()
	waitParticipant(t, "target window to paint two frames", func() bool { return painted >= 2 })
}

func participantCustomRegion(x int) (*cairo.Region, error) {
	// Tall enough for the tiled test window; the surface clips the region naturally.
	return (*cairo.Region)(nil).CreateRectangle(cairo.RectangleNew(x, 0, 80, 1000))
}

func (x *participantInput) installRegion(win *gtk.Window, participant *Participant, region *cairo.Region, what string) {
	x.t.Helper()
	participant.attachSurface()
	if participant.surface == nil || participant.wayland == nil {
		x.t.Fatalf("%s: the mapped window has no Wayland surface", what)
	}
	participant.surface.SetInputRegion(region)
	participant.wayland.ForceNextCommit()
	participant.surface.QueueRender()
	if !participantMapped(win) {
		x.t.Fatalf("%s: the window is no longer mapped", what)
	}
	x.idle(250 * time.Millisecond)
}

func queryParticipantSway(ctx context.Context, sock, title string) (participantWindow, error) {
	var zero participantWindow
	if sock == "" {
		return zero, errors.New("no SWAYSOCK of the private sway")
	}
	cmd := exec.CommandContext(ctx, "swaymsg", "-s", sock, "-r", "-t", "get_tree")
	cmd.Env = append(os.Environ(), "SWAYSOCK="+sock)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return zero, fmt.Errorf("swaymsg get_tree: %w: %s", err, stderr.String())
	}
	var root participantSwayNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return zero, fmt.Errorf("read sway's tree: %w", err)
	}
	pid, count := os.Getpid(), 0
	var out participantWindow
	var walk func(n participantSwayNode)
	walk = func(n participantSwayNode) {
		if n.PID == pid && n.Name == title {
			count++
			out.found = true
			out.focused = n.Focused
			out.x = n.Rect.X + n.WindowRect.X
			out.y = n.Rect.Y + n.WindowRect.Y
			out.w = n.WindowRect.Width
			out.h = n.WindowRect.Height
		} else if n.PID > 0 && n.Focused {
			out.otherFocused = fmt.Sprintf("pid %d %q", n.PID, n.Name)
		}
		for _, child := range n.Nodes {
			walk(child)
		}
		for _, child := range n.Floating {
			walk(child)
		}
	}
	walk(root)
	if count > 1 {
		return zero, fmt.Errorf("sway has %d windows of pid %d titled %q, want one", count, pid, title)
	}
	return out, nil
}

func startParticipantPass(coord *capture.Coordinator, fn func(context.Context) error) <-chan participantPass {
	out := make(chan participantPass, 1)
	go func() {
		ran := false
		ctx, cancel := context.WithTimeout(context.Background(), participantLiveBudget)
		defer cancel()
		err := coord.PassThrough(ctx, func() error {
			ran = true
			if fn == nil {
				return nil
			}
			return fn(ctx)
		})
		out <- participantPass{err: err, ran: ran}
	}()
	return out
}

func waitParticipantPass(t *testing.T, ch <-chan participantPass) participantPass {
	t.Helper()
	var got participantPass
	waitParticipant(t, "PassThrough to return", func() bool {
		select {
		case got = <-ch:
			return true
		default:
			return false
		}
	})
	return got
}

func waitParticipant(t *testing.T, what string, done func() bool) {
	t.Helper()
	wake := coreglib.TimeoutAdd(20, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(participantLiveBudget)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %v", what, participantLiveBudget)
		}
		ctx.Iteration(true)
	}
}
