//go:build darwin && cgo

package winhud

import (
	"fmt"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// realForms is a fakeMac whose forms are AppKit's own. They are drawn into memory, never shown.
type realForms struct{ *fakeMac }

func (realForms) newForm(title string, w, h, minW, minH float64, ev cocoa.FormEvents) (formOps, error) {
	return cocoaHost{}.newForm(title, w, h, minW, minH, ev)
}

// TestMacSettingsRender builds the window of real controls and draws it at a few sizes.
func TestMacSettingsRender(t *testing.T) {
	onMain(func() {
		h := newHUD(realForms{newFakeMac()}, Options{Permissions: []Permission{
			{Title: "Screen & System Audio Recording", Why: "Lets fazai see the screen.", Granted: func() bool { return false }, Request: func() error { return nil }},
			{Title: "Accessibility", Why: "Lets fazai use the mouse and keyboard.", Granted: func() bool { return true }, Request: func() error { return nil }},
		}})
		if h.ovErr != nil {
			t.Error(h.ovErr)
			return
		}
		defer h.q.stop()
		ctl := newMacCtl()
		ctl.st.Settings.Approvals = core.ApproveYolo
		ctl.st.Health = core.Health{Hex: "Hex isn't running. Dictation isn't available on Intel Macs; type your requests instead."}
		m := newMacSettings(h, ctl, ctl.Status())
		m.state = []permState{{known: true}, {known: true, granted: true}}
		m.model.Open()
		if err := m.make(); err != nil {
			t.Error(err)
			return
		}
		defer m.free()
		f := m.f.(*cocoa.Form)
		for _, dark := range []bool{false, true} {
			for _, size := range [][2]float64{{setWidth, 1500}, {setMinWidth, setMinHeight}} {
				m.refresh()
				pix, w, h, err := f.Draw(size[0], size[1], 2, dark)
				if err == nil {
					pix, w, h, err = f.Draw(size[0], size[1], 2, dark) // laid out at this size now
				}
				if err != nil {
					t.Error(err)
					return
				}
				c := &canvas{w: w, h: h, pix: pix}
				ink := 0
				for y := range h {
					for x := range w {
						if pixelAt(c, x, y)[3] > 128 {
							ink++
						}
					}
				}
				if ink < w*h/200 {
					t.Errorf("%v dark %t: only %d pixels are drawn", size, dark, ink)
				}
				emitReview(t, fmt.Sprintf("settings-%v-%t", size[0], dark), 2*baseDPI, c)
			}
		}
	})
}
