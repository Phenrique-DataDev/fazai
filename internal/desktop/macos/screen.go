package macos

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// captureTime bounds one capture. The first one after a start takes the longest.
const captureTime = 5 * time.Second

// system is what Screen and Windows ask of macOS. None of it prompts for a permission, provided
// that capture runs only once Screen Recording is known to be allowed.
type system interface {
	passive
	// mainFacts reads what only the main thread may ask AppKit, within a short bounded wait.
	mainFacts() mainFacts
	// axFront asks Accessibility for the application with the keyboard focus, 0 when unknown.
	axFront() int
	// capture returns the display's current pixels, w by h, without the cursor and without
	// fazai's own windows.
	capture(ctx context.Context, o screenOutput) (*image.RGBA, error)
	// windowList returns the windows of the session: those on screen, front to back, or all of
	// them in no particular order.
	windowList(onScreen bool) ([]windowRecord, error)
	app(pid int) appInfo
}

// mainFacts is what AppKit tells. known is false when the main thread didn't answer: fazai runs
// without a UI, or it is busy.
type mainFacts struct {
	known  bool
	front  int // the frontmost application, 0 for none
	labels map[uint32]string
}

// desk is the state Screen and Windows share.
type desk struct {
	sys  system
	self ownID

	mu     sync.Mutex
	labels map[uint32]string // the last known display names
}

// front returns the frontmost application, 0 when unknown, and refreshes the display names.
func (d *desk) front() (int, map[uint32]string) {
	f := d.sys.mainFacts()
	d.mu.Lock()
	if f.known {
		d.labels = f.labels
	}
	labels := d.labels
	d.mu.Unlock()
	if f.known && f.front > 0 {
		return f.front, labels
	}
	return d.sys.axFront(), labels
}

// look reads the layout, the frontmost application and the windows on screen. Windows that can't
// be listed only leave the focused output unknown.
func (d *desk) look(ctx context.Context) (outs []screenOutput, front int, err error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	ds, err := d.sys.displays()
	if err != nil {
		return nil, 0, err
	}
	front, labels := d.front()
	outs = layout(ds, labels)
	if len(outs) == 0 {
		return nil, 0, errNoDisplays
	}
	return outs, front, nil
}

// Screen lists the displays and captures them. It is safe for concurrent use.
type Screen struct {
	d       *desk
	timeout time.Duration
}

var _ desktop.Screen = (*Screen)(nil)

func (s *Screen) outputs(ctx context.Context) ([]screenOutput, error) {
	outs, front, err := s.d.look(ctx)
	if err != nil {
		return nil, err
	}
	focused := ""
	if recs, err := s.d.sys.windowList(true); err == nil {
		if r, ok := s.d.frontWindow(recs, front); ok {
			focused = outputOf(outs, r.bounds)
		}
	}
	markFocused(outs, focused)
	return outs, nil
}

// Outputs lists the displays in layout order. The one with the front window is focused, or the main
// display when that is unknown.
func (s *Screen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	outs, err := s.outputs(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]desktop.Output, len(outs))
	for i, o := range outs {
		list[i] = o.Output
	}
	return list, nil
}

// Capture returns the display's current pixels, in memory only. It refuses while the session is
// locked or not on the screen, and without the Screen Recording permission, before anything that
// would make macOS prompt for it. fazai's own windows are left out on top of being hidden by
// Overlay.HideForCapture.
func (s *Screen) Capture(ctx context.Context, output string) (desktop.Capture, error) {
	if err := ctx.Err(); err != nil {
		return desktop.Capture{}, err
	}
	if err := s.allowed(); err != nil {
		return desktop.Capture{}, err
	}
	outs, err := s.outputs(ctx)
	if err != nil {
		return desktop.Capture{}, err
	}
	o, err := pickOutput(outs, output)
	if err != nil {
		return desktop.Capture{}, err
	}
	limit := s.timeout
	if limit <= 0 {
		limit = captureTime
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	img, err := s.d.sys.capture(cctx, o)
	if ctx.Err() != nil {
		return desktop.Capture{}, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return desktop.Capture{}, fmt.Errorf("macos: macOS did not deliver the screen within %s", limit)
	}
	if err != nil {
		return desktop.Capture{}, err
	}
	if b := img.Bounds(); b.Dx() != o.w || b.Dy() != o.h {
		return desktop.Capture{}, fmt.Errorf("macos: captured %dx%d for a %dx%d display", b.Dx(), b.Dy(), o.w, o.h)
	}
	// The pixels must still belong to the layout they are reported with, and to an unlocked
	// session.
	if err := s.allowed(); err != nil {
		return desktop.Capture{}, err
	}
	ds, err := s.d.sys.displays()
	if err != nil {
		return desktop.Capture{}, err
	}
	for _, now := range layout(ds, nil) {
		if now.id == o.id && now.Name == o.Name && now.Logical == o.Logical && now.w == o.w && now.h == o.h {
			return desktop.Capture{Output: o.Output, Image: img}, nil
		}
	}
	return desktop.Capture{}, errors.New("macos: the display changed while it was captured; try again")
}

func (s *Screen) allowed() error {
	if err := s.d.sys.session().err(); err != nil {
		return fmt.Errorf("macos: %w", err)
	}
	if !s.d.sys.allows(screenRecording) {
		return fmt.Errorf("macos: %w", ErrScreenRecording)
	}
	return nil
}
