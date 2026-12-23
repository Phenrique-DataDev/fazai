package winhud

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// The prompt's size and place, in points: centred, a fifth down the work area, clear of the
// capsule.
const (
	promptWidth  = 520
	promptHeight = 52
	promptMargin = 16
	promptDown   = 0.2
)

// promptOps is a cocoa.Prompt.
type promptOps interface {
	Show(at cocoa.Rect, key bool) (visible bool, number int, err error)
	Hide() (visible, key bool, err error)
	Key() bool
	Clear() error
	Close()
}

// macPrompt is the field to type a request in, on the main thread. It is made at its first
// opening and only hides after that, so a draft stays. It exists for the time between turns: it
// does not open during one and goes when one starts.
//
// Every key and click in it is checked against the guards before AppKit sees it, and a guard
// hides it, keyboard and all: nothing fazai types can end up in it.
type macPrompt struct {
	h   *HUD
	ctl core.Controller
	p   promptOps
	ref *surfaceRef
	win *macWindow
	at  cocoa.Rect
	up  bool // the user wants it on screen; a guard may hide it meanwhile
}

func newMacPrompt(h *HUD, ctl core.Controller) *macPrompt { return &macPrompt{h: h, ctl: ctl} }

// isOpen reports the prompt up with the keyboard: one without it is there to be brought back.
func (m *macPrompt) isOpen() bool { return m.up && m.p.Key() }

// open shows the prompt unless a turn runs: a request sent then would be lost. Opening it again
// brings the keyboard back to it.
func (m *macPrompt) open() {
	if m.ctl.Status().State.Busy() {
		return
	}
	if err := m.show(); err != nil {
		slog.Warn("winhud: open the prompt", "err", err)
		m.close()
	}
}

func (m *macPrompt) show() error {
	at, err := m.place()
	if err != nil {
		return err
	}
	if m.p == nil {
		if err := m.make(); err != nil {
			return err
		}
	}
	m.at, m.up = at, true
	return m.win.bringUp(m.ref)
}

// place is where the prompt goes on the display the capsule hangs on.
func (m *macPrompt) place() (cocoa.Rect, error) {
	ss, layout, err := layoutScreens(m.h.plat.last)
	if err != nil {
		return cocoa.Rect{}, err
	}
	s, err := hudScreen(ss)
	if err != nil {
		return cocoa.Rect{}, err
	}
	work, err := layout.points(s.work.x0, s.work.y0, s.work.w(), s.work.h())
	if err != nil {
		return cocoa.Rect{}, err
	}
	w := min(promptWidth, work.W-2*promptMargin)
	if w <= 2*promptMargin || work.H < promptHeight {
		return cocoa.Rect{}, fmt.Errorf("winhud: no room for the prompt in %v×%v points", work.W, work.H)
	}
	y := min(work.H*promptDown, work.H-promptHeight)
	return cocoa.Rect{X: work.X + float64(int((work.W-w)/2)), Y: work.Y + float64(int(y)), W: w, H: promptHeight}, nil
}

func (m *macPrompt) make() error {
	p, err := m.h.host.newPrompt(promptLook(), cocoa.PromptEvents{
		Allow: m.allow,
		Send:  func(text string) { m.h.later("send a request", func() { m.send(text) }) },
		Leave: func() { m.h.later("close the prompt", m.close) },
	})
	if err != nil {
		return fmt.Errorf("winhud: %w", err)
	}
	m.p = p
	m.win = &macWindow{
		name: "prompt", everywhere: true, shown: m.h.plat.shown, hide: p.Hide, isKey: p.Key,
		show: func(key bool) (bool, int, error) { return p.Show(m.at, key) },
	}
	if m.ref, err = m.h.ov.register(roleWindow, m.win); err != nil {
		p.Close()
		m.p, m.ref, m.win = nil, nil, nil
		return err
	}
	return nil
}

// allow decides on each event before the panel handles it. A secondary click is refused whoever
// sent it: its menu belongs to no guard, and has services and dictation in it.
func (m *macPrompt) allow(in cocoa.Input) bool {
	return m.up && !in.Secondary && m.h.fromUser(in.At, in.Own)
}

// send hands the request to the controller. A draft it would not take now stays for later.
func (m *macPrompt) send(text string) {
	text = strings.TrimSpace(text)
	if !m.up || text == "" {
		return
	}
	busy := m.ctl.Status().State.Busy()
	m.close()
	if busy {
		return
	}
	m.ctl.Submit(text)
	if err := m.p.Clear(); err != nil {
		slog.Warn("winhud: clear the prompt", "err", err)
	}
}

// close hides the prompt and keeps its text.
func (m *macPrompt) close() {
	if !m.up {
		return
	}
	m.up = false
	if err := m.ref.setIntended(false); err != nil {
		slog.Warn("winhud: close the prompt", "err", err)
	}
}

// follow closes the prompt when a turn starts, by voice or from the command line.
func (m *macPrompt) follow(ev core.Event) {
	if ev.Kind == core.EvState && ev.State.Busy() {
		m.close()
	}
}

// free ends it, before the overlay closes.
func (m *macPrompt) free() {
	if m.p == nil {
		return
	}
	m.close()
	if err := m.ref.unregister(); err != nil {
		slog.Debug("winhud: unregister the prompt", "err", err)
	}
	m.p.Close()
	m.p = nil
}

func promptLook() cocoa.PromptLook {
	rgb := func(c style.RGB) uint32 { return uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B) }
	return cocoa.PromptLook{
		Plate: rgb(style.HUDPlate), Border: rgb(style.HUDHairline), Text: rgb(style.HUDLabel), Muted: rgb(style.HUDMuted),
		Radius: 14, Inset: 18, Size: 16,
		Placeholder: copybook.Text(copybook.HUDEntryPrompt), Name: copybook.Text(copybook.HUDA11yEntry),
	}
}
