//go:build darwin && cgo

package macos

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=14.0 -Wall
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework ApplicationServices -framework Carbon -framework Foundation
#include <stdlib.h>
#include "input_darwin.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/macinput"
)

// Set while variables are initialized, so it is there before any init function or call.
var _ = func() bool { C.fz_input_set_tag(C.int64_t(macinput.EventTag)); return true }()

// NewInput returns the macOS input backend. ready must return nil only while the user's own input
// is being watched (takeover.Ready); it is asked right before every batch of events, and with a nil
// ready every action is refused. Shortcuts with letters, digits or punctuation read the keyboard
// layout, which needs the process's main run loop to be running.
func NewInput(ready func() error) *Input { return newInput(inputNative{}, ready) }

type inputNative struct{}

func inputFailed(msg *C.char) error {
	if msg == nil {
		return nil
	}
	return errors.New(C.GoString(msg)) // msg is static
}

func (inputNative) state() macinput.State { return macinput.Read() }
func (inputNative) postAllowed() bool     { return macinput.PostAllowed() }

func (inputNative) post(evs []inputEvent) (int, error) {
	if len(evs) == 0 {
		return 0, nil
	}
	cs := make([]C.fz_input_event, len(evs))
	for i, ev := range evs {
		c, err := inputToC(ev)
		if err != nil {
			return 0, err
		}
		cs[i] = c
	}
	var posted C.int
	err := inputFailed(C.fz_input_post(&cs[0], C.int(len(cs)), &posted))
	return int(posted), err
}

func inputToC(ev inputEvent) (C.fz_input_event, error) {
	c := C.fz_input_event{
		down: C.bool(ev.down), x: C.double(ev.x), y: C.double(ev.y),
		button: C.int32_t(ev.button), clicks: C.int32_t(ev.clicks),
		dx: C.int32_t(ev.dx), dy: C.int32_t(ev.dy),
		key: C.uint16_t(ev.key), flags: C.uint64_t(ev.flags), text_len: C.int32_t(len(ev.text)),
	}
	switch ev.kind {
	case inputMove:
		c.kind = C.FZ_INPUT_MOVE
	case inputButton:
		c.kind = C.FZ_INPUT_BUTTON
	case inputWheel:
		c.kind = C.FZ_INPUT_WHEEL
	case inputKey:
		c.kind = C.FZ_INPUT_KEY
	case inputText:
		c.kind = C.FZ_INPUT_TEXT
	default:
		return c, fmt.Errorf("unknown input event %d", ev.kind)
	}
	if len(ev.text) > len(c.text) {
		return c, fmt.Errorf("%d UTF-16 units in one event, at most %d", len(ev.text), len(c.text))
	}
	for i, u := range ev.text {
		c.text[i] = C.uint16_t(u)
	}
	return c, nil
}

func (inputNative) pointer() (x, y float64, err error) {
	var cx, cy C.double
	err = inputFailed(C.fz_input_pointer(&cx, &cy))
	return float64(cx), float64(cy), err
}

func (inputNative) displays() ([]desktop.Rect, error) {
	var rects [C.FZ_INPUT_MAX_DISPLAYS]C.fz_input_rect
	var n C.int
	if err := inputFailed(C.fz_input_displays(&rects[0], &n)); err != nil {
		return nil, err
	}
	out := make([]desktop.Rect, n)
	for i, r := range rects[:n] {
		out[i] = desktop.Rect{X: float64(r.x), Y: float64(r.y), W: float64(r.w), H: float64(r.h)}
	}
	return out, nil
}

func (inputNative) layout() (*keyTable, error) { return inputLayout("") }

// inputLayout reads the layout with that input source ID, or the current one.
func inputLayout(id string) (*keyTable, error) {
	var cid *C.char
	if id != "" {
		cid = C.CString(id)
		defer C.free(unsafe.Pointer(cid))
	}
	var units [C.FZ_INPUT_LAYOUT_UNITS]C.uint16_t
	if err := inputFailed(C.fz_input_layout(cid, &units[0])); err != nil {
		return nil, fmt.Errorf("macos: %w", err)
	}
	t := &keyTable{}
	i := 0
	for l := range t {
		for x := range t[l] {
			for code := range t[l][x] {
				t[l][x][code] = uint16(units[i])
				i++
			}
		}
	}
	return t, nil
}

// inputBuilt is one event as macOS built it.
type inputBuilt struct {
	kind           uint32
	pid, tag       int64
	x, y           float64
	button, clicks int64
	key            int64
	flags          uint64
	dx, dy         int64
	text           []uint16
}

// inputBuild creates ev the way post does and reads it back. Nothing is posted.
func inputBuild(ev inputEvent) (inputBuilt, error) {
	c, err := inputToC(ev)
	if err != nil {
		return inputBuilt{}, err
	}
	var b C.fz_input_built
	if err := inputFailed(C.fz_input_build(&c, &b)); err != nil {
		return inputBuilt{}, err
	}
	out := inputBuilt{
		kind: uint32(b._type), pid: int64(b.pid), tag: int64(b.tag), x: float64(b.x), y: float64(b.y),
		button: int64(b.button), clicks: int64(b.clicks), key: int64(b.key), flags: uint64(b.flags),
		dx: int64(b.dx), dy: int64(b.dy),
	}
	for _, u := range b.text[:b.text_len] {
		out.text = append(out.text, uint16(u))
	}
	return out, nil
}

// inputSuppression is how long, and through which filters, macOS holds back the user's own events
// around fazai's.
func inputSuppression() (seconds float64, afterEvent, duringDrag uint32) {
	var s C.double
	var a, d C.uint32_t
	C.fz_input_source(&s, &a, &d)
	return float64(s), uint32(a), uint32(d)
}
