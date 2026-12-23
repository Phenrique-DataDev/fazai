//go:build darwin && cgo

package ax

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=14.0 -Wall -Werror=unguarded-availability-new
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework AppKit -framework ApplicationServices -framework Foundation
#include <stdlib.h>
#include "ax_darwin.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// element is an owned AXUIElementRef, given back with release.
type element uintptr

// native calls the Accessibility API. It has no state: the elements belong to whoever holds them.
type native struct{}

var _ client[element] = native{}

func str(p *C.char) string {
	if p == nil {
		return ""
	}
	return C.GoString(p)
}

func rect(x, y, w, h C.double) desktop.Rect {
	return desktop.Rect{X: float64(x), Y: float64(y), W: float64(w), H: float64(h)}
}

func ref(e element) C.fz_ax_ref { return C.fz_ax_ref(e) }

func (native) trusted() bool { return bool(C.fz_ax_trusted()) }

func (native) attrs(e element) (attrs, error) {
	var a C.fz_ax_attrs
	if err := axError(int(C.fz_ax_read_attrs(ref(e), &a))); err != nil {
		return attrs{}, err
	}
	defer C.fz_ax_free_attrs(&a)
	return attrs{
		role: str(a.role), subrole: str(a.subrole), roleDesc: str(a.role_desc),
		title: str(a.title), desc: str(a.desc), help: str(a.help), placeholder: str(a.placeholder),
		secureKnown: bool(a.secure_known), protected: bool(a.protected_content),
		enabled: tri(a.enabled), focused: tri(a.focused), selected: tri(a.selected),
		minimized: tri(a.minimized), disclosing: tri(a.disclosing), expanded: tri(a.expanded),
		bounds: rect(a.x, a.y, a.w, a.h),
	}, nil
}

func (native) titleElement(e element) (element, bool, error) {
	var out C.fz_ax_ref
	err := axError(int(C.fz_ax_title_element(ref(e), &out)))
	return optional(element(out), err)
}

// optional turns "it has none" into ok false.
func optional(e element, err error) (element, bool, error) {
	if errors.Is(err, errUnsupported) {
		return 0, false, nil
	}
	return e, err == nil && e != 0, err
}

func (native) actions(e element) ([]string, error) {
	var lines *C.char
	if err := axError(int(C.fz_ax_actions(ref(e), &lines))); err != nil {
		return nil, err
	}
	defer C.free(unsafe.Pointer(lines))
	return strings.Fields(str(lines)), nil
}

func (native) settable(e element, attr string) (bool, error) {
	name := C.CString(attr)
	defer C.free(unsafe.Pointer(name))
	var out C.bool
	err := axError(int(C.fz_ax_settable(ref(e), name, &out)))
	return bool(out), err
}

func (native) value(e element) (value, error) {
	var text *C.char
	var number C.double
	var isNumber, isProtected C.bool
	err := axError(int(C.fz_ax_value(ref(e), &text, &number, &isNumber, &isProtected)))
	defer C.free(unsafe.Pointer(text))
	if err != nil {
		return value{}, err
	}
	if isProtected {
		return value{}, errProtected
	}
	return value{text: str(text), number: float64(number), isNum: bool(isNumber)}, nil
}

func (native) children(e element, attr string, limit int) ([]element, error) {
	if limit <= 0 {
		return nil, nil
	}
	name := C.CString(attr)
	defer C.free(unsafe.Pointer(name))
	buf := make([]C.fz_ax_ref, limit)
	var n C.int
	if err := axError(int(C.fz_ax_children(ref(e), name, C.int(limit), &buf[0], &n))); err != nil {
		return nil, err
	}
	out := make([]element, n)
	for i := range out {
		out[i] = element(buf[i])
	}
	return out, nil
}

func (native) release(e element) { C.fz_ax_release(ref(e)) }

func (native) windows(pid int) ([]axWindow[element], error) {
	buf := make([]C.fz_ax_window, maxWindows)
	var n C.int
	if err := axError(int(C.fz_ax_windows(C.int(pid), maxWindows, &buf[0], &n))); err != nil {
		return nil, err
	}
	out := make([]axWindow[element], n)
	for i := range out {
		w := &buf[i]
		out[i] = axWindow[element]{el: element(w.ref), title: str(w.title), bounds: rect(w.x, w.y, w.w, w.h),
			minimized: bool(w.minimized), focused: bool(w.focused), main: bool(w.main)}
		C.free(unsafe.Pointer(w.title))
	}
	return out, nil
}

func (native) menuBar(pid int) (element, bool, error) {
	var out C.fz_ax_ref
	err := axError(int(C.fz_ax_menu_bar(C.int(pid), &out)))
	return optional(element(out), err)
}

func (native) appFlag(pid int, attr string) (bool, error) {
	name := C.CString(attr)
	defer C.free(unsafe.Pointer(name))
	var out C.bool
	err := axError(int(C.fz_ax_app_flag(C.int(pid), name, &out)))
	return bool(out), err
}

func (native) perform(e element, action string) error {
	name := C.CString(action)
	defer C.free(unsafe.Pointer(name))
	return axError(int(C.fz_ax_perform(ref(e), name)))
}

func (native) setBool(e element, attr string, v bool) error {
	name := C.CString(attr)
	defer C.free(unsafe.Pointer(name))
	return axError(int(C.fz_ax_set_bool(ref(e), name, C.bool(v))))
}

func (native) setText(e element, text string) error {
	s := C.CString(text)
	defer C.free(unsafe.Pointer(s))
	return axError(int(C.fz_ax_set_text(ref(e), s, C.int(len(text)))))
}

func (native) setAppFlag(pid int, attr string, v bool) error {
	name := C.CString(attr)
	defer C.free(unsafe.Pointer(name))
	return axError(int(C.fz_ax_set_app_flag(C.int(pid), name, C.bool(v))))
}

func (native) activate(pid int) error {
	if !C.fz_ax_activate(C.int(pid)) {
		return fmt.Errorf("macOS did not take the request to activate process %d", pid)
	}
	return nil
}

func frontmostPID() int { return int(C.fz_ax_frontmost()) }
