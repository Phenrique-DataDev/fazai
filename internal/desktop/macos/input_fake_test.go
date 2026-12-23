package macos

import (
	"context"
	"errors"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/macinput"
)

// inputFake is macOS in memory: it records batches and moves its pointer, and lets a test change
// the state at any point.
type inputFake struct {
	batches [][]inputEvent
	st      macinput.State
	noPost  bool
	rects   []desktop.Rect
	x, y    float64
	stuck   bool // the pointer doesn't follow
	limit   int  // >0: the most events post takes per batch
	table   *keyTable
	layErr  error

	watchErr error
	onSend   func(batch int) // after a batch went out
	ptrErr   error
}

func newInputFake() *inputFake {
	return &inputFake{
		st:    macinput.State{Accessibility: true, OnConsole: true},
		rects: []desktop.Rect{{W: 1440, H: 900}},
		x:     10, y: 10,
		table: inputABNT2(),
	}
}

func (f *inputFake) input() *Input {
	e := newInput(f, func() error { return f.watchErr })
	clock := time.Unix(1000, 0)
	e.now = func() time.Time { return clock }
	e.pause = func(ctx context.Context, d time.Duration) error {
		clock = clock.Add(d)
		return ctx.Err()
	}
	return e
}

func (f *inputFake) state() macinput.State { return f.st }
func (f *inputFake) postAllowed() bool     { return !f.noPost }

func (f *inputFake) post(evs []inputEvent) (int, error) {
	n := len(evs)
	var err error
	if f.limit > 0 && n > f.limit {
		n, err = f.limit, errors.New("dropped")
	}
	f.batches = append(f.batches, append([]inputEvent(nil), evs[:n]...))
	for _, ev := range evs[:n] {
		if ev.kind == inputMove && !f.stuck {
			f.x, f.y = ev.x, ev.y
		}
	}
	if f.onSend != nil {
		f.onSend(len(f.batches))
	}
	return n, err
}

func (f *inputFake) pointer() (float64, float64, error) { return f.x, f.y, f.ptrErr }
func (f *inputFake) displays() ([]desktop.Rect, error)  { return f.rects, nil }
func (f *inputFake) layout() (*keyTable, error)         { return f.table, f.layErr }

// others returns every event that isn't a move, in order.
func (f *inputFake) others() []inputEvent {
	var out []inputEvent
	for _, b := range f.batches {
		for _, ev := range b {
			if ev.kind != inputMove {
				out = append(out, ev)
			}
		}
	}
	return out
}

// leftDown is what is still pressed after everything sent.
func (f *inputFake) leftDown() (keys, buttons int) {
	k, b := map[uint16]bool{}, map[desktop.Button]bool{}
	for _, ev := range f.others() {
		switch {
		case ev.kind == inputWheel:
		case ev.kind == inputButton && ev.down:
			b[ev.button] = true
		case ev.kind == inputButton:
			delete(b, ev.button)
		case ev.down:
			k[ev.key] = true
		default:
			delete(k, ev.key)
		}
	}
	return len(k), len(b)
}

// inputABNT2 is part of the Brazilian ABNT2 layout, as macOS reports it.
func inputABNT2() *keyTable {
	t := &keyTable{}
	for l := range t {
		for c, code := range map[rune]uint16{
			'a': 0x00, 'c': 0x08, 't': 0x11, 'z': 0x06, '1': 0x12, '[': 0x1E, ']': 0x2A, ';': 0x2C, '/': 0x5E,
			'=': 0x18, '.': 0x41,
		} {
			t[l][0][code] = uint16(c)
		}
		t[l][keyExtraShift][0x18] = '+'
	}
	return t
}
