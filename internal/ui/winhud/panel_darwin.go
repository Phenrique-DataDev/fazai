package winhud

import (
	"errors"
	"fmt"
	"math"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

var errPanelTakesClicks = errors.New("winhud: a HUD panel still takes clicks")

// macPanel is one HUD surface over a borderless panel, on the main thread.
type macPanel struct {
	p      panelOps
	plat   *macPlatform
	role   surfaceRole
	number int
	per    float64 // pixels a point where it was last presented
	in     pointerSink

	through bool // the mouse is ignored for a guard
	keys    [pageKeys]hotKeyOps
}

var _ surfaceOps = (*macPanel)(nil)

func newMacPanel(plat *macPlatform, role surfaceRole, in pointerSink) (*macPanel, error) {
	if role == roleWindow {
		return nil, errors.New("winhud: a window with controls is not a HUD panel")
	}
	m := &macPanel{plat: plat, role: role, per: 1, in: in}
	var pointer func(cocoa.Pointer)
	if role == roleInteractive {
		pointer = m.pointer
	}
	p, err := plat.host.newPanel(pointer)
	if err != nil {
		return nil, fmt.Errorf("winhud: %w", err)
	}
	m.p = p
	return m, nil
}

func (m *macPanel) handle() uintptr { return uintptr(max(m.number, 0)) }

// setVisible orders the panel in or out and checks AppKit did; the guards then ask the window
// server itself.
func (m *macPanel) setVisible(on bool) error {
	visible, number, err := m.p.Show(on)
	if number > 0 {
		m.number = number
	}
	if !on {
		// Whatever comes of it: from here a guard has to find it gone.
		m.plat.shown.meant(m.number, false, true)
	}
	if err == nil && visible != on {
		err = fmt.Errorf("winhud: HUD panel visibility did not change to %t", on)
	}
	if err == nil && on && number <= 0 {
		err = errors.New("winhud: a HUD panel on screen has no number to follow it by")
	}
	if err != nil {
		return err
	}
	if on {
		m.plat.shown.meant(m.number, true, true)
	}
	return nil
}

// setPassThrough has the panel ignore the mouse for a guard. The guard calls it a second time
// after the window server had time to follow, and then the server is asked where a click would
// land; a panel still in its way is reported, and the guard hides it instead.
func (m *macPanel) setPassThrough(on bool) error {
	if m.role == rolePassive {
		on = true
	}
	before := m.through
	got, err := m.p.IgnoreMouse(on)
	if err != nil {
		return err
	}
	if got != on {
		return fmt.Errorf("winhud: HUD pass-through did not change to %t", on)
	}
	m.through = on
	if !on || !before {
		return nil
	}
	hit, err := m.p.Hit()
	if err != nil {
		return err
	}
	if hit {
		return errPanelTakesClicks
	}
	return nil
}

// present shows c with its top-left at device (x, y).
func (m *macPanel) present(c *canvas, x, y int) error {
	at, err := m.plat.layout.points(x, y, c.w, c.h)
	if err != nil {
		return err
	}
	if err := m.p.Present(c.pix, c.w, c.h, at); err != nil {
		return fmt.Errorf("winhud: %w", err)
	}
	m.per = float64(c.w) / at.W
	return nil
}

func (m *macPanel) destroy() error {
	var errs []error
	for k := range pageKeys {
		errs = append(errs, m.unregisterPageKey(k))
	}
	m.p.Close()
	m.plat.shown.meant(m.number, false, true)
	m.in = nil
	return errors.Join(errs...)
}

// pointer takes the panel's mouse input. fazai's own never counts, whatever its timing. Like a
// window procedure it only records; the pass signalled for acts on it.
func (m *macPanel) pointer(ev cocoa.Pointer) {
	if m.in == nil || (ev.Own && ev.Kind != cocoa.PointerLeave) {
		return
	}
	defer m.plat.host.signal()
	x, y, at := int(math.Floor(ev.X*m.per)), int(math.Floor(ev.Y*m.per)), uint32(ev.At)
	switch ev.Kind {
	case cocoa.PointerMove:
		m.in(pointerMove, x, y, at)
	case cocoa.PointerDown:
		m.in(pointerDown, x, y, at)
	case cocoa.PointerUp:
		m.in(pointerUp, x, y, at)
	case cocoa.PointerWheel:
		if !m.through {
			m.in(pointerWheel, int(math.Round(ev.Wheel*wheelNotch)), 0, at)
		}
	default:
		m.in(pointerLeave, 0, 0, at)
	}
}
