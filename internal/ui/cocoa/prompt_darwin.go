//go:build darwin && cgo

package cocoa

/*
#include <stdlib.h>
#include "prompt.h"
*/
import "C"

import (
	"errors"
	"runtime"
	"unsafe"
)

// Prompt is the panel to type a request in. It takes the keyboard while it is shown, without
// activating fazai.
type Prompt struct {
	ref unsafe.Pointer
	id  uint64
}

var errPromptClosed = errors.New("cocoa: prompt is closed")

// Main-thread state: the live prompts, and who decides on the input of each window by its id.
var (
	prompts = map[uint64]PromptEvents{}
	filters = map[uint64]func(Input) bool{}
)

// NewPrompt makes a hidden prompt.
func NewPrompt(l PromptLook, ev PromptEvents) (*Prompt, error) {
	if ev.Allow == nil || ev.Send == nil || ev.Leave == nil {
		return nil, errors.New("cocoa: a prompt callback is missing")
	}
	placeholder, name := C.CString(l.Placeholder), C.CString(l.Name)
	defer C.free(unsafe.Pointer(placeholder))
	defer C.free(unsafe.Pointer(name))
	look := C.fz_ui_prompt_look{
		plate: C.uint32_t(l.Plate), border: C.uint32_t(l.Border), text: C.uint32_t(l.Text), muted: C.uint32_t(l.Muted),
		radius: C.double(l.Radius), inset: C.double(l.Inset), size: C.double(l.Size),
	}
	p := &Prompt{id: lastID.Add(1)}
	if err := failure("make the prompt", C.fz_ui_prompt_new(C.uint64_t(p.id), placeholder, name, look, &p.ref)); err != nil {
		return nil, err
	}
	prompts[p.id], filters[p.id] = ev, ev.Allow
	return p, nil
}

// Show puts the prompt at a rectangle in desktop points, with the keyboard when key is set, and
// reports what AppKit then has.
func (p *Prompt) Show(at Rect, key bool) (visible bool, number int, err error) {
	if p.ref == nil {
		return false, 0, errPromptClosed
	}
	var v, n C.int
	err = failure("show the prompt", C.fz_ui_prompt_show(p.ref, C.double(at.X), C.double(at.Y), C.double(at.W), C.double(at.H), flag(key), &v, &n))
	return v != 0, int(n), err
}

// Hide takes it off screen, keeping its text, and reports whether it still is there or still has
// the keyboard.
func (p *Prompt) Hide() (visible, key bool, err error) {
	if p.ref == nil {
		return false, false, errPromptClosed
	}
	var v, k C.int
	err = failure("hide the prompt", C.fz_ui_prompt_hide(p.ref, &v, &k))
	return v != 0, k != 0, err
}

// Key reports whether it has the keyboard.
func (p *Prompt) Key() bool { return p.ref != nil && C.fz_ui_prompt_is_key(p.ref) != 0 }

// Clear drops the text.
func (p *Prompt) Clear() error {
	if p.ref == nil {
		return errPromptClosed
	}
	return failure("clear the prompt", C.fz_ui_prompt_clear(p.ref))
}

// Close frees the prompt. Later calls do nothing.
func (p *Prompt) Close() {
	if p.ref != nil {
		delete(prompts, p.id)
		delete(filters, p.id)
		C.fz_ui_prompt_free(p.ref)
		p.ref = nil
	}
}

// enter and draw work on a prompt that is never shown, for tests.
func (p *Prompt) enter(text string, escape bool) {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	C.fz_ui_prompt_type(p.ref, s, flag(escape))
}

func (p *Prompt) draw(pw, ph float64, scale int) ([]byte, int, int, error) {
	w, h := int(pw)*scale, int(ph)*scale
	out := make([]byte, w*h*4)
	msg := C.fz_ui_prompt_draw(p.ref, C.double(pw), C.double(ph), (*C.uint8_t)(unsafe.Pointer(&out[0])), C.int(w), C.int(h))
	runtime.KeepAlive(out)
	return out, w, h, failure("draw the prompt", msg)
}

//export fz_ui_go_input
func fz_ui_go_input(window C.uint64_t, secondary C.int, at C.uint64_t, own C.int) C.int {
	allow := filters[uint64(window)]
	return flag(allow != nil && allow(Input{At: uint64(at), Own: own != 0, Secondary: secondary != 0}))
}

//export fz_ui_go_prompt
func fz_ui_go_prompt(id C.uint64_t, text *C.char) {
	ev, ok := prompts[uint64(id)]
	switch {
	case !ok:
	case text == nil:
		ev.Leave()
	default:
		ev.Send(C.GoString(text))
	}
}
