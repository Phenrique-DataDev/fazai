//go:build !windows

package hud

import (
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// connect wires every interaction to the model. Each handler acts through the model, which
// rejects stale or duplicate input, then refreshes from the model's answer.
func (h *HUD) connect() {
	w := h.w

	// Bubble phase: the entry (and its input method) and a focused button see a key
	// first. Enter in the entry commits text and activates; Enter or Space on a focused
	// Deny presses Deny. Only keys nobody else wanted reach the model's key map.
	keys := gtk.NewEventControllerKey()
	keys.ConnectKeyPressed(h.keyPressed)
	keys.ConnectKeyReleased(func(keyval, _ uint, _ gdk.ModifierType) { h.held.Release(keyval) })
	w.win.AddController(keys)
	// Keys released while another window had focus never report a release here.
	w.win.NotifyProperty("is-active", func() {
		if !w.win.IsActive() {
			h.held.Reset()
		}
	})

	hover := gtk.NewEventControllerMotion()
	hover.ConnectEnter(func(_, _ float64) { h.act(func() { h.model.Hover(true) }) })
	hover.ConnectLeave(func() { h.act(func() { h.model.Hover(false) }) })
	w.capsule.AddController(hover)

	w.close.ConnectClicked(func() { h.act(h.model.Close) })
	w.stop.ConnectClicked(func() { h.act(func() { h.model.Stop() }) })
	w.resume.ConnectClicked(func() { h.act(func() { h.model.Resume() }) })
	w.expand.ConnectClicked(func() { h.act(func() { h.model.SetExpanded(!h.scene.Expanded) }) })
	// The entry submits on activate, after its input method has had the key. A held Enter
	// repeats activate, but the model closes the entry on the first submit.
	w.entry.ConnectActivate(func() { h.act(func() { h.model.SubmitEntry(w.entry.Text()) }) })

	// Every map stacks the window above the overlay layer's other surfaces. The overlay
	// keeps count, see stack.go.
	w.win.ConnectMap(h.mapped)

	// The compositor picks the output only when the surface maps; bound the capsule to
	// it then, and again whenever the surface moves to another output.
	w.win.ConnectRealize(func() {
		native := w.win.Widget.Native()
		if native == nil {
			return
		}
		if surface := native.Surface(); surface != nil {
			base := gdk.BaseSurface(surface)
			base.ConnectEnterMonitor(h.entered)
			base.ConnectLeaveMonitor(h.left)
		}
	})
}

// act runs one interaction against the model and shows the result.
func (h *HUD) act(fn func()) {
	if h.closed {
		return
	}
	fn()
	h.Refresh()
}

// answer is the Allow and Deny buttons' action. Each button is built for one question and
// passes that question's ID, so a click can only answer the question it was pressed on,
// and only while that question is still live on screen.
func (h *HUD) answer(id string, allow bool) {
	if h.closed || !h.scene.Answerable(id) {
		return
	}
	h.act(func() { h.model.Answer(id, allow) })
}

// keyPressed maps the Enter and Escape nobody else handled to the model: Enter allows the
// live question, Escape denies it, dismisses the entry or closes a result. Repeats of a
// held key are marked so the model ignores them.
func (h *HUD) keyPressed(keyval, _ uint, _ gdk.ModifierType) bool {
	repeat := h.held.Press(keyval)
	key := layout.KeyOf(keyval)
	if h.closed || key == hudmodel.KeyUnknown {
		return false
	}
	press := hudmodel.KeyPress{Key: key, Repeat: repeat}
	if h.scene.Entry && key == hudmodel.KeyEnter {
		press.Text = h.w.entry.Text()
	}
	h.act(func() { h.model.HandleKey(press) })
	return true
}
