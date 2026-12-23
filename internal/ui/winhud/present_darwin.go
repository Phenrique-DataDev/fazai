package winhud

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

const (
	// serverWait bounds how long the window server may take to agree with AppKit.
	serverWait = time.Second
	serverPoll = 4 * time.Millisecond
	// defaultFPS stands in for a display that does not say how fast it refreshes, and is the
	// fastest assumed: waiting longer than needed is harmless.
	defaultFPS = 60
	// settleFrames is how many frames pass once the server agrees: one already being composed
	// may still hold the old state, so the next is the first sure to be right.
	settleFrames = 2
)

var (
	errStillOnScreen  = errors.New("winhud: a fazai window is still on screen")
	errNotOnScreen    = errors.New("winhud: the HUD is not on screen")
	errCaptureSeesAll = errors.New("winhud: macOS has no way to leave a window out of captures")
)

// macPresenter is overlayPlatform on macOS. AppKit only says what it asked for; the window
// server's own list says what is on screen, for every window of this process, known here or not:
// a menu, a tooltip or a panel some control made on its own fails a guard like any other.
type macPresenter struct {
	windows func() ([]cocoa.Window, error)
	now     func() time.Time
	sleep   func(time.Duration)

	mu    sync.Mutex
	shown map[int]bool // windows meant to be on screen; true for one that is on every Space
	fps   int
}

func newMacPresenter(windows func() ([]cocoa.Window, error)) *macPresenter {
	return &macPresenter{windows: windows, now: time.Now, sleep: time.Sleep, shown: map[int]bool{}, fps: defaultFPS}
}

var _ overlayPlatform = (*macPresenter)(nil)
var _ screenConfirmer = (*macPresenter)(nil)

// exclude always fails, so the overlay hides every surface for a capture. NSWindow.sharingType no
// longer keeps a window out of ScreenCaptureKit's pictures.
func (p *macPresenter) exclude(uintptr) error { return errCaptureSeesAll }

// meant records that a window is, or no longer is, to be on screen. everywhere is false for one
// that stays on its own Space, whose absence means nothing.
func (p *macPresenter) meant(number int, on, everywhere bool) {
	if number <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if on {
		p.shown[number] = everywhere
	} else {
		delete(p.shown, number)
	}
}

func (p *macPresenter) setFPS(fps int) {
	p.mu.Lock()
	p.fps = min(max(fps, 1), defaultFPS)
	p.mu.Unlock()
}

// flush returns once no window of fazai's is on screen but those meant to be, and that state has
// been on the displays. It fails when the server cannot say or does not follow in time. Any
// goroutine but the main one, which it would hold up.
func (p *macPresenter) flush() error { return p.settle(false) }

// confirm is flush and that every panel meant to be on screen is there.
func (p *macPresenter) confirm() error { return p.settle(true) }

func (p *macPresenter) settle(all bool) error {
	deadline := p.now().Add(serverWait)
	settled := false
	for {
		err, final := p.agrees(all)
		if final {
			return err
		}
		if err == nil && settled {
			return nil
		}
		if err != nil && !p.now().Before(deadline) {
			return err
		}
		// Anything that turned up while the frames passed starts the wait again.
		if settled = err == nil; settled {
			p.sleep(settleFrames * p.frame())
		} else {
			p.sleep(serverPoll)
		}
	}
}

func (p *macPresenter) frame() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Second/time.Duration(p.fps) + time.Millisecond
}

// agrees compares the window server's list with what is meant; final is an error waiting won't
// mend.
func (p *macPresenter) agrees(all bool) (err error, final bool) {
	ws, err := p.windows()
	if err != nil {
		return fmt.Errorf("winhud: ask the window server: %w", err), true
	}
	on := make(map[int]bool, len(ws))
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range ws {
		on[w.Number] = true
		// The menu bar icon belongs to the menu bar, like the tray icons of the other systems.
		if _, ok := p.shown[w.Number]; !ok && w.Level != cocoa.StatusLevel {
			return errStillOnScreen, false
		}
	}
	if all {
		for n, everywhere := range p.shown {
			if everywhere && !on[n] {
				return errNotOnScreen, false
			}
		}
	}
	return nil, false
}
