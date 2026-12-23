//go:build darwin && cgo

package cocoa

/*
#include <stdlib.h>
#include "native.h"
#include "form.h"
*/
import "C"

import (
	"errors"
	"runtime"
	"strings"
	"unsafe"
)

// Form is a titled window of native controls. It takes the keyboard without activating fazai.
type Form struct {
	ref unsafe.Pointer
	id  uint64
}

var errFormClosed = errors.New("cocoa: form is closed")

// forms are the live forms by id, main-thread state.
var forms = map[uint64]FormEvents{}

// NewForm makes a hidden form with content of w by h points, never smaller than minW by minH.
func NewForm(title string, w, h, minW, minH float64, ev FormEvents) (*Form, error) {
	if ev.Allow == nil || ev.Click == nil || ev.Edit == nil || ev.Pick == nil || ev.Key == nil || ev.Resized == nil ||
		ev.Close == nil || ev.Keyed == nil {
		return nil, errors.New("cocoa: a form callback is missing")
	}
	t := C.CString(title)
	defer C.free(unsafe.Pointer(t))
	f := &Form{id: lastID.Add(1)}
	if err := failure("make a window", C.fz_ui_form_new(C.uint64_t(f.id), t, C.double(w), C.double(h), C.double(minW), C.double(minH), &f.ref)); err != nil {
		return nil, err
	}
	forms[f.id], filters[f.id] = ev, ev.Allow
	return f, nil
}

// Add adds a control; Tab goes through them in the order they were added.
func (f *Form) Add(c Control) error {
	if f.ref == nil {
		return errFormClosed
	}
	if c.ID == 0 {
		return errors.New("cocoa: a control needs an id")
	}
	text, name := C.CString(c.Text), C.CString(c.Name)
	defer C.free(unsafe.Pointer(text))
	defer C.free(unsafe.Pointer(name))
	return failure("add a control", C.fz_ui_form_add(f.ref, C.int(c.ID), C.int(c.Kind), flag(c.Body), flag(c.Muted), C.int(c.Group), text, name))
}

// Set changes what a control shows, without an event.
func (f *Form) Set(id int, s ControlState) error {
	if f.ref == nil {
		return errFormClosed
	}
	var text *C.char
	if s.SetText {
		text = C.CString(s.Text)
		defer C.free(unsafe.Pointer(text))
	}
	return failure("change a control", C.fz_ui_form_set(f.ref, C.int(id), text, flag(s.Hidden), flag(!s.Disabled), flag(s.On)))
}

// SetRows selects a row of a list, or none with -1, after replacing the rows unless they are nil.
func (f *Form) SetRows(id int, rows []string, selected int) error {
	if f.ref == nil {
		return errFormClosed
	}
	clean := make([]string, len(rows))
	for i, r := range rows {
		clean[i] = strings.ReplaceAll(r, "\n", " ")
	}
	joined := C.CString(strings.Join(clean, "\n"))
	defer C.free(unsafe.Pointer(joined))
	return failure("fill a list", C.fz_ui_form_rows(f.ref, C.int(id), joined, flag(rows != nil), C.int(selected)))
}

// Place puts a control at a rectangle of the window's content, or of the body for one in it.
func (f *Form) Place(id int, r Rect) error {
	if f.ref == nil {
		return errFormClosed
	}
	return failure("place a control", C.fz_ui_form_place(f.ref, C.int(id), C.double(r.X), C.double(r.Y), C.double(r.W), C.double(r.H)))
}

// SetBody has the body start top points down the window, with content points to scroll through.
func (f *Form) SetBody(top, content float64) error {
	if f.ref == nil {
		return errFormClosed
	}
	return failure("lay out a window", C.fz_ui_form_body(f.ref, C.double(top), C.double(content)))
}

// Size is the window's content size.
func (f *Form) Size() (w, h float64) {
	if f.ref == nil {
		return 0, 0
	}
	var cw, ch C.double
	C.fz_ui_form_size(f.ref, &cw, &ch)
	return float64(cw), float64(ch)
}

// TextWidth is a control's text on one line, and TextHeight its height wrapped to w.
func (f *Form) TextWidth(id int) float64 {
	if f.ref == nil {
		return 0
	}
	return float64(C.fz_ui_form_width(f.ref, C.int(id)))
}

func (f *Form) TextHeight(id int, w float64) float64 {
	if f.ref == nil {
		return 0
	}
	return float64(C.fz_ui_form_height(f.ref, C.int(id), C.double(w)))
}

// Metrics is the height of a line of text and of a row of a list.
func (f *Form) Metrics() (line, row float64) {
	var l, r C.double
	C.fz_ui_form_metrics(&l, &r)
	return float64(l), float64(r)
}

// Focus gives a control the keyboard within the window.
func (f *Form) Focus(id int) {
	if f.ref != nil {
		C.fz_ui_form_focus(f.ref, C.int(id))
	}
}

// Show puts the form in front of the other windows, with the keyboard when key is set, and
// reports what AppKit then has. center moves it to the middle of the main display first.
func (f *Form) Show(key, center bool) (visible bool, number int, err error) {
	if f.ref == nil {
		return false, 0, errFormClosed
	}
	var v, n C.int
	err = failure("show a window", C.fz_ui_form_show(f.ref, flag(key), flag(center), &v, &n))
	return v != 0, int(n), err
}

// Hide takes it off screen and reports whether it still is there or still has the keyboard.
func (f *Form) Hide() (visible, key bool, err error) {
	if f.ref == nil {
		return false, false, errFormClosed
	}
	var v, k C.int
	err = failure("hide a window", C.fz_ui_form_hide(f.ref, &v, &k))
	return v != 0, k != 0, err
}

// Key reports whether it has the keyboard.
func (f *Form) Key() bool { return f.ref != nil && C.fz_ui_form_is_key(f.ref) != 0 }

// Close frees the form. Later calls do nothing.
func (f *Form) Close() {
	if f.ref != nil {
		delete(forms, f.id)
		delete(filters, f.id)
		C.fz_ui_form_free(f.ref)
		f.ref = nil
	}
}

// act uses a control of a form that is never shown, for tests.
func (f *Form) act(id int, text string, row int) {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	C.fz_ui_form_act(f.ref, C.int(id), s, C.int(row))
}

// Draw draws a form that is not on screen into memory as premultiplied BGRA, scale pixels a point,
// with content of w by h points. It is for tests to look at.
func (f *Form) Draw(w, h float64, scale int, dark bool) ([]byte, int, int, error) {
	pw, ph := int(w)*scale, int(h)*scale
	out := make([]byte, pw*ph*4)
	msg := C.fz_ui_form_draw(f.ref, C.double(w), C.double(h), flag(dark), (*C.uint8_t)(unsafe.Pointer(&out[0])), C.int(pw), C.int(ph))
	runtime.KeepAlive(out)
	return out, pw, ph, failure("draw a window", msg)
}

func actionOf(s C.fz_ui_cause) Action {
	return Action{Real: s.real != 0, Input: Input{At: uint64(s.at), Own: s.own != 0}}
}

//export fz_ui_go_form_click
func fz_ui_go_form_click(id C.uint64_t, ctl, on C.int, from C.fz_ui_cause) {
	if ev, ok := forms[uint64(id)]; ok {
		ev.Click(int(ctl), on != 0, actionOf(from))
	}
}

//export fz_ui_go_form_edit
func fz_ui_go_form_edit(id C.uint64_t, ctl C.int, text *C.char, from C.fz_ui_cause) {
	if ev, ok := forms[uint64(id)]; ok {
		ev.Edit(int(ctl), C.GoString(text), actionOf(from))
	}
}

//export fz_ui_go_form_pick
func fz_ui_go_form_pick(id C.uint64_t, ctl, row C.int, from C.fz_ui_cause) {
	if ev, ok := forms[uint64(id)]; ok {
		ev.Pick(int(ctl), int(row), actionOf(from))
	}
}

//export fz_ui_go_form_key
func fz_ui_go_form_key(id C.uint64_t, ctl, escape C.int, from C.fz_ui_cause) {
	if ev, ok := forms[uint64(id)]; ok {
		ev.Key(int(ctl), escape != 0, actionOf(from))
	}
}

//export fz_ui_go_form_tell
func fz_ui_go_form_tell(id C.uint64_t, what C.int) {
	ev, ok := forms[uint64(id)]
	if !ok {
		return
	}
	switch what {
	case 0:
		ev.Resized()
	case 1:
		ev.Close()
	case 2:
		ev.Keyed()
	}
}
