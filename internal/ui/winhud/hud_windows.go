//go:build windows

package winhud

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

const (
	wmCall    = wmApp + 1 // run the queued calls on the UI thread
	timerTick = 1         // the model's next deadline
	timerAnim = 2         // pulse animation frames
	frameMs   = 16
)

// UI is the Windows face of the daemon: the HUD capsule and the overlay. Run owns one locked OS
// thread with a message loop; every window and the hudmodel.Model live on it, and other
// goroutines reach it through call, as the GTK UI does through glib.IdleAdd.
type UI struct {
	mu    sync.Mutex
	queue []func()

	thread  atomic.Uint32  // the UI thread's id while Run is active
	hud     atomic.Uintptr // capsule window
	running atomic.Bool
	// excluded is true when every fazai window is left out of screen captures by the window
	// manager, so HideForCapture has nothing to hide.
	excluded atomic.Bool

	// UI-thread state.
	model    *hudmodel.Model
	ctl      core.Controller
	edge     string
	text     *textRenderer
	scene    scene
	scale    float64
	monitor  winRect
	shown    bool
	hover    action
	tracking bool
	hidden   int // HideForCapture nesting
	ov       overlayState
}

// New returns the Windows UI. Nothing is created until Run.
func New() *UI { return &UI{} }

// Overlay returns the drawing surface the core uses (pulses, annotations, HideForCapture).
func (u *UI) Overlay() core.Overlay { return (*overlayAPI)(u) }

// Show is how `fazai ctl show` asks for a surface. Windows has the HUD only; the main window
// (settings, history) is part of the GTK UI.
func (u *UI) Show(what string) {
	if what != "hud" {
		slog.Info("winhud: only the HUD exists on Windows; settings live in settings.json", "asked", what)
	}
}

// the single UI whose windows the shared window procedure serves. NewCallback slots are a
// process-wide, never-freed resource, so the procedure is created once.
var (
	active    atomic.Pointer[UI]
	classOnce sync.Once
	classErr  error
	className = windows.StringToUTF16Ptr("fazai-hud")
)

func registerClass() error {
	classOnce.Do(func() {
		inst, _, _ := procGetModuleHandleW.Call(0)
		cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		wc := wndClassEx{
			size:      uint32(unsafe.Sizeof(wndClassEx{})),
			wndProc:   windows.NewCallback(wndProc),
			instance:  inst,
			cursor:    cursor,
			className: className,
		}
		if r, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			classErr = fmt.Errorf("winhud: register window class: %w", err)
		}
	})
	return classErr
}

func createLayered(exStyle uintptr) (uintptr, error) {
	inst, _, _ := procGetModuleHandleW.Call(0)
	h, _, err := procCreateWindowExW.Call(exStyle|wsExLayered|wsExTopmost|wsExNoActivate|wsExToolWindow,
		uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(className)), wsPopup,
		0, 0, 1, 1, 0, 0, inst, 0)
	if h == 0 {
		return 0, fmt.Errorf("winhud: create window: %w", err)
	}
	return h, nil
}

// Run creates the windows, follows the controller's events and pumps messages until ctx ends.
func (u *UI) Run(ctx context.Context, ctl core.Controller) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !active.CompareAndSwap(nil, u) {
		return errors.New("winhud: another HUD is already running in this process")
	}
	defer active.Store(nil)
	if err := registerClass(); err != nil {
		return err
	}
	hud, err := createLayered(0)
	if err != nil {
		return err
	}
	ann, err := createLayered(wsExTransparent)
	if err != nil {
		procDestroyWindow.Call(hud)
		return err
	}
	u.ov = overlayState{ann: ann, pulses: map[uintptr]*pulse{}, anns: map[string]annotation{}}
	u.excluded.Store(excludeFromCapture(hud) && excludeFromCapture(ann))
	if !u.excluded.Load() {
		slog.Info("winhud: this Windows can't exclude windows from capture; the HUD hides for screenshots")
	}
	u.ctl = ctl
	u.model = hudmodel.New(ctl.Status(), ctl, time.Now)
	u.hud.Store(hud)
	u.thread.Store(windows.GetCurrentThreadId())
	u.running.Store(true)
	defer func() {
		u.running.Store(false)
		u.hud.Store(0)
		u.ov.destroy()
		procDestroyWindow.Call(hud)
		if u.text != nil {
			u.text.free()
			u.text = nil
		}
		u.drain() // release HideForCapture and other waiters
	}()

	events, stop := ctl.Subscribe()
	defer stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				u.call(func() { procPostQuitMessage.Call(0) })
				return
			case ev, ok := <-events:
				if !ok {
					u.call(func() { procPostQuitMessage.Call(0) })
					return
				}
				u.call(func() { u.apply(ev) })
			}
		}
	}()
	u.render()

	var m msg
	for {
		r, _, err := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		switch int32(r) {
		case 0:
			return nil
		case -1:
			return fmt.Errorf("winhud: message loop: %w", err)
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// call queues fn for the UI thread. It reports false when no UI thread is running; fn is dropped.
func (u *UI) call(fn func()) bool {
	hud := u.hud.Load()
	if hud == 0 || !u.running.Load() {
		return false
	}
	u.mu.Lock()
	u.queue = append(u.queue, fn)
	u.mu.Unlock()
	procPostMessageW.Call(hud, wmCall, 0, 0)
	return true
}

// drain runs whatever is queued (on the UI thread, or at shutdown to release waiters).
func (u *UI) drain() {
	u.mu.Lock()
	q := u.queue
	u.queue = nil
	u.mu.Unlock()
	for _, fn := range q {
		fn()
	}
}

func (u *UI) apply(ev core.Event) {
	u.model.Apply(ev)
	if ev.Kind == core.EvState && !ev.State.Busy() {
		// A finished or failed turn takes its drawings with it, as on Linux.
		u.ov.clearAnnotations("")
		u.redrawAnnotations()
	}
	u.render()
}

func wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	u := active.Load()
	if u == nil {
		r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
		return r
	}
	switch uint32(message) {
	case wmCall:
		u.drain()
		return 0
	case wmTimer:
		switch wParam {
		case timerTick:
			procKillTimer.Call(hwnd, timerTick)
			u.model.Tick()
			u.render()
		case timerAnim:
			if u.ov.animate != nil {
				u.ov.animate()
			}
		}
		return 0
	case wmMouseActivate:
		return maNoActivate // clicks on the capsule never take focus from the user's window
	case wmNCHitTest:
		if hwnd != u.hud.Load() {
			return htTransparent
		}
	case wmMouseMove:
		if hwnd == u.hud.Load() {
			u.mouseMove(lParam)
			return 0
		}
	case wmMouseLeave:
		u.tracking = false
		u.setHover(actNone, false)
		return 0
	case wmLButtonUp:
		if hwnd == u.hud.Load() {
			u.click(lParam)
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
	return r
}

func (u *UI) logical(lParam uintptr) (int, int) {
	x, y := int(int16(lParam&0xffff)), int(int16(lParam>>16&0xffff))
	return int(float64(x) / u.scale), int(float64(y) / u.scale)
}

func (u *UI) mouseMove(lParam uintptr) {
	if !u.tracking {
		tme := trackMouseEvent{size: uint32(unsafe.Sizeof(trackMouseEvent{})), flags: tmeLeave, hwnd: u.hud.Load()}
		procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
		u.tracking = true
	}
	x, y := u.logical(lParam)
	b, _ := u.scene.hit(x, y)
	u.setHover(b.act, true)
}

func (u *UI) setHover(a action, inside bool) {
	u.model.Hover(inside)
	if a != u.hover {
		u.hover = a
		u.render()
	}
}

func (u *UI) click(lParam uintptr) {
	x, y := u.logical(lParam)
	b, ok := u.scene.hit(x, y)
	if !ok {
		return
	}
	v := u.model.View()
	switch b.act {
	case actAllow:
		u.model.Answer(v.Approval.ID, true)
	case actDeny:
		u.model.Answer(v.Approval.ID, false)
	case actStop:
		u.model.Stop()
	case actResume:
		u.model.Resume()
	case actClose:
		u.model.Close()
	}
	u.render()
}

// render draws the model's current view, or hides the capsule, and arms the next deadline.
func (u *UI) render() {
	hud := u.hud.Load()
	v := u.model.View()
	if v.HasDeadline {
		ms := max(1, int(time.Until(v.NextDeadline).Milliseconds())+1)
		procSetTimer.Call(hud, timerTick, uintptr(ms), 0)
	}
	if !v.Visible || u.hidden > 0 {
		u.hide()
		if !v.Visible {
			u.scene = scene{}
		}
		return
	}
	if !u.shown {
		// A capsule that appears goes to the monitor the user is working on and stays there
		// until it hides, so it never jumps while visible.
		u.monitor, u.scale = focusedMonitor()
		u.edge = u.ctl.Settings().HUDEdge
	}
	if u.text == nil || u.text.scale != u.scale {
		if u.text != nil {
			u.text.free()
		}
		t, err := newTextRenderer(u.scale)
		if err != nil {
			slog.Warn("winhud: fonts unavailable; the HUD stays hidden", "err", err)
			u.text = nil
			return
		}
		u.text = t
	}
	monW := int(float64(u.monitor.Right-u.monitor.Left) / u.scale)
	s := compose(v, u.text.measure, monW)
	if !s.visible {
		u.hide()
		u.scene = scene{}
		return
	}
	u.scene = s
	c := u.paint(s)
	x := int(u.monitor.Left) + (int(u.monitor.Right-u.monitor.Left)-c.w)/2
	y := int(u.monitor.Top) + int(math.Round(edgeMargin*u.scale))
	if u.edge == "bottom" {
		y = int(u.monitor.Bottom) - c.h - int(math.Round(24*u.scale))
	}
	if err := present(hud, c, x, y); err != nil {
		slog.Warn("winhud: drawing the HUD failed", "err", err)
		return
	}
	if !u.shown {
		procShowWindow.Call(hud, swShowNoActivate)
		u.shown = true
	}
	// Stay above windows that went topmost after us (and above the overlay canvas).
	procSetWindowPos.Call(hud, hwndTopmost, 0, 0, 0, 0, swpNoActivate|swpNoMove|swpNoSize)
}

func (u *UI) hide() {
	if u.shown {
		procShowWindow.Call(u.hud.Load(), swHide)
		u.shown = false
	}
}

// paint rasterizes a scene at the monitor's scale.
func (u *UI) paint(s scene) *canvas {
	k := u.scale
	px := func(v int) float64 { return float64(v) * k }
	c := newCanvas(int(math.Ceil(px(s.w))), int(math.Ceil(px(s.h))))
	w, h := float64(c.w), float64(c.h)
	c.fillRoundRect(0, 0, w, h, px(capsuleR), colPlate, 0.97)
	c.strokeRoundRect(0.5, 0.5, w-1, h-1, px(capsuleR), 1, colHairline, 1)
	if s.dot.W > 0 {
		c.fillEllipse(px(s.dot.X), px(s.dot.Y), px(s.dot.W), px(s.dot.H), s.accent, 1)
	}
	for _, b := range s.buttons {
		fill, label := colButton, colLabel
		if b.act == u.hover {
			fill = colHover
		}
		if b.primary {
			fill, label = b.accent, colPlate
		}
		c.fillRoundRect(px(b.r.X), px(b.r.Y), px(b.r.W), px(b.r.H), px(buttonR), fill, 1)
		if b.primary && b.act == u.hover {
			c.fillRoundRect(px(b.r.X), px(b.r.Y), px(b.r.W), px(b.r.H), px(buttonR), rgb{255, 255, 255}, 0.12)
		}
		bw, _ := u.text.extent(b.label, fontTitle)
		u.text.draw(c, b.label, fontTitle, label, int(px(b.r.X))+(int(px(b.r.W))-bw)/2, int(px(b.r.Y)), int(px(b.r.H)))
	}
	for _, t := range s.texts {
		u.text.draw(c, t.s, t.font, t.color, int(px(t.x)), int(px(t.y)), int(px(t.h)))
	}
	return c
}
