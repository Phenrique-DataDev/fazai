//go:build linux

package pointergtk

// Regression proof for implicit GTK popups during pointer pass-through on the private
// headless sway session (Boat only, driven by internal/ui/testdata/live-outputs.sh pointer
// mode). A real GtkEntry context menu — a popover GTK creates and owns, parented to the
// entry's inner text widget — is opened with an ordinary secondary click from the virtual
// pointer. Before any pass the test proves, in-process, that a native surface implementing
// GdkPopup is mapped, and on the compositor that a large interior patch of the output frame
// changed against the baseline.
//
// The regression: when PassThrough begins, that popup must be unmapped before fn runs —
// otherwise the xdg_popup surface keeps its own input region and swallows the very clicks
// the pass is supposed to let through. At fn entry the first frame must already show the
// patch back at baseline (no grace period) and no popup surface may be mapped. While
// suppressed, a click on a probe inside the window but outside where the menu was reaches
// nothing: the window's press count does not move and no popup reopens. After the confirmed
// restore the popup stays gone, and an ordinary secondary click opens the menu again,
// proving both restored input delivery and a healthy popover.

import (
	"context"
	"fmt"
	"image"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/cairo"
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// popupInput reuses the participant input session and adds the entry under test.
type popupInput struct {
	participantInput
	entry *gtk.Entry
}

func TestLivePopupPassThrough(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	app := gtk.NewApplication("dev.fazai.PointerGTKPopupLiveTest", gio.ApplicationNonUnique)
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
	// A blinking cursor is the one pixel that never stops moving in a focused entry; the
	// live tests already disable it through the standard GTK setting so settled frames
	// are really static.
	settings := gtk.SettingsGetDefault()
	if settings == nil {
		t.Fatal("the display has no default GTK settings")
	}
	settings.SetObjectProperty("gtk-cursor-blink", false)

	screen := &wayland.Screen{}
	vctx, vcancel := context.WithTimeout(t.Context(), participantLiveBudget)
	outs, err := screen.Outputs(vctx)
	vcancel()
	if err != nil {
		t.Fatalf("wayland outputs: %v", err)
	}
	if err := env.CheckOutputs(outs, env.Names()); err != nil {
		t.Fatalf("wayland outputs disagree with harness layout: %v", err)
	}
	out := env.Layout[env.Focus]
	shot := func(ctx context.Context) (desktop.Capture, error) {
		c, err := screen.Capture(ctx, env.Focus)
		if err != nil {
			return c, err
		}
		if c.Output.Name != out.Name || c.Output.Logical != out.Logical || c.Output.Scale != out.Scale {
			return c, fmt.Errorf("captured output %s at %+v scale %g is not the validated harness output %s at %+v scale %g",
				c.Output.Name, c.Output.Logical, c.Output.Scale, out.Name, out.Logical, out.Scale)
		}
		if err := uitest.CheckFullSize(c); err != nil {
			return c, err
		}
		return c, nil
	}

	x := &popupInput{participantInput: participantInput{
		t: t, env: env, in: wayland.NewInput(), coord: coord, app: app,
	}}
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

	restore := func(win *gtk.Window) RestoreRegion {
		return func() (*cairo.Region, error) {
			return RestoreNormal(win)
		}
	}
	win, reg, participant, presses, _ := x.openTarget("pointergtk popup passthrough", restore)
	defer x.closeTarget(win, reg, participant)

	// The entry sits above the receiver button; right-clicking its text opens the real
	// context menu popover while the receiver stays the large, solid hit target below.
	entry := gtk.NewEntry()
	entry.SetHExpand(true)
	entry.SetText("popup pass-through probe")
	x.root.Prepend(entry)
	x.entry = entry
	waitParticipant(t, "the entry to be allocated", func() bool {
		b, ok := entry.ComputeBounds(x.root)
		return ok && b.Width() >= 100 && b.Height() >= 20
	})
	waitPainted(t, win)

	node := x.waitArmed()
	entryPt := x.entryPoint(node)
	probe := x.probePoint(node)

	// Positive control before focus: when the baseline settles, the pointer is parked
	// on the entry at the exact point the secondary click will use, so neither receiver
	// hover nor focus changes can appear between the baseline and the menu frames.
	x.click("popup probe control", probe)
	x.waitPresses(presses, 1, "the probe positive-control press")
	x.clickEntry("popup entry focus", entryPt, desktop.ButtonLeft)
	x.waitPresses(presses, 2, "the entry focus press")

	base := x.settleShot("popup baseline", shot)

	// An ordinary secondary click opens the entry's implicit context menu.
	x.clickEntry("popup open menu", entryPt, desktop.ButtonRight)
	x.waitPresses(presses, 3, "the menu-opening secondary press")
	waitParticipant(t, "a mapped native GdkPopup", func() bool {
		_, mapped := x.scanPopups()
		return mapped > 0
	})
	menu := x.settleShot("popup menu open", shot)
	x.writeScene("popup-open", menu)

	// Compositor evidence: the menu is one large dense changed object. The interior
	// patch — the center half of its pixel bounds — is what later frames compare
	// against baseline, so soft shadows, edges and unrelated noise can never decide.
	parts := popupDiffComponents(base.Image, menu.Image, 0)
	if len(parts) == 0 {
		t.Fatal("the opened menu changed no pixels against baseline")
	}
	box, count := parts[0].box, parts[0].pixels
	area := box.Dx() * box.Dy()
	if count < 1500 || area == 0 || count*10 < area*3 {
		t.Fatalf("largest menu diff object is no large solid object: %d changed pixels in %v (density proof wants >= 1500 px and 30%%, %d diff objects)", count, box, len(parts))
	}
	patch := popupInterior(box)
	if patch.Dx() < 24 || patch.Dy() < 24 {
		t.Fatalf("menu interior patch %v too small (diff box %v, %d px)", patch, box, count)
	}
	if n, err := uitest.DiffPixels(base.Image, menu.Image, patch, 0); err != nil {
		t.Fatalf("compare menu interior patch: %v", err)
	} else if n*2 < patch.Dx()*patch.Dy() {
		t.Fatalf("menu interior patch %v changed only %d of %d pixels, want at least half", patch, n, patch.Dx()*patch.Dy())
	}
	probePx, err := uitest.CapturePixel(menu, probe)
	if err != nil {
		t.Fatalf("probe point: %v", err)
	}
	if probePx.In(box.Inset(-8)) {
		t.Fatalf("probe pixel %v lies inside the menu diff box %v inflated by 8: the suppressed click could hit the menu", probePx, box)
	}
	t.Logf("popup open: diff box %v, %d changed pixels, interior patch %v", box, count, patch)

	// Pass-through. The fn frame is captured before anything else inside fn: the popup
	// must already be gone on that first frame, with no grace period.
	inside := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock() // fn must never outlive the test, even on a failed assertion
	var fnFrame desktop.Capture
	var fnErr error
	pass := startParticipantPass(x.coord, func(ctx context.Context) error {
		fnFrame, fnErr = shot(ctx)
		close(inside)
		if fnErr != nil {
			return fmt.Errorf("capture the first frame inside fn: %w", fnErr)
		}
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
	if fnErr != nil {
		t.Fatalf("the first fn frame could not be captured: %v", fnErr)
	}
	x.writeScene("popup-fnstart", fnFrame)
	total, mapped := x.scanPopups()
	if mapped != 0 {
		t.Fatalf("%d of %d native GdkPopup surfaces still mapped when fn started, want none: pass-through leaves the menu swallowing clicks", mapped, total)
	}
	if n, err := uitest.DiffPixels(base.Image, fnFrame.Image, patch, 0); err != nil {
		t.Fatalf("compare fn-entry interior patch: %v", err)
	} else if n != 0 {
		t.Fatalf("interior patch %v still differs from baseline on the first fn frame in %d pixels: the popup is not gone when fn starts", patch, n)
	}

	// Suppressed click on the probe: inside the window, outside where the menu was. It
	// must reach nothing — no press, and the menu must not come back.
	x.click("popup suppressed probe", probe)
	x.idle(250 * time.Millisecond)
	if *presses != 3 {
		t.Fatalf("the suppressed probe click reached the window: %d presses, want still 3", *presses)
	}
	if _, mapped := x.scanPopups(); mapped != 0 {
		t.Fatal("the suppressed probe click reopened a popup")
	}
	// Park the pointer back on the entry before release: the baseline was taken with
	// the pointer there, so restored frames compare the same hover state and the
	// receiver never gains hover inside the patch area. The motion itself passes
	// through like every suppressed input.
	x.off("popup re-park pointer", func(ctx context.Context) error { return x.in.Move(ctx, entryPt) })
	unblock()
	if got := waitParticipantPass(t, pass); got.err != nil {
		t.Fatalf("popup suppression/restoration: %v", got.err)
	}
	x.refocus("after popup suppressed miss")

	// After the confirmed restore the menu stays gone.
	if _, mapped := x.scanPopups(); mapped != 0 {
		t.Fatal("a popup is mapped again after restoration without any gesture")
	}
	restored := x.settleShot("popup restored", shot)
	x.writeScene("popup-restored", restored)
	if n, err := uitest.DiffPixels(base.Image, restored.Image, patch, 0); err != nil {
		t.Fatalf("compare restored interior patch: %v", err)
	} else if n != 0 {
		t.Fatalf("interior patch %v differs from baseline after restoration in %d pixels: the popup did not stay gone", patch, n)
	}

	// Ordinary editing gestures work again: a secondary click delivers a press to the
	// window and opens the same menu, with the patch changing as before.
	x.clickEntry("popup reopen menu", entryPt, desktop.ButtonRight)
	x.waitPresses(presses, 4, "the restored menu-opening secondary press")
	waitParticipant(t, "the reopened native GdkPopup to map", func() bool {
		_, mapped := x.scanPopups()
		return mapped > 0
	})
	reopened := x.settleShot("popup reopened", shot)
	x.writeScene("popup-reopen", reopened)
	if n, err := uitest.DiffPixels(base.Image, reopened.Image, patch, 0); err != nil {
		t.Fatalf("compare reopened interior patch: %v", err)
	} else if n*2 < patch.Dx()*patch.Dy() {
		t.Fatalf("reopened interior patch %v changed only %d of %d pixels against baseline, want the menu back at half or more", patch, n, patch.Dx()*patch.Dy())
	}
	if *presses != 4 {
		t.Fatalf("final press count %d, want exactly 4 (control, focus, open, reopen)", *presses)
	}
}

// entryPoint is the center of the entry in desktop logical coordinates, proven against the
// placed widget and sway's window rect so the click and the scene cannot drift apart.
func (x *popupInput) entryPoint(node participantWindow) desktop.Point {
	x.t.Helper()
	b, ok := x.entry.ComputeBounds(x.root)
	if !ok || b.Width() <= 0 || b.Height() <= 0 {
		x.t.Fatalf("the entry has no placed bounds (ok %v)", ok)
	}
	p := desktop.Point{
		X: float64(node.x) + float64(b.X()) + float64(b.Width())/2,
		Y: float64(node.y) + float64(b.Y()) + float64(b.Height())/2,
	}
	if !node.contains(p) {
		x.t.Fatalf("entry center %+v is outside sway window %+v", p, node)
	}
	return p
}

// probePoint is inside the receiver button near its lower edge: inside the window but far
// below where the context menu can reach, so the suppressed click can never hit a menu item.
func (x *popupInput) probePoint(node participantWindow) desktop.Point {
	x.t.Helper()
	b, ok := x.receiver.ComputeBounds(x.root)
	if !ok || b.Width() <= 0 || b.Height() <= 0 {
		x.t.Fatalf("the receiver has no placed bounds (ok %v)", ok)
	}
	p := desktop.Point{
		X: float64(node.x) + float64(b.X()) + float64(b.Width())/2,
		Y: float64(node.y) + float64(b.Y()) + float64(b.Height()) - 30,
	}
	if !node.contains(p) {
		x.t.Fatalf("probe point %+v is outside sway window %+v", p, node)
	}
	return p
}

// clickEntry right- or left-clicks a point on the entry after the same guards armed uses
// for the receiver: private session, sway focus, GTK active, inside the entry's placed
// bounds and inside sway's window rect.
func (x *popupInput) clickEntry(what string, p desktop.Point, button desktop.Button) {
	x.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		x.t.Fatalf("%s: refusing to send input: %v", what, err)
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
	b, ok := x.entry.ComputeBounds(x.root)
	if !ok || b.Width() <= 0 || b.Height() <= 0 {
		x.t.Fatalf("%s: the entry has no placed bounds (ok %v)", what, ok)
	}
	rx, ry := float64(n.x)+float64(b.X()), float64(n.y)+float64(b.Y())
	rw, rh := float64(b.Width()), float64(b.Height())
	if p.X < rx || p.X >= rx+rw || p.Y < ry || p.Y >= ry+rh {
		x.t.Fatalf("%s: refusing to click %+v: outside entry %.1f,%.1f %.1fx%.1f; sway %+v",
			what, p, rx, ry, rw, rh, n)
	}
	if !n.contains(p) {
		x.t.Fatalf("%s: refusing to click %+v: outside sway window %+v", what, p, n)
	}
	x.off(what, func(ctx context.Context) error { return x.in.Click(ctx, p, button, 1) })
}

// scanPopups walks the whole widget tree below the window and counts the distinct native
// surfaces implementing GdkPopup, mapped or not. The entry's context-menu popover is
// parented inside the entry's inner text widget, so it is always in this tree once GTK has
// created it; before the first menu opening there is nothing to find.
func (x *popupInput) scanPopups() (total, mapped int) {
	x.t.Helper()
	seen := map[uintptr]bool{}
	var walk func(w gtk.Widgetter)
	walk = func(w gtk.Widgetter) {
		for c := gtk.BaseWidget(w).FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
			native := gtk.BaseWidget(c).Native()
			if native != nil {
				if surface := native.Surface(); surface != nil {
					s := gdk.BaseSurface(surface)
					if s != nil && s.Object != nil && s.Object.IsA(gdk.GTypePopup) {
						key := s.Object.Native()
						if !seen[key] {
							seen[key] = true
							total++
							if s.Mapped() {
								mapped++
							}
						}
					}
				}
			}
			walk(c)
		}
	}
	walk(x.win)
	return total, mapped
}

// settleShot captures the focused output until two consecutive frames are exactly
// identical, the settled-frame idiom of the other live tests: proof the scene is static,
// never a fixed sleep. Captures run off the GTK thread through x.off.
func (x *popupInput) settleShot(what string, shot func(context.Context) (desktop.Capture, error)) desktop.Capture {
	x.t.Helper()
	deadline := time.Now().Add(participantLiveBudget)
	var prev desktop.Capture
	for {
		x.idle(80 * time.Millisecond)
		var c desktop.Capture
		x.off(what+" capture", func(ctx context.Context) error {
			var err error
			c, err = shot(ctx)
			return err
		})
		if prev.Image != nil {
			n, err := uitest.DiffPixels(prev.Image, c.Image, c.Image.Bounds(), 0)
			if err != nil {
				x.t.Fatalf("%s: compare settled frames: %v", what, err)
			}
			if n == 0 {
				return c
			}
		}
		prev = c
		if time.Now().After(deadline) {
			x.t.Fatalf("%s: no two identical frames within %v", what, participantLiveBudget)
		}
	}
}

// writeScene exports one frame as evidence; a write failure means the harness cannot
// export anything, so it fails the test rather than hiding the proof.
func (x *popupInput) writeScene(scene string, c desktop.Capture) {
	x.t.Helper()
	if c.Image == nil {
		x.t.Fatalf("scene %s has no frame to write", scene)
	}
	if err := uitest.WriteCapture(x.env.Dir, scene, c); err != nil {
		x.t.Fatalf("write scene %s: %v", scene, err)
	}
}

// popupDiffPart is one 4-connected island of differing pixels.
type popupDiffPart struct {
	box    image.Rectangle
	pixels int
}

// popupDiffComponents scans the whole frame for pixels differing between a and b and
// returns the 4-connected islands of change, largest first. A whole-screen bounding box
// could merge unrelated objects — a stray noise speck far from the menu would widen its
// bounds and corrupt the interior patch — so the proof uses only the largest component,
// like ptrFillParts does for fill islands in the niri proof.
func popupDiffComponents(a, b *image.RGBA, tol uint8) []popupDiffPart {
	r := a.Bounds().Intersect(b.Bounds())
	if r.Empty() {
		return nil
	}
	w, h := r.Dx(), r.Dy()
	diff := make([]bool, w*h)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if !uitest.Near(a.RGBAAt(x, y), b.RGBAAt(x, y), tol) {
				diff[(y-r.Min.Y)*w+x-r.Min.X] = true
			}
		}
	}
	index := func(p image.Point) int { return (p.Y-r.Min.Y)*w + p.X - r.Min.X }
	var parts []popupDiffPart
	var stack []image.Point
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			start := image.Pt(x, y)
			if !diff[index(start)] {
				continue
			}
			diff[index(start)] = false
			part := popupDiffPart{box: image.Rect(x, y, x+1, y+1)}
			stack = append(stack[:0], start)
			for len(stack) > 0 {
				q := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				part.pixels++
				part.box = part.box.Union(image.Rect(q.X, q.Y, q.X+1, q.Y+1))
				for _, n := range [4]image.Point{
					{X: q.X - 1, Y: q.Y}, {X: q.X + 1, Y: q.Y},
					{X: q.X, Y: q.Y - 1}, {X: q.X, Y: q.Y + 1},
				} {
					if !n.In(r) || !diff[index(n)] {
						continue
					}
					diff[index(n)] = false
					stack = append(stack, n)
				}
			}
			parts = append(parts, part)
		}
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].pixels > parts[j].pixels })
	return parts
}

// popupInterior is the center half of r: far enough from every edge that soft menu shadows
// and border anti-aliasing cannot decide the baseline comparison.
func popupInterior(r image.Rectangle) image.Rectangle {
	dx, dy := r.Dx()/4, r.Dy()/4
	return image.Rect(r.Min.X+dx, r.Min.Y+dy, r.Max.X-dx, r.Max.Y-dy)
}
