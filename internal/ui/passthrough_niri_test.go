//go:build linux

package ui

// Reproduction and proof for pointer pass-through on a private nested niri session
// (Boat only, driven by internal/ui/testdata/live-niri.sh pointer mode). A plain normal
// window with one real button fills the output under the HUD's approval capsule. The real
// tools registry takes a screenshot (which hides the HUD) and clicks:
//   - an unobstructed control point on the button, proving the tool click path;
//   - the Allow button's center, which the HUD covers, proving the button beneath receives
//     the click exactly once and the HUD answers nothing while PassThrough is active.
//
// After PassThrough releases, ordinary virtual-pointer clicks answer Deny and then Allow on
// the HUD's own buttons, proving the HUD's input region comes back. The test fails if the
// session skips, the outputs or HUD layer are missing, the button does not lie under the
// capsule, the virtual pointer protocol is unavailable, or no captures are written.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os/exec"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	ptrReceiverTitle = "fazai-passthrough-receiver"
	ptrBudget        = 12 * time.Second
	ptrPoll          = 100 * time.Millisecond
	ptrMinFill       = 64 // exact fill pixels a button must show to be found

	// ptrReceiverCSS paints the receiving button one exact colour that appears nowhere in
	// the HUD palette, so captures can tell the receiver from the capsule and its controls.
	ptrReceiverCSS = `button.ptr-receiver {
  background-color: #1f8a70;
  background-image: none;
  border: none;
  border-radius: 0;
  box-shadow: none;
  outline: none;
  padding: 0;
  min-height: 0;
  min-width: 0;
}
button.ptr-receiver:hover,
button.ptr-receiver:active,
button.ptr-receiver:focus {
  background-color: #1f8a70;
  background-image: none;
  box-shadow: none;
  outline: none;
}`
)

var ptrReceiverFill = color.RGBA{0x1f, 0x8a, 0x70, 0xff}

// ptrAnswer is one HUD approval answer the controller received.
type ptrAnswer struct {
	ID    string
	Allow bool
}

// ptrCtl is the scripted controller plus an exact log of HUD Answer calls.
type ptrCtl struct {
	*testController
	mu      sync.Mutex
	answers []ptrAnswer
}

func (c *ptrCtl) Answer(id string, allow bool) {
	c.mu.Lock()
	c.answers = append(c.answers, ptrAnswer{ID: id, Allow: allow})
	c.mu.Unlock()
	c.testController.Controller.Answer(id, allow)
}

func (c *ptrCtl) answerLog() []ptrAnswer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ptrAnswer(nil), c.answers...)
}

// ptrReceiver is the normal window and its real button under the HUD capsule.
type ptrReceiver struct {
	win    *gtk.Window
	css    *gtk.CSSProvider
	clicks atomic.Int64
}

func TestLiveNiriPassThrough(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireNiriOutputs(t)
	out, ok := env.Layout[env.Focus]
	if !ok {
		t.Fatalf("focused output %q is not in the layout %v", env.Focus, env.Names())
	}

	screen := &wayland.Screen{}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	outs, err := screen.Outputs(ctx)
	cancel()
	if err != nil {
		t.Fatalf("wayland outputs: %v", err)
	}
	if err := env.CheckOutputs(outs, env.Names()); err != nil {
		t.Fatalf("wayland outputs disagree with harness layout: %v", err)
	}

	shot := func() (desktop.Capture, error) {
		cctx, ccancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer ccancel()
		c, err := screen.Capture(cctx, env.Focus)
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

	pending1 := &core.Approval{
		ID: "ptr-ap-1", StepID: "ptr-step-1",
		Title: "Run a command?", Detail: "touch /tmp/fazai-pointer-proof",
		Risk: "Runs a shell command", Expires: time.Now().Add(10 * time.Minute),
	}
	ctl := &ptrCtl{testController: newTestController(core.Status{
		State: core.StateWaiting,
		Conversation: core.Conversation{
			ID: "ptr-1",
			Messages: []core.Message{{
				Role: core.RoleUser, Text: "Check the release notes",
			}},
		},
		Pending:  pending1,
		Settings: core.DefaultSettings(),
	})}
	app := NewApp()
	stop := startTestApp(t, app, ctl, true)

	// Activation barrier: the HUD is registered with capture and mapped once this returns.
	actCtx, actCancel := context.WithTimeout(t.Context(), 10*time.Second)
	err = app.Overlay().HideForCapture(actCtx, func() error { return nil })
	actCancel()
	if err != nil {
		t.Fatalf("activation barrier: %v", err)
	}

	// A normal, undecorated GTK window whose single button fills the output niri tiles it
	// into, on the GTK thread of App.Run.
	recv := &ptrReceiver{}
	if err := ptrOnGTK("create receiving window", func() error {
		display := gdk.DisplayGetDefault()
		if display == nil {
			return errors.New("no default GDK display")
		}
		if app.gtkApp == nil {
			return errors.New("the UI application did not start")
		}
		css := gtk.NewCSSProvider()
		css.LoadFromString(ptrReceiverCSS)
		btn := gtk.NewButton()
		btn.AddCSSClass("ptr-receiver")
		btn.SetHExpand(true)
		btn.SetVExpand(true)
		btn.SetFocusable(false)
		btn.ConnectClicked(func() { recv.clicks.Add(1) })
		win := gtk.NewWindow()
		win.SetApplication(app.gtkApp)
		win.SetTitle(ptrReceiverTitle)
		win.SetDecorated(false)
		win.SetChild(btn)
		gtk.StyleContextAddProviderForDisplay(display, css, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
		win.Present()
		recv.win, recv.css = win, css
		return nil
	}); err != nil {
		t.Fatalf("receiving window: %v", err)
	}
	destroyed := false
	destroyRecv := func() {
		if destroyed || recv.win == nil {
			return
		}
		destroyed = true
		if err := ptrOnGTK("destroy receiving window", func() error {
			if d := gdk.DisplayGetDefault(); d != nil && recv.css != nil {
				gtk.StyleContextRemoveProviderForDisplay(d, recv.css)
			}
			if recv.win != nil {
				recv.win.Destroy()
			}
			recv.win = nil
			return nil
		}); err != nil {
			t.Errorf("destroy receiving window: %v", err)
		}
	}
	defer destroyRecv()

	in := wayland.NewInput()
	t.Cleanup(func() {
		if err := uitest.PrivateWayland(); err != nil {
			return
		}
		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rcancel()
		if err := in.ReleaseAll(rctx); err != nil {
			t.Errorf("release the virtual pointer: %v", err)
		}
	})

	// Park the pointer away from the capsule; this also proves the virtual pointer exists.
	park := desktop.Point{X: out.Logical.X + 16, Y: out.Logical.Y + out.Logical.H - 16}
	ptrRaw(t, in, "park the pointer", func(ctx context.Context) error { return in.Move(ctx, park) })

	// The bare frame is captured with every fazai surface hidden, only after the receiving
	// window has tiled and painted a stable frame: before that there is nothing beneath the HUD.
	bare := ptrWaitReceiverBare(t, env, app, shot)
	save := func(scene string, c desktop.Capture) {
		t.Helper()
		if err := uitest.WriteCapture(env.Dir, scene, c); err != nil {
			t.Fatalf("write capture %s: %v", scene, err)
		}
	}
	save("ptr-bare", bare)

	// The approval capsule: the restore after the bare capture must first map it again.
	// Once two identical frames carry both real button fills, the layer assertion is not a race.
	hud, allowBox, denyBox := ptrWaitApproval(t, env, "initial approval capsule", shot)
	save("ptr-hud", hud)
	ptrRequireHUDLayer(t, env.Focus)

	recvBox, recvN := ptrBox(bare.Image, ptrReceiverFill, bare.Image.Bounds())
	if recvN < ptrMinFill {
		t.Fatalf("receiving button shows only %d exact fill pixels (box %v) in the bare frame", recvN, recvBox)
	}
	proof := ptrProveOverlap(t, hud, bare, recvBox, allowBox, denyBox, "initial approval capsule")
	controlPt := desktop.Point{
		X: out.Logical.X + out.Logical.W/2,
		Y: out.Logical.Y + out.Logical.H - 80,
	}
	ptrRequireControl(t, hud, proof.capsule, controlPt, "initial approval capsule")
	t.Logf("HUD capsule %v; Allow %v center logical (%g, %g); Deny %v center logical (%g, %g); receiver box %v; control %v",
		proof.capsule, proof.allowBox, proof.allowPt.X, proof.allowPt.Y, proof.denyBox, proof.denyPt.X, proof.denyPt.Y, recvBox, controlPt)

	reg, err := tools.New(tools.Dependencies{Screen: screen, Input: in, Overlay: app.Overlay()})
	if err != nil {
		t.Fatalf("tools.New: %v", err)
	}
	res := ptrTool(t, reg, "screenshot", map[string]any{"output": env.Focus})
	shotW, shotH := ptrShotSize(t, res)
	if shotW <= 0 || shotH <= 0 {
		t.Fatalf("screenshot returned unusable size %dx%d", shotW, shotH)
	}

	// The registry screenshot hid the HUD. Before trusting its coordinate map, wait for
	// the restored capsule and prove again that the target below it is exactly the receiver.
	restored, restoredAllow, restoredDeny := ptrWaitApproval(t, env, "approval capsule after the tools screenshot restore", shot)
	proof = ptrProveOverlap(t, restored, bare, recvBox, restoredAllow, restoredDeny, "after the tools screenshot restore")
	ptrRequireControl(t, restored, proof.capsule, controlPt, "after the tools screenshot restore")

	// Unobstructed control: the same receiving button, reached by the real tools click.
	cx, cy, err := ptrImagePixel(controlPt, out, shotW, shotH)
	if err != nil {
		t.Fatal(err)
	}
	ptrTool(t, reg, "click", map[string]any{"x": cx, "y": cy, "output": env.Focus})
	ptrWait(t, "unobstructed control click reached the receiving button", 5*time.Second, func() bool {
		return recv.clicks.Load() >= 1
	})
	if n := recv.clicks.Load(); n != 1 {
		t.Fatalf("after the unobstructed control click the receiving button got %d clicks, want 1; HUD answers %v",
			n, ctl.answerLog())
	}
	if ans := ctl.answerLog(); len(ans) != 0 {
		t.Fatalf("the unobstructed control click reached the HUD: %v", ans)
	}

	// Obstructed click: prove the live capsule and the receiver's exact overlap in the frame
	// immediately before the tools click, then aim at the Allow button's center in that frame.
	beforeCovered, coveredAllow, coveredDeny := ptrWaitApproval(t, env, "approval capsule immediately before the covered click", shot)
	save("ptr-before-covered", beforeCovered)
	proof = ptrProveOverlap(t, beforeCovered, bare, recvBox, coveredAllow, coveredDeny, "immediately before the covered click")
	ax, ay, err := ptrImagePixel(proof.allowPt, out, shotW, shotH)
	if err != nil {
		t.Fatal(err)
	}
	ptrTool(t, reg, "click", map[string]any{"x": ax, "y": ay, "output": env.Focus})
	_ = ptrUntil(3*time.Second, func() bool { return recv.clicks.Load() >= 2 })
	time.Sleep(250 * time.Millisecond)
	gotClicks, ans := recv.clicks.Load(), ctl.answerLog()
	if gotClicks != 2 || len(ans) != 0 {
		t.Fatalf("click under the HUD at logical (%g, %g) (Allow pixel %v inside capsule %v, receiver box %v): "+
			"receiving button clicks = %d (want 2: one control plus this), HUD answers = %v (want none)",
			proof.allowPt.X, proof.allowPt.Y, proof.allowPx, proof.capsule, recvBox, gotClicks, ans)
	}

	// After PassThrough releases, ordinary pointer input on the HUD answers Deny, then a
	// new question's Allow, and neither reaches the receiving button below.
	ptrRaw(t, in, "click Deny", func(ctx context.Context) error {
		return in.Click(ctx, proof.denyPt, desktop.ButtonLeft, 1)
	})
	ptrWait(t, "Deny answered the HUD approval", 5*time.Second, func() bool {
		return len(ctl.answerLog()) >= 1
	})
	if ans := ctl.answerLog(); len(ans) != 1 || ans[0] != (ptrAnswer{ID: "ptr-ap-1", Allow: false}) {
		t.Fatalf("after clicking Deny the HUD answers are %v, want [{ptr-ap-1 false}]", ans)
	}
	if n := recv.clicks.Load(); n != 2 {
		t.Fatalf("the Deny click reached the receiving button under the HUD: clicks = %d, want 2", n)
	}

	ctl.Publish(core.Event{
		Kind: core.EvApprovalResolved, Conversation: "ptr-1", Turn: 1,
		Approval: &core.Approval{ID: "ptr-ap-1", Outcome: core.ApprovalDenied},
	})
	if !ptrUntil(ptrBudget, func() bool {
		c, err := shot()
		if err != nil {
			return false
		}
		_, _, an, dn := ptrHUDBoxes(c)
		return an == 0 && dn == 0
	}) {
		t.Fatal("the resolved approval did not clear from the HUD")
	}

	ptrRaw(t, in, "park the pointer again", func(ctx context.Context) error { return in.Move(ctx, park) })
	pending2 := &core.Approval{
		ID: "ptr-ap-2", StepID: "ptr-step-2",
		Title: "Send this message?", Detail: "to Alex: running late",
		Risk: "Sends a message", Expires: time.Now().Add(10 * time.Minute),
	}
	ctl.Publish(core.Event{
		Kind: core.EvApprovalRequested, Conversation: "ptr-1", Turn: 1, Approval: pending2,
	})
	hud2, allow2, _ := ptrWaitApproval(t, env, "second approval capsule", shot)
	save("ptr-hud-allow", hud2)
	allow2Px := image.Pt((allow2.Min.X+allow2.Max.X)/2, (allow2.Min.Y+allow2.Max.Y)/2)
	allow2Pt := hud2.ToLogical(float64(allow2Px.X), float64(allow2Px.Y))

	ptrRaw(t, in, "click Allow", func(ctx context.Context) error {
		return in.Click(ctx, allow2Pt, desktop.ButtonLeft, 1)
	})
	ptrWait(t, "Allow answered the HUD approval", 5*time.Second, func() bool {
		return len(ctl.answerLog()) >= 2
	})
	if ans := ctl.answerLog(); len(ans) != 2 || ans[1] != (ptrAnswer{ID: "ptr-ap-2", Allow: true}) {
		t.Fatalf("after clicking Allow the HUD answers are %v, want a second answer {ptr-ap-2 true}", ans)
	}
	if n := recv.clicks.Load(); n != 2 {
		t.Fatalf("the Allow click reached the receiving button under the HUD: clicks = %d, want 2", n)
	}

	destroyRecv()
	if err := stop(); err != nil {
		t.Fatalf("App.Run returned error on shutdown: %v", err)
	}
	if n := ctl.unsubscribed.Load(); n != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", n)
	}
}

// ---- helpers --------------------------------------------------------------------------------

// ptrOnGTK runs fn on the GTK loop of App.Run and waits for it, bounded.
func ptrOnGTK(what string, fn func() error) error {
	done := make(chan error, 1)
	glib.IdleAdd(func() { done <- fn() })
	select {
	case err := <-done:
		return err
	case <-time.After(8 * time.Second):
		return fmt.Errorf("%s: the GTK loop did not run it within %v", what, 8*time.Second)
	}
}

// ptrWaitReceiverBare waits inside HideForCapture until the receiving window has tiled and
// painted the same full button twice, then returns that bare frame. The wait happens inside
// the capture barrier so the first usable frame is guaranteed free of every fazai surface.
func ptrWaitReceiverBare(t *testing.T, env uitest.OutputEnv, app *App, shot func() (desktop.Capture, error)) desktop.Capture {
	t.Helper()
	var bare, last desktop.Capture
	var lastBox image.Rectangle
	var lastN int
	ctx, cancel := context.WithTimeout(t.Context(), ptrBudget+2*time.Second)
	defer cancel()
	err := app.Overlay().HideForCapture(ctx, func() error {
		deadline := time.Now().Add(ptrBudget)
		var prev desktop.Capture
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			c, err := shot()
			if err != nil {
				return fmt.Errorf("capture the receiving window while hidden: %w", err)
			}
			last = c
			box, n := ptrBox(c.Image, ptrReceiverFill, c.Image.Bounds())
			lastBox, lastN = box, n
			if n >= ptrMinFill {
				if prev.Image != nil && prev.Image.Bounds() == c.Image.Bounds() {
					diff, err := uitest.DiffPixels(prev.Image, c.Image, c.Image.Bounds(), 0)
					if err != nil {
						return fmt.Errorf("compare receiving-window frames: %w", err)
					}
					if diff == 0 {
						bare = c
						return nil
					}
				}
				prev = c
			} else {
				prev = desktop.Capture{}
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("receiving window did not paint a stable filled button within %v (last exact fill %d px, box %v)",
					ptrBudget, lastN, lastBox)
			}
			time.Sleep(ptrPoll)
		}
	})
	if err != nil {
		if last.Image != nil {
			if werr := uitest.WriteCapture(env.Dir, "ptr-stuck-receiver", last); werr != nil {
				t.Logf("saving stuck receiver frame: %v", werr)
			}
		}
		t.Fatalf("bare capture via HideForCapture: %v", err)
	}
	if bare.Image == nil {
		t.Fatal("bare capture via HideForCapture ended without a frame")
	}
	return bare
}

// ptrOverlap is the exact HUD/receiver geometry used by one tools click.
type ptrOverlap struct {
	capsule  image.Rectangle
	allowBox image.Rectangle
	denyBox  image.Rectangle
	allowPx  image.Point
	denyPx   image.Point
	allowPt  desktop.Point
	denyPt   desktop.Point
}

// ptrProveOverlap proves in one presented frame that both answer buttons are inside the HUD
// capsule and in the bare frame that their centers are exactly the receiving button. The
// caller uses the returned geometry for input, so the proof and the click cannot drift apart.
func ptrProveOverlap(t *testing.T, frame, bare desktop.Capture, recvBox, allowBox, denyBox image.Rectangle, what string) ptrOverlap {
	t.Helper()
	if allowBox.Empty() || denyBox.Empty() {
		t.Fatalf("%s: empty answer-button fill boxes Allow %v Deny %v", what, allowBox, denyBox)
	}
	capsule, err := niriCapsule(frame.Image, bare.Image)
	if err != nil {
		t.Fatalf("%s: locating the HUD capsule: %v", what, err)
	}
	if !allowBox.In(capsule) || !denyBox.In(capsule) {
		t.Fatalf("%s: Allow %v and Deny %v are not inside the HUD capsule %v", what, allowBox, denyBox, capsule)
	}
	if denyBox.Max.X >= allowBox.Min.X {
		t.Fatalf("%s: Deny fill %v is not left of Allow fill %v in the answer row", what, denyBox, allowBox)
	}
	if !capsule.Overlaps(recvBox) {
		t.Fatalf("%s: HUD capsule %v does not overlap the receiving button %v", what, capsule, recvBox)
	}
	p := ptrOverlap{
		capsule:  capsule,
		allowBox: allowBox,
		denyBox:  denyBox,
		allowPx:  image.Pt((allowBox.Min.X+allowBox.Max.X)/2, (allowBox.Min.Y+allowBox.Max.Y)/2),
		denyPx:   image.Pt((denyBox.Min.X+denyBox.Max.X)/2, (denyBox.Min.Y+denyBox.Max.Y)/2),
	}
	for _, btn := range []struct {
		name string
		px   image.Point
	}{{"Allow", p.allowPx}, {"Deny", p.denyPx}} {
		if !btn.px.In(bare.Image.Bounds()) {
			t.Fatalf("%s: %s center %v is outside the bare frame %v (capsule %v, receiver box %v)",
				what, btn.name, btn.px, bare.Image.Bounds(), capsule, recvBox)
		}
		if got := bare.Image.RGBAAt(btn.px.X, btn.px.Y); got != ptrReceiverFill {
			t.Fatalf("%s: %s center %v is not exactly over the receiving button: bare pixel %v, want fill %v (capsule %v, receiver box %v)",
				what, btn.name, btn.px, got, ptrReceiverFill, capsule, recvBox)
		}
	}
	p.allowPt = frame.ToLogical(float64(p.allowPx.X), float64(p.allowPx.Y))
	p.denyPt = frame.ToLogical(float64(p.denyPx.X), float64(p.denyPx.Y))
	return p
}

// ptrRequireControl proves the unobstructed control point is outside the capsule and on the
// receiving button in the same presented frame that precedes the control click.
func ptrRequireControl(t *testing.T, frame desktop.Capture, capsule image.Rectangle, controlPt desktop.Point, what string) {
	t.Helper()
	px, err := uitest.CapturePixel(frame, controlPt)
	if err != nil {
		t.Fatalf("%s: control point: %v", what, err)
	}
	if px.In(capsule) {
		t.Fatalf("%s: control point %v (pixel %v) is covered by the HUD capsule %v", what, controlPt, px, capsule)
	}
	if got := frame.Image.RGBAAt(px.X, px.Y); got != ptrReceiverFill {
		t.Fatalf("%s: control point %v (pixel %v) is not the receiving button: pixel %v, want fill %v outside capsule %v",
			what, controlPt, px, got, ptrReceiverFill, capsule)
	}
}

// ptrRaw sends one ordinary virtual-pointer action on the private session only.
func ptrRaw(t *testing.T, in *wayland.Input, what string, fn func(context.Context) error) {
	t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		t.Fatalf("refusing raw input (%s): %v", what, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if err := fn(ctx); err != nil {
		if errors.Is(err, wayland.ErrInputUnavailable) {
			t.Fatalf("%s: the compositor offers no virtual pointer: %v", what, err)
		}
		t.Fatalf("%s: %v", what, err)
	}
}

// ptrTool prepares and runs one real tools-registry call.
func ptrTool(t *testing.T, reg *tools.Registry, name string, args map[string]any) mcp.CallResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal %s args: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	p, err := reg.Prepare(ctx, name, raw)
	if err != nil {
		t.Fatalf("prepare %s: %v", name, err)
	}
	res, err := p.Run(ctx)
	if err != nil {
		t.Fatalf("run %s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("run %s returned an error result: %+v", name, res)
	}
	return res
}

// ptrShotSize decodes the screenshot tool's PNG header to get the pixel grid for input.
func ptrShotSize(t *testing.T, res mcp.CallResult) (int, int) {
	t.Helper()
	for _, c := range res.Content {
		if c.Type != "image" || c.MimeType != "image/png" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(c.Data)
		if err != nil {
			t.Fatalf("screenshot image base64: %v", err)
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("screenshot image header: %v", err)
		}
		return cfg.Width, cfg.Height
	}
	t.Fatal("screenshot result carries no PNG image")
	return 0, 0
}

// ptrImagePixel maps a desktop logical point to a pixel in a shotW×shotH screenshot of out,
// the inverse of the registry's shot.toLogical mapping.
func ptrImagePixel(p desktop.Point, out desktop.Output, w, h int) (float64, float64, error) {
	x := (p.X - out.Logical.X) * float64(w) / out.Logical.W
	y := (p.Y - out.Logical.Y) * float64(h) / out.Logical.H
	if !(x >= 0 && x < float64(w) && y >= 0 && y < float64(h)) {
		return 0, 0, fmt.Errorf("%v is outside the %dx%d screenshot of %s", p, w, h, out.Name)
	}
	return x, y, nil
}

// ptrBox returns the bounding box and count of exact fill pixels within a rectangle.
func ptrBox(img *image.RGBA, c color.RGBA, within image.Rectangle) (image.Rectangle, int) {
	r := within.Intersect(img.Bounds())
	var box image.Rectangle
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if img.RGBAAt(x, y) == c {
				n++
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return box, n
}

// ptrFillPart is one connected island of an exact fill colour.
type ptrFillPart struct {
	box    image.Rectangle
	pixels int
}

// ptrFillParts finds the 4-connected islands of c within r. Text holes do not split a real
// button fill, while stray pixels of the same colour stay separate instead of widening its box.
func ptrFillParts(img *image.RGBA, c color.RGBA, within image.Rectangle) []ptrFillPart {
	r := within.Intersect(img.Bounds())
	if r.Empty() {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	seen := make([]bool, w*h)
	index := func(p image.Point) int { return (p.Y-b.Min.Y)*w + p.X - b.Min.X }
	var parts []ptrFillPart
	var stack []image.Point
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if img.RGBAAt(x, y) != c {
				continue
			}
			start := image.Pt(x, y)
			si := index(start)
			if seen[si] {
				continue
			}
			seen[si] = true
			part := ptrFillPart{box: image.Rect(x, y, x+1, y+1)}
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
					if !n.In(r) || img.RGBAAt(n.X, n.Y) != c {
						continue
					}
					ni := index(n)
					if seen[ni] {
						continue
					}
					seen[ni] = true
					stack = append(stack, n)
				}
			}
			parts = append(parts, part)
		}
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].pixels > parts[j].pixels })
	return parts
}

// ptrButtonParts keeps only wide, button-high fill islands: label ink, shadows, focus rings
// and the square close button cannot masquerade as an answer button.
func ptrButtonParts(c desktop.Capture, fill color.RGBA) []ptrFillPart {
	if c.Image == nil {
		return nil
	}
	scale := c.Output.Scale
	minW := int(math.Ceil(1.5 * style.CloseTarget * scale))
	minH := int(math.Ceil(0.7 * style.CloseTarget * scale))
	var out []ptrFillPart
	for _, part := range ptrFillParts(c.Image, fill, c.Image.Bounds()) {
		if part.pixels >= ptrMinFill && part.box.Dx() >= minW && part.box.Dy() >= minH {
			out = append(out, part)
		}
	}
	return out
}

// ptrHUDParts finds the shaped connected fills of the primary Allow and secondary Deny buttons.
func ptrHUDParts(c desktop.Capture) (allow, deny []ptrFillPart) {
	allow = ptrButtonParts(c, niriRGBA(style.HUDPrimaryFill))
	deny = ptrButtonParts(c, niriRGBA(style.HUDButton))
	return allow, deny
}

// ptrHUDBoxes finds the Allow and Deny button fills in a full-size frame.
func ptrHUDBoxes(c desktop.Capture) (image.Rectangle, image.Rectangle, int, int) {
	allowParts, denyParts := ptrHUDParts(c)
	var allow, deny image.Rectangle
	an, dn := 0, 0
	if len(allowParts) == 1 {
		allow, an = allowParts[0].box, allowParts[0].pixels
	}
	if len(denyParts) == 1 {
		deny, dn = denyParts[0].box, denyParts[0].pixels
	}
	return allow, deny, an, dn
}

// ptrPartSummary renders the largest shaped candidates for a failing wait.
func ptrPartSummary(parts []ptrFillPart) string {
	if len(parts) == 0 {
		return "no shaped component"
	}
	n := min(3, len(parts))
	s := ""
	for i := 0; i < n; i++ {
		if i > 0 {
			s += "; "
		}
		s += fmt.Sprintf("%d px in %v", parts[i].pixels, parts[i].box)
	}
	if len(parts) > n {
		s += fmt.Sprintf("; … %d more", len(parts)-n)
	}
	return s
}

// ptrWaitApproval waits for the HUD approval capsule to settle with both buttons visible,
// then returns its frame and button boxes.
func ptrWaitApproval(t *testing.T, env uitest.OutputEnv, what string, shot func() (desktop.Capture, error)) (desktop.Capture, image.Rectangle, image.Rectangle) {
	t.Helper()
	deadline := time.Now().Add(ptrBudget)
	var prev desktop.Capture
	var last desktop.Capture
	lastAllow, lastDeny, lastAn, lastDn := image.Rectangle{}, image.Rectangle{}, 0, 0
	for {
		c, err := shot()
		if err != nil {
			t.Fatalf("%s: capture: %v", what, err)
		}
		last = c
		allow, deny, an, dn := ptrHUDBoxes(c)
		lastAllow, lastDeny, lastAn, lastDn = allow, deny, an, dn
		if an >= ptrMinFill && dn >= ptrMinFill && !allow.Empty() && !deny.Empty() {
			if prev.Image != nil && prev.Image.Bounds() == c.Image.Bounds() {
				n, err := uitest.DiffPixels(prev.Image, c.Image, c.Image.Bounds(), 0)
				if err != nil {
					t.Fatalf("%s: compare settled frames: %v", what, err)
				}
				if n == 0 {
					return c, allow, deny
				}
			}
			prev = c
		} else {
			prev = desktop.Capture{}
		}
		if time.Now().After(deadline) {
			allowDiag, denyDiag := "no frame", "no frame"
			if last.Image != nil {
				if err := uitest.WriteCapture(env.Dir, "ptr-stuck", last); err != nil {
					t.Logf("saving stuck frame: %v", err)
				}
				allowParts, denyParts := ptrHUDParts(last)
				allowDiag, denyDiag = ptrPartSummary(allowParts), ptrPartSummary(denyParts)
			}
			t.Fatalf("%s did not settle with Allow and Deny within %v (Allow %v %d px [%s], Deny %v %d px [%s])",
				what, ptrBudget, lastAllow, lastAn, allowDiag, lastDeny, lastDn, denyDiag)
		}
		time.Sleep(ptrPoll)
	}
}

// ptrWait fails the test unless cond becomes true within d.
func ptrWait(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	if !ptrUntil(d, cond) {
		t.Fatalf("%s: not within %v", what, d)
	}
}

// ptrUntil polls cond until it is true or d elapses.
func ptrUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ptrRequireHUDLayer asks the private niri that exactly one HUD layer surface is mapped on
// the overlay layer of output.
func ptrRequireHUDLayer(t *testing.T, output string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "niri", "msg", "--json", "layers").Output()
	if err != nil {
		t.Fatalf("niri msg layers: %v", err)
	}
	var layers []struct {
		Namespace string `json:"namespace"`
		Output    string `json:"output"`
		Layer     string `json:"layer"`
	}
	if err := json.Unmarshal(out, &layers); err != nil {
		t.Fatalf("niri msg layers: %v in %s", err, out)
	}
	n := 0
	for _, l := range layers {
		if l.Namespace != "fazai-hud" {
			continue
		}
		n++
		if l.Layer != "Overlay" || l.Output != output {
			t.Errorf("fazai-hud is on layer %s of %s, want Overlay on %s (all: %s)", l.Layer, l.Output, output, out)
		}
	}
	if n != 1 {
		t.Fatalf("%d fazai-hud layer surfaces, want 1 (all: %s)", n, out)
	}
}
