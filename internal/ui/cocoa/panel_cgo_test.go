//go:build darwin && cgo

package cocoa

import "testing"

// A panel's settings are the HUD's safety: they are read back from AppKit on a panel that is
// never ordered in.
func TestHiddenPanels(t *testing.T) {
	var passive, button panelState
	var visible, ignores, hit bool
	var errs []error
	keep := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	onMain(func() {
		p, err := NewPanel(nil)
		if err != nil {
			errs = append(errs, err)
			return
		}
		defer p.Close()
		b, err := NewPanel(func(Pointer) {})
		if err != nil {
			errs = append(errs, err)
			return
		}
		defer b.Close()
		pix := make([]byte, 40*20*4)
		keep(p.Present(pix, 40, 20, Rect{X: 100, Y: 50, W: 20, H: 10}))
		passive, button = p.state(), b.state()
		visible, _, err = p.Show(false)
		keep(err)
		ignores, err = b.IgnoreMouse(true)
		keep(err)
		hit, err = b.Hit()
		keep(err)
		if err := p.Present(pix, 41, 20, Rect{}); err == nil {
			t.Error("a panel took fewer pixels than it shows")
		}
		if len(panels) != 1 {
			t.Errorf("%d panels report input, want the interactive one", len(panels))
		}
	})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for name, s := range map[string]panelState{"passive": passive, "button": button} {
		if s.visible || s.key || s.main || s.opaque || s.hides || !s.everywhere || !s.fullscreen {
			t.Errorf("%s panel: %+v", name, s)
		}
	}
	if !passive.ignores || button.ignores {
		t.Errorf("mouse ignored by the passive panel %t, by the button %t", passive.ignores, button.ignores)
	}
	if passive.level <= StatusLevel || button.level <= passive.level {
		t.Errorf("levels: passive %d, button %d, menu bar items %d", passive.level, button.level, StatusLevel)
	}
	if passive.frame.W != 20 || passive.frame.H != 10 || passive.frame.X != 100 {
		t.Errorf("presented at %v", passive.frame)
	}
	if visible || !ignores || hit {
		t.Errorf("a hidden panel is visible %t, ignores the mouse %t, takes a click %t", visible, ignores, hit)
	}
}

func TestClosedPanel(t *testing.T) {
	onMain(func() {
		p, err := NewPanel(func(Pointer) {})
		if err != nil {
			t.Error(err)
			return
		}
		p.Close()
		p.Close()
		if _, _, err := p.Show(false); err == nil {
			t.Error("a closed panel was ordered")
		}
		if err := p.Present(make([]byte, 4), 1, 1, Rect{W: 1, H: 1}); err == nil {
			t.Error("a closed panel was drawn")
		}
		if len(panels) != 0 {
			t.Error("a closed panel still reports input")
		}
	})
}
