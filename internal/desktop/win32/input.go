//go:build windows

package win32

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseeventfMove        = 0x0001
	mouseeventfLeftDown    = 0x0002
	mouseeventfLeftUp      = 0x0004
	mouseeventfRightDown   = 0x0008
	mouseeventfRightUp     = 0x0010
	mouseeventfMiddleDown  = 0x0020
	mouseeventfMiddleUp    = 0x0040
	mouseeventfWheel       = 0x0800
	mouseeventfHWheel      = 0x1000
	mouseeventfVirtualDesk = 0x4000
	mouseeventfAbsolute    = 0x8000

	keyeventfExtendedKey = 0x0001
	keyeventfKeyUp       = 0x0002
	keyeventfUnicode     = 0x0004

	wheelDelta = 120

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	textKeyDelay  = 2 * time.Millisecond // same pacing as the Wayland backend
	glideStep     = 24.0                 // pixels per glide step
	glideMaxSteps = 32
	glideDelay    = 4 * time.Millisecond
	dragPause     = 40 * time.Millisecond // toolkits need a press before motion to start a drag
)

// mouseInput and keyInput are the two shapes of Win32 INPUT on 64-bit Windows: a 4-byte type,
// padding to the 8-aligned union, and the union padded to its largest member (MOUSEINPUT).
type mouseInput struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type keyInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	extra uintptr
	_     [8]byte
}

var _ [unsafe.Sizeof(mouseInput{}) - unsafe.Sizeof(keyInput{})]struct{} // same size, or no build
var _ [unsafe.Sizeof(keyInput{}) - unsafe.Sizeof(mouseInput{})]struct{}

// Input sends synthetic pointer and keyboard events with SendInput. Windows marks them injected,
// which is how the takeover hooks tell them from the user's.
type Input struct {
	mu      sync.Mutex
	held    map[uint16]bool // keys fazai pressed and has not released
	buttons map[desktop.Button]bool

	// StepDelay overrides the pause between glide steps (tests set it to keep runs short).
	StepDelay time.Duration
}

// NewInput returns the SendInput backend.
func NewInput() *Input {
	return &Input{held: map[uint16]bool{}, buttons: map[desktop.Button]bool{}}
}

var _ desktop.Input = (*Input)(nil)

func sendMouse(ins ...mouseInput) error {
	if len(ins) == 0 {
		return nil
	}
	n, _, err := procSendInput.Call(uintptr(len(ins)), uintptr(unsafe.Pointer(&ins[0])), unsafe.Sizeof(ins[0]))
	if int(n) != len(ins) {
		return fmt.Errorf("win32: Windows blocked synthetic input (a higher-integrity window may be focused): %w", err)
	}
	return nil
}

func sendKeys(ins ...keyInput) error {
	if len(ins) == 0 {
		return nil
	}
	n, _, err := procSendInput.Call(uintptr(len(ins)), uintptr(unsafe.Pointer(&ins[0])), unsafe.Sizeof(ins[0]))
	if int(n) != len(ins) {
		return fmt.Errorf("win32: Windows blocked synthetic input (a higher-integrity window may be focused): %w", err)
	}
	return nil
}

func virtualDesktop() (x, y, w, h int32) {
	m := func(i uintptr) int32 { r, _, _ := procGetSystemMetrics.Call(i); return int32(r) }
	return m(smXVirtualScreen), m(smYVirtualScreen), m(smCXVirtualScreen), m(smCYVirtualScreen)
}

// onScreen rejects points outside every monitor: input never clamps.
func onScreen(p desktop.Point) error {
	ms, err := monitors()
	if err != nil {
		return err
	}
	for _, m := range ms {
		r := m.out.Logical
		if p.X >= r.X && p.Y >= r.Y && p.X < r.X+r.W && p.Y < r.Y+r.H {
			return nil
		}
	}
	return fmt.Errorf("%w: (%.0f, %.0f)", desktop.ErrOffscreen, p.X, p.Y)
}

func warp(p desktop.Point) error {
	vx, vy, vw, vh := virtualDesktop()
	x, y := int32(math.Round(p.X)), int32(math.Round(p.Y))
	return sendMouse(mouseInput{typ: inputMouse, dx: normalize(x, vx, vw), dy: normalize(y, vy, vh),
		flags: mouseeventfMove | mouseeventfAbsolute | mouseeventfVirtualDesk})
}

// moveTo glides from the cursor to p in short steps, so hover effects and drag thresholds see
// motion the way they do from a hand, like the Wayland backend.
func (e *Input) moveTo(ctx context.Context, p desktop.Point) error {
	if err := onScreen(p); err != nil {
		return err
	}
	var cur point
	from := p
	if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur))); r != 0 {
		from = desktop.Point{X: float64(cur.X), Y: float64(cur.Y)}
	}
	steps := int(math.Hypot(p.X-from.X, p.Y-from.Y) / glideStep)
	steps = max(1, min(steps, glideMaxSteps))
	delay := glideDelay
	if e.StepDelay > 0 {
		delay = e.StepDelay
	}
	for i := 1; i <= steps; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		t := float64(i) / float64(steps)
		if err := warp(desktop.Point{X: from.X + (p.X-from.X)*t, Y: from.Y + (p.Y-from.Y)*t}); err != nil {
			return err
		}
		if i < steps {
			if err := sleep(ctx, delay); err != nil {
				return err
			}
		}
	}
	return nil
}

func buttonFlags(b desktop.Button) (down, up uint32) {
	switch b {
	case desktop.ButtonRight:
		return mouseeventfRightDown, mouseeventfRightUp
	case desktop.ButtonMiddle:
		return mouseeventfMiddleDown, mouseeventfMiddleUp
	}
	return mouseeventfLeftDown, mouseeventfLeftUp
}

func (e *Input) button(b desktop.Button, pressed bool) error {
	down, up := buttonFlags(b)
	f := up
	if pressed {
		f = down
	}
	if err := sendMouse(mouseInput{typ: inputMouse, flags: f}); err != nil {
		return err
	}
	e.buttons[b] = pressed
	return nil
}

func (e *Input) key(vk uint16, pressed bool) error {
	f := uint32(0)
	if extendedVK(vk) {
		f |= keyeventfExtendedKey
	}
	if !pressed {
		f |= keyeventfKeyUp
	}
	if err := sendKeys(keyInput{typ: inputKeyboard, vk: vk, flags: f}); err != nil {
		return err
	}
	e.held[vk] = pressed
	return nil
}

// Move glides the pointer to p.
func (e *Input) Move(ctx context.Context, p desktop.Point) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.moveTo(ctx, p)
}

// Click clicks b count times at p.
func (e *Input) Click(ctx context.Context, p desktop.Point, b desktop.Button, count int) error {
	if count < 1 || count > 3 {
		return fmt.Errorf("win32: click count %d out of range", count)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.moveTo(ctx, p); err != nil {
		return err
	}
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.button(b, true); err != nil {
			return err
		}
		if err := e.button(b, false); err != nil {
			return err
		}
	}
	return nil
}

// Drag presses the left button at from, glides to to and releases there.
func (e *Input) Drag(ctx context.Context, from, to desktop.Point) error {
	if err := onScreen(to); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.moveTo(ctx, from); err != nil {
		return err
	}
	if err := e.button(desktop.ButtonLeft, true); err != nil {
		return err
	}
	_ = sleep(ctx, dragPause)
	if err := e.moveTo(ctx, to); err != nil {
		_ = e.button(desktop.ButtonLeft, false)
		return err
	}
	return e.button(desktop.ButtonLeft, false)
}

// Scroll turns the wheel dy detents down and dx detents right at p.
func (e *Input) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	for _, s := range []int{dx, dy} {
		if d := int64(s) * wheelDelta; d < math.MinInt32 || d > math.MaxInt32 {
			return fmt.Errorf("win32: scroll steps %d out of range", s)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.moveTo(ctx, p); err != nil {
		return err
	}
	var ins []mouseInput
	if dy != 0 {
		// Windows wheel data is positive away from the user (up); fazai's dy is positive down.
		ins = append(ins, mouseInput{typ: inputMouse, flags: mouseeventfWheel, mouseData: uint32(int32(-dy * wheelDelta))})
	}
	if dx != 0 {
		ins = append(ins, mouseInput{typ: inputMouse, flags: mouseeventfHWheel, mouseData: uint32(int32(dx * wheelDelta))})
	}
	return sendMouse(ins...)
}

// Keys presses the keys in order and releases them in reverse: a chord.
func (e *Input) Keys(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return errors.New("win32: no keys")
	}
	vks := make([]uint16, 0, len(keys))
	for _, k := range keys {
		vk, ok := keyVK(k)
		if !ok {
			return fmt.Errorf("win32: unknown key %q", k)
		}
		vks = append(vks, vk)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	pressed := 0
	var err error
	for _, vk := range vks {
		if err = ctx.Err(); err != nil {
			break
		}
		if err = e.key(vk, true); err != nil {
			break
		}
		pressed++
	}
	for i := pressed - 1; i >= 0; i-- {
		if rerr := e.key(vks[i], false); rerr != nil && err == nil {
			err = rerr
		}
	}
	return err
}

// Type enters text as Unicode key events, independent of the keyboard layout. Newlines and tabs
// go as Enter and Tab so apps that read virtual keys see them.
func (e *Input) Type(ctx context.Context, text string) error {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, vk := range modifierVKs {
		if e.held[vk] {
			_ = e.key(vk, false)
		}
	}
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		var err error
		switch r {
		case '\n', '\r':
			err = e.tap(vkReturn)
		case '\t':
			err = e.tap(vkTab)
		default:
			err = typeRune(r)
		}
		if err != nil {
			return err
		}
		if err := sleep(ctx, textKeyDelay); err != nil {
			return err
		}
	}
	return nil
}

func (e *Input) tap(vk uint16) error {
	if err := e.key(vk, true); err != nil {
		return err
	}
	return e.key(vk, false)
}

// typeRune sends one character; outside the BMP that is a surrogate pair, down then up.
func typeRune(r rune) error {
	units := utf16.Encode([]rune{r})
	ins := make([]keyInput, 0, 2*len(units))
	for _, u := range units {
		ins = append(ins, keyInput{typ: inputKeyboard, scan: u, flags: keyeventfUnicode})
	}
	for _, u := range units {
		ins = append(ins, keyInput{typ: inputKeyboard, scan: u, flags: keyeventfUnicode | keyeventfKeyUp})
	}
	return sendKeys(ins...)
}

// ReleaseAll releases every key and button fazai still holds, so a cancelled action never leaves a
// modifier stuck for the user.
func (e *Input) ReleaseAll(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var first error
	for vk, down := range e.held {
		if down {
			if err := e.key(vk, false); err != nil && first == nil {
				first = err
			}
		}
	}
	for b, down := range e.buttons {
		if down {
			if err := e.button(b, false); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// nudge sends an empty relative move. The process that sent the last input may set the foreground
// window, which is how Focus gets past Windows' foreground lock without pressing any key.
func (e *Input) nudge() error {
	return sendMouse(mouseInput{typ: inputMouse, flags: mouseeventfMove})
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ProbeCapabilities checks, without sending input or keeping pixels, that this process runs on
// the interactive desktop (input) and can read the screen (capture).
func ProbeCapabilities(ctx context.Context) (input, capture error) {
	if err := ctx.Err(); err != nil {
		return err, err
	}
	const desktopSwitch = 0x0100
	if d, _, err := procOpenInputDesktop.Call(0, 0, desktopSwitch); d == 0 {
		input = fmt.Errorf("win32: not on the interactive desktop: %w", err)
	} else {
		procCloseDesktop.Call(d)
	}
	if _, err := captureRect(0, 0, 1, 1); err != nil {
		capture = err
	}
	return input, capture
}

func sizeofInput() uintptr { return unsafe.Sizeof(mouseInput{}) }
