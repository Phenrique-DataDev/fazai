//go:build darwin && cgo

package cocoa

/*
#include "panel.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"
)

// Panel is one borderless window of the HUD. It never takes the keyboard, never activates fazai
// and is on every Space, over full-screen apps too.
type Panel struct {
	ref unsafe.Pointer
	id  uint64
}

var errPanelClosed = errors.New("cocoa: panel is closed")

// panels are the interactive ones by id, main-thread state.
var panels = map[uint64]func(Pointer){}

// NewPanel makes a hidden panel. With in it takes the mouse and reports it there, one level above
// the others; without, clicks go through it to whatever is under it.
func NewPanel(in func(Pointer)) (*Panel, error) {
	p := &Panel{id: lastID.Add(1)}
	if err := failure("make a panel", C.fz_ui_panel_new(flag(in != nil), C.uint64_t(p.id), &p.ref)); err != nil {
		return nil, err
	}
	if in != nil {
		panels[p.id] = in
	}
	return p, nil
}

// Present copies w×h premultiplied BGRA pixels into the panel, stretched over at, in desktop
// points: y down from the main display's top left corner.
func (p *Panel) Present(bgra []byte, w, h int, at Rect) error {
	if p.ref == nil {
		return errPanelClosed
	}
	if w <= 0 || h <= 0 || h > len(bgra)/4/w {
		return fmt.Errorf("cocoa: %d bytes for a %d×%d panel", len(bgra), w, h)
	}
	msg := C.fz_ui_panel_present(p.ref, (*C.uint8_t)(unsafe.Pointer(&bgra[0])), C.size_t(w), C.size_t(h),
		C.double(at.X), C.double(at.Y), C.double(at.W), C.double(at.H))
	runtime.KeepAlive(bgra)
	return failure("show a panel's pixels", msg)
}

// Show orders the panel in, or out, and reports whether AppKit now has it visible and the window
// server's number for it, 0 or less while it has none.
func (p *Panel) Show(on bool) (visible bool, number int, err error) {
	if p.ref == nil {
		return false, 0, errPanelClosed
	}
	var v, n C.int
	err = failure("order a panel", C.fz_ui_panel_show(p.ref, flag(on), &v, &n))
	return v != 0, int(n), err
}

// IgnoreMouse lets clicks through, or takes them, and reports what AppKit then has.
func (p *Panel) IgnoreMouse(on bool) (bool, error) {
	if p.ref == nil {
		return false, errPanelClosed
	}
	var got C.int
	err := failure("change a panel's mouse handling", C.fz_ui_panel_ignore(p.ref, flag(on), &got))
	return got != 0, err
}

// Hit reports whether a click at the panel's centre would land on it.
func (p *Panel) Hit() (bool, error) {
	if p.ref == nil {
		return false, errPanelClosed
	}
	var hit C.int
	err := failure("test a panel for clicks", C.fz_ui_panel_hit(p.ref, &hit))
	return hit != 0, err
}

// Close takes the panel off screen and frees it. Later calls do nothing.
func (p *Panel) Close() {
	if p.ref != nil {
		delete(panels, p.id)
		C.fz_ui_panel_free(p.ref)
		p.ref = nil
	}
}

// panelState is what AppKit holds of a panel.
type panelState struct {
	visible, key, main, ignores, everywhere, fullscreen, opaque, hides bool
	level                                                              int
	frame                                                              Rect // AppKit's, y up
}

func (p *Panel) state() panelState {
	var s C.fz_ui_panel_state
	C.fz_ui_panel_read(p.ref, &s)
	return panelState{
		visible: s.visible != 0, key: s.key != 0, main: s.main != 0, ignores: s.ignores != 0,
		everywhere: s.everywhere != 0, fullscreen: s.fullscreen != 0, opaque: s.opaque != 0, hides: s.hides != 0,
		level: int(s.level), frame: Rect{float64(s.x), float64(s.y), float64(s.w), float64(s.h)},
	}
}

//export fz_ui_go_pointer
func fz_ui_go_pointer(id C.uint64_t, kind C.int, x, y, wheel C.double, at C.uint64_t, own C.int) {
	if in := panels[uint64(id)]; in != nil {
		in(Pointer{Kind: PointerKind(kind), X: float64(x), Y: float64(y), Wheel: float64(wheel), At: uint64(at), Own: own != 0})
	}
}
