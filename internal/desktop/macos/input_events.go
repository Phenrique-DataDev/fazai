package macos

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/macinput"
)

const (
	inputTextUnits = 20                    // UTF-16 units per key event; apps drop what is past it
	inputTextDelay = 8 * time.Millisecond  // between two pieces of text
	inputDragPause = 60 * time.Millisecond // apps need a still press before motion to start a drag
	inputSettle    = 250 * time.Millisecond
	inputSettleGap = 4 * time.Millisecond

	// inputWheelLines is what one wheel step scrolls, the usual three lines.
	inputWheelLines = 3
	// inputWheelBurst is how many steps one event carries, so a long scroll can be stopped midway.
	inputWheelBurst = 10
	inputWheelDelay = 8 * time.Millisecond
	inputMaxWheel   = 10000

	inputMaxChord = 16

	// inputPostFresh is how long the post-event permission is trusted within an action: asking takes
	// 15 to 35 ms, too long for every step of a glide.
	inputPostFresh = 500 * time.Millisecond
)

// errInputUnwatched means nobody passed a takeover watcher to NewInput.
var errInputUnwatched = errors.New("no takeover watcher was given")

type inputKind uint8

const (
	inputMove   inputKind = iota // the pointer; a drag while a button is down
	inputButton                  // a button goes down or up at x, y
	inputWheel                   // wheel lines at x, y
	inputKey                     // a key goes down or up
	inputText                    // a key event that carries text instead of a key
)

// inputEvent is one CGEvent, kept platform neutral so the sequences are tested everywhere.
type inputEvent struct {
	kind   inputKind
	down   bool // inputButton, inputKey, inputText; for inputMove: the button is held
	x, y   float64
	button desktop.Button
	clicks int   // click state: 2 is the second click of a double click
	dx, dy int32 // lines as macOS counts them: positive is left and up
	key    uint16
	flags  uint64 // every modifier held during the event
	text   []uint16
}

// inputSystem is what Input needs from macOS. The real one calls CoreGraphics; tests fake it.
type inputSystem interface {
	// state never prompts and is cheap enough to ask before every batch.
	state() macinput.State
	// postAllowed is the post-event permission. It never prompts; it takes some milliseconds.
	postAllowed() bool
	// post sends the events in order, all marked with macinput.EventTag, and returns how many went.
	post(evs []inputEvent) (int, error)
	pointer() (x, y float64, err error)
	// displays are the active displays in desktop coordinates.
	displays() ([]desktop.Rect, error)
	layout() (*keyTable, error)
}

// Input sends synthetic pointer and keyboard events. Right before every batch it checks that the
// user is being watched for, that macOS allows posting, that Secure Input is off and that the
// session is unlocked and on screen; any doubt is an error and nothing is sent. Every method
// returns with no key or button left down: what a failed or cancelled action pressed is released
// before it returns.
type Input struct {
	mu      sync.Mutex
	sys     inputSystem
	ready   func() error
	held    map[uint16]bool
	buttons map[desktop.Button]bool
	x, y    float64   // where the last pointer event was sent
	postAt  time.Time // when the post-event permission was last confirmed; zero asks again

	// Tests replace these.
	pause func(context.Context, time.Duration) error
	now   func() time.Time
}

var (
	_ desktop.Input       = (*Input)(nil)
	_ desktop.TextChecker = (*Input)(nil)
)

func newInput(sys inputSystem, ready func() error) *Input {
	return &Input{sys: sys, ready: ready, held: map[uint16]bool{}, buttons: map[desktop.Button]bool{}, pause: inputSleep, now: time.Now}
}

// run serializes an action. Anything still held from an earlier failure is released first, and
// the action does not start if that fails: typing with Command stuck would fire shortcuts.
func (e *Input) run(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.postAt = time.Time{}
	if err := e.guard(ctx); err != nil {
		return err
	}
	if err := e.releaseLocked(); err != nil {
		return err
	}
	err := fn()
	if rerr := e.releaseLocked(); rerr != nil {
		err = errors.Join(err, rerr)
	}
	return err
}

// guard is why fazai must not send input at this moment, or nil.
func (e *Input) guard(ctx context.Context) error {
	if e.ready == nil {
		return fmt.Errorf("macos: %w", errInputUnwatched)
	}
	// First, because it is slow: the rest must be true right before the events go out.
	if now := e.now(); e.postAt.IsZero() || now.Sub(e.postAt) >= inputPostFresh {
		if !e.sys.postAllowed() {
			return fmt.Errorf("macos: %w", macinput.ErrAccessibility)
		}
		e.postAt = now
	}
	if err := e.sys.state().ActErr(); err != nil {
		return fmt.Errorf("macos: %w", err)
	}
	if err := e.ready(); err != nil {
		return fmt.Errorf("macos: the user's own input isn't being watched: %w", err)
	}
	return ctx.Err()
}

// send posts one batch of an action, checking again first. Releases use post.
func (e *Input) send(ctx context.Context, evs ...inputEvent) error {
	if err := e.guard(ctx); err != nil {
		return err
	}
	return e.post(evs)
}

// post sends a batch and records what it left pressed.
func (e *Input) post(evs []inputEvent) error {
	n, err := e.sys.post(evs)
	n = max(0, min(n, len(evs)))
	for _, ev := range evs[:n] {
		e.note(ev)
	}
	if err == nil && n < len(evs) {
		err = errors.New("macOS didn't take them all")
	}
	if err != nil {
		return fmt.Errorf("macos: sent %d of %d input events: %w", n, len(evs), err)
	}
	return nil
}

func (e *Input) note(ev inputEvent) {
	switch ev.kind {
	case inputMove:
		e.x, e.y = ev.x, ev.y
	case inputButton:
		e.x, e.y = ev.x, ev.y
		if ev.down {
			e.buttons[ev.button] = true
		} else {
			delete(e.buttons, ev.button)
		}
	case inputKey, inputText:
		if ev.down {
			e.held[ev.key] = true
		} else {
			delete(e.held, ev.key)
		}
	}
}

// releaseLocked releases every key and button fazai holds. It is sent even when guard would refuse
// an action, since leaving a button down under the user's hand is worse; without the permission
// macOS would drop it silently, so that is an error and everything stays tracked.
func (e *Input) releaseLocked() error {
	if len(e.held) == 0 && len(e.buttons) == 0 {
		return nil
	}
	if !e.sys.state().Accessibility {
		return fmt.Errorf("macos: release held input: %w", macinput.ErrAccessibility)
	}
	var evs []inputEvent
	if len(e.buttons) > 0 {
		// Where the pointer is now: the user may have moved it.
		x, y, err := e.sys.pointer()
		if err != nil {
			x, y = e.x, e.y
		}
		for _, b := range []desktop.Button{desktop.ButtonLeft, desktop.ButtonRight, desktop.ButtonMiddle} {
			if e.buttons[b] {
				evs = append(evs, inputEvent{kind: inputButton, button: b, clicks: 1, x: x, y: y})
			}
		}
	}
	// Modifiers last, so a held letter never goes up as something else.
	keys := slices.SortedFunc(maps.Keys(e.held), func(a, b uint16) int {
		if ma, mb := keyModifiers[a] != 0, keyModifiers[b] != 0; ma != mb {
			if ma {
				return 1
			}
			return -1
		}
		return int(a) - int(b)
	})
	for i, k := range keys {
		evs = append(evs, inputEvent{kind: inputKey, key: k, flags: keyFlags(keys[i+1:])})
	}
	if err := e.post(evs); err != nil {
		return fmt.Errorf("macos: release held input: %w", err)
	}
	return nil
}

// inputTarget is the whole point that holds p. Points outside every display, including the gaps
// between displays of different sizes, are errors: input never clamps.
func inputTarget(displays []desktop.Rect, p desktop.Point) (desktop.Point, error) {
	q := desktop.Point{X: math.Floor(p.X), Y: math.Floor(p.Y)}
	if !p.Finite() || !inputOnscreen(displays, p) || !inputOnscreen(displays, q) {
		return q, fmt.Errorf("%w: (%.0f, %.0f)", desktop.ErrOffscreen, p.X, p.Y)
	}
	return q, nil
}

func inputOnscreen(displays []desktop.Rect, p desktop.Point) bool {
	return slices.ContainsFunc(displays, func(r desktop.Rect) bool { return r.Contains(p) })
}

func (e *Input) target(p desktop.Point) (q desktop.Point, displays []desktop.Rect, err error) {
	if displays, err = e.sys.displays(); err != nil {
		return q, nil, fmt.Errorf("macos: list the displays: %w", err)
	}
	q, err = inputTarget(displays, p)
	return q, displays, err
}

// inputGlide is a short eased path, like the other backends', so hover effects and drag thresholds
// see motion the way they do from a hand.
func inputGlide(fx, fy, tx, ty float64) ([]desktop.Point, time.Duration) {
	dist := math.Hypot(tx-fx, ty-fy)
	if dist < 1 {
		return []desktop.Point{{X: tx, Y: ty}}, 0
	}
	totalMS := 35 + 26*math.Log1p(dist)
	steps := max(5, min(20, int(math.Round(totalMS/12))))
	pts := make([]desktop.Point, 0, steps)
	for i := 1; i < steps; i++ {
		t := 1 - math.Pow(1-float64(i)/float64(steps), 3) // ease-out cubic
		pts = append(pts, desktop.Point{X: math.Round(fx + (tx-fx)*t), Y: math.Round(fy + (ty-fy)*t)})
	}
	return append(pts, desktop.Point{X: tx, Y: ty}), time.Duration(totalMS / float64(steps) * float64(time.Millisecond))
}

// moveTo glides to p and waits until the pointer is there. One that isn't (the user is moving it,
// or macOS dropped the events) fails the action rather than clicking elsewhere.
func (e *Input) moveTo(ctx context.Context, p desktop.Point) (x, y float64, err error) {
	to, displays, err := e.target(p)
	if err != nil {
		return 0, 0, err
	}
	fx, fy, err := e.sys.pointer()
	if err != nil {
		return 0, 0, fmt.Errorf("macos: read the pointer position: %w", err)
	}
	path, delay := inputGlide(fx, fy, to.X, to.Y)
	for i, pt := range path {
		if i > 0 {
			if err := e.pause(ctx, delay); err != nil {
				return 0, 0, err
			}
		}
		if !inputOnscreen(displays, pt) {
			continue // the straight line crosses a gap between displays
		}
		if err := e.send(ctx, inputEvent{kind: inputMove, x: pt.X, y: pt.Y, down: e.buttons[desktop.ButtonLeft]}); err != nil {
			return 0, 0, err
		}
	}
	return to.X, to.Y, e.confirmPointer(ctx, to.X, to.Y)
}

func (e *Input) confirmPointer(ctx context.Context, x, y float64) error {
	for waited := time.Duration(0); ; waited += inputSettleGap {
		cx, cy, err := e.sys.pointer()
		if err != nil {
			return fmt.Errorf("macos: read the pointer position: %w", err)
		}
		if math.Abs(cx-x) <= 1 && math.Abs(cy-y) <= 1 {
			return ctx.Err()
		}
		if waited >= inputSettle {
			return fmt.Errorf("macos: the pointer is at (%.0f, %.0f), not (%.0f, %.0f)", cx, cy, x, y)
		}
		if err := e.pause(ctx, inputSettleGap); err != nil {
			return err
		}
	}
}

// Move glides the pointer to p.
func (e *Input) Move(ctx context.Context, p desktop.Point) error {
	return e.run(ctx, func() error {
		_, _, err := e.moveTo(ctx, p)
		return err
	})
}

// Click moves to p and clicks b count times (1 to 3), all in one batch so nothing the user does
// lands between them.
func (e *Input) Click(ctx context.Context, p desktop.Point, b desktop.Button, count int) error {
	if count < 1 || count > 3 {
		return fmt.Errorf("macos: click count %d out of range", count)
	}
	if b != desktop.ButtonLeft && b != desktop.ButtonRight && b != desktop.ButtonMiddle {
		return fmt.Errorf("macos: unknown mouse button %d", b)
	}
	return e.run(ctx, func() error {
		x, y, err := e.moveTo(ctx, p)
		if err != nil {
			return err
		}
		var evs []inputEvent
		for i := 1; i <= count; i++ {
			ev := inputEvent{kind: inputButton, button: b, x: x, y: y, clicks: i, down: true}
			evs = append(evs, ev)
			ev.down = false
			evs = append(evs, ev)
		}
		return e.send(ctx, evs...)
	})
}

// Drag presses the left button at from, glides to to and releases there. Both ends are checked
// before anything is pressed. If it fails or is cancelled midway, run releases the button.
func (e *Input) Drag(ctx context.Context, from, to desktop.Point) error {
	return e.run(ctx, func() error {
		for _, p := range []desktop.Point{from, to} {
			if _, _, err := e.target(p); err != nil {
				return err
			}
		}
		x, y, err := e.moveTo(ctx, from)
		if err != nil {
			return err
		}
		if err := e.send(ctx, inputEvent{kind: inputButton, x: x, y: y, clicks: 1, down: true}); err != nil {
			return err
		}
		if err := e.pause(ctx, inputDragPause); err != nil {
			return err
		}
		if x, y, err = e.moveTo(ctx, to); err != nil {
			return err
		}
		if err := e.pause(ctx, inputDragPause); err != nil {
			return err
		}
		return e.send(ctx, inputEvent{kind: inputButton, x: x, y: y, clicks: 1})
	})
}

// Scroll moves to p and turns the wheel dy steps down and dx steps right.
func (e *Input) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	for _, s := range []int{dx, dy} {
		if s > inputMaxWheel || s < -inputMaxWheel {
			return fmt.Errorf("macos: scroll steps %d out of range", s)
		}
	}
	return e.run(ctx, func() error {
		x, y, err := e.moveTo(ctx, p)
		if err != nil {
			return err
		}
		for first := true; dx != 0 || dy != 0; first = false {
			if !first {
				if err := e.pause(ctx, inputWheelDelay); err != nil {
					return err
				}
			}
			sx := max(-inputWheelBurst, min(inputWheelBurst, dx))
			sy := max(-inputWheelBurst, min(inputWheelBurst, dy))
			dx, dy = dx-sx, dy-sy
			// macOS counts lines towards the top left; fazai's steps go down and right.
			ev := inputEvent{kind: inputWheel, x: x, y: y, dx: int32(-sx * inputWheelLines), dy: int32(-sy * inputWheelLines)}
			if err := e.send(ctx, ev); err != nil {
				return err
			}
		}
		return nil
	})
}

// Keys presses a chord and releases it in reverse order, in one batch so the user's own typing
// cannot interleave with it.
func (e *Input) Keys(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return errors.New("macos: no keys")
	}
	return e.run(ctx, func() error {
		codes, err := keyChord(keys, e.sys.layout)
		if err != nil {
			return err
		}
		if len(codes) > inputMaxChord {
			return fmt.Errorf("macos: chord of %d keys is too long", len(codes))
		}
		return e.send(ctx, inputChord(codes)...)
	})
}

// inputChord is the presses and releases of a chord. Each event carries the modifiers held during
// it, the way a keyboard's do: a modifier's press includes itself, its release doesn't.
func inputChord(codes []uint16) []inputEvent {
	evs := make([]inputEvent, 0, 2*len(codes))
	for i, c := range codes {
		evs = append(evs, inputEvent{kind: inputKey, key: c, down: true, flags: keyFlags(codes[:i+1])})
	}
	for i, c := range slices.Backward(codes) {
		evs = append(evs, inputEvent{kind: inputKey, key: c, flags: keyFlags(codes[:i])})
	}
	return evs
}

// checkInputText rejects text Type cannot enter faithfully: invalid UTF-8 and control characters
// other than newline and tab.
func checkInputText(text string) error {
	if !utf8.ValidString(text) {
		return errors.New("macos: text is not valid UTF-8")
	}
	for i, r := range text {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return fmt.Errorf("macos: text has control character %U at byte %d", r, i)
		}
	}
	return nil
}

// inputPieces splits text into batches: Return and Tab as keys, so apps that read key codes see
// them, and everything else as runs of at most inputTextUnits UTF-16 units that no layout, Caps
// Lock or held modifier changes. A character outside the BMP is never split.
func inputPieces(text string) [][]inputEvent {
	var out [][]inputEvent
	var run []uint16
	add := func(ev inputEvent) {
		up := ev
		ev.down = true
		out = append(out, []inputEvent{ev, up})
	}
	flush := func() {
		if len(run) > 0 {
			add(inputEvent{kind: inputText, text: run})
			run = nil
		}
	}
	for _, r := range text {
		switch r {
		case '\n':
			flush()
			add(inputEvent{kind: inputKey, key: keyReturn})
			continue
		case '\t':
			flush()
			add(inputEvent{kind: inputKey, key: keyTab})
			continue
		}
		if len(run)+utf16.RuneLen(r) > inputTextUnits {
			flush()
		}
		run = utf16.AppendRune(run, r)
	}
	flush()
	return out
}

// inputNewlines turns CRLF and lone CR into newlines.
func inputNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// CheckText reports whether Type can enter text. It sends nothing.
func (e *Input) CheckText(text string) error { return checkInputText(inputNewlines(text)) }

// Type enters text exactly, independent of the keyboard layout. CRLF and lone CR are newlines.
func (e *Input) Type(ctx context.Context, text string) error {
	text = inputNewlines(text)
	if err := checkInputText(text); err != nil {
		return err
	}
	return e.run(ctx, func() error {
		for i, piece := range inputPieces(text) {
			if i > 0 {
				if err := e.pause(ctx, inputTextDelay); err != nil {
					return err
				}
			}
			if err := e.send(ctx, piece...); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReleaseAll releases every key and button fazai still holds. It runs even when ctx is done: it is
// the cleanup after a cancelled action.
func (e *Input) ReleaseAll(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.releaseLocked()
}

func inputSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
