package winhud

import (
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// macHost is what the HUD needs of macOS. cocoaHost is the real one; tests run the whole HUD on a
// fake, since the real one shows things. signal, uptime and windows work from any goroutine and
// never wait for the main thread, which owns the rest.
type macHost interface {
	available() error
	onMain() bool

	start(cocoa.Handler) error
	run() error
	stop()
	finish()
	signal()
	setTimer(time.Duration) error
	stopTimer() error

	uptime() uint64
	screens() ([]cocoa.Screen, error)
	// windows lists fazai's windows on screen as the window server has them.
	windows() ([]cocoa.Window, error)
	newPanel(in func(cocoa.Pointer)) (panelOps, error)
	// newStatus puts fazai in the menu bar.
	newStatus(cocoa.MenuEvents) (statusOps, error)
	newPrompt(cocoa.PromptLook, cocoa.PromptEvents) (promptOps, error)
	newForm(title string, w, h, minW, minH float64, ev cocoa.FormEvents) (formOps, error)
	// newHotKey takes a shortcut from every app; shortcutTaken is whether macOS uses it itself.
	newHotKey(k cocoa.Key, pressed func(at uint64, own bool)) (hotKeyOps, error)
	shortcutTaken(cocoa.Key) bool
}

// panelOps is a cocoa.Panel.
type panelOps interface {
	Present(bgra []byte, w, h int, at cocoa.Rect) error
	Show(on bool) (visible bool, number int, err error)
	IgnoreMouse(on bool) (bool, error)
	Hit() (bool, error)
	Close()
}

type cocoaHost struct{}

var _ macHost = cocoaHost{}

func (cocoaHost) available() error                 { return cocoa.Available() }
func (cocoaHost) onMain() bool                     { return cocoa.OnMain() }
func (cocoaHost) start(h cocoa.Handler) error      { return cocoa.Start(h) }
func (cocoaHost) run() error                       { return cocoa.Run() }
func (cocoaHost) stop()                            { cocoa.Stop() }
func (cocoaHost) finish()                          { cocoa.Finish() }
func (cocoaHost) signal()                          { cocoa.Signal() }
func (cocoaHost) setTimer(d time.Duration) error   { return cocoa.SetTimer(d) }
func (cocoaHost) stopTimer() error                 { return cocoa.StopTimer() }
func (cocoaHost) uptime() uint64                   { return cocoa.Uptime() }
func (cocoaHost) screens() ([]cocoa.Screen, error) { return cocoa.Screens() }
func (cocoaHost) windows() ([]cocoa.Window, error) { return cocoa.Windows() }

func (cocoaHost) newPanel(in func(cocoa.Pointer)) (panelOps, error) {
	p, err := cocoa.NewPanel(in)
	if err != nil {
		return nil, err // not a nil *Panel in the interface
	}
	return p, nil
}

func (cocoaHost) newStatus(ev cocoa.MenuEvents) (statusOps, error) {
	s, err := cocoa.NewStatusItem(ev)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (cocoaHost) newPrompt(l cocoa.PromptLook, ev cocoa.PromptEvents) (promptOps, error) {
	p, err := cocoa.NewPrompt(l, ev)
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (cocoaHost) newHotKey(k cocoa.Key, pressed func(uint64, bool)) (hotKeyOps, error) {
	h, err := cocoa.NewHotKey(k, pressed)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func (cocoaHost) shortcutTaken(k cocoa.Key) bool { return cocoa.SystemHas(k) }

func (cocoaHost) newForm(title string, w, h, minW, minH float64, ev cocoa.FormEvents) (formOps, error) {
	f, err := cocoa.NewForm(title, w, h, minW, minH, ev)
	if err != nil {
		return nil, err
	}
	return f, nil
}
