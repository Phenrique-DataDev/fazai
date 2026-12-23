//go:build darwin && cgo

package macos

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=14.0 -Wall -Werror=unguarded-availability-new
#cgo LDFLAGS: -mmacosx-version-min=14.0 -framework AppKit -framework ApplicationServices -framework ColorSync -framework CoreGraphics -framework CoreVideo -framework Foundation -framework ScreenCaptureKit
#include <stdlib.h>
#include "desktop_darwin.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"image"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/ax"
)

// nativeDesktop asks macOS. It has no state of its own.
type nativeDesktop struct{}

var _ system = nativeDesktop{}

const (
	// mainWait bounds how long a call waits for the main thread.
	mainWait = 0.25
	// maxWindows bounds one listing; a session with more is refused, not cut short.
	maxWindows = 1 << 13
)

// take copies a C string and frees it.
func take(p *C.char) string {
	if p == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(p))
	return C.GoString(p)
}

func rect(x, y, w, h C.double) desktop.Rect {
	return desktop.Rect{X: float64(x), Y: float64(y), W: float64(w), H: float64(h)}
}

func (nativeDesktop) session() sessionState {
	s := C.fz_desktop_read_session()
	return sessionState{onConsole: bool(s.on_console), locked: bool(s.locked)}
}

func (nativeDesktop) allows(p permission) bool {
	switch p {
	case screenRecording:
		return bool(C.fz_desktop_screen_allowed())
	case accessibility:
		return bool(C.fz_desktop_ax_allowed())
	case inputMonitoring:
		return bool(C.fz_desktop_listen_allowed())
	}
	return false
}

func requestScreenRecording() { C.fz_desktop_request_screen() }
func requestAccessibility()   { C.fz_desktop_request_ax() }
func requestInputMonitoring() { C.fz_desktop_request_listen() }

func (nativeDesktop) displays() ([]display, error) {
	var buf [C.FZ_DESKTOP_MAX_DISPLAYS]C.fz_desktop_display
	n := int(C.fz_desktop_displays(&buf[0], C.FZ_DESKTOP_MAX_DISPLAYS))
	if n < 0 {
		return nil, errors.New("macos: macOS did not list the displays")
	}
	out := make([]display, n)
	for i := range out {
		d := &buf[i]
		out[i] = display{id: uint32(d.id), uuid: take(d.uuid), bounds: rect(d.x, d.y, d.w, d.h),
			modeW: float64(d.mode_w), pixelW: float64(d.pixel_w), main: bool(d.main), mirrors: uint32(d.mirrors)}
	}
	return out, nil
}

func (nativeDesktop) mainFacts() mainFacts {
	var m C.fz_desktop_main
	C.fz_desktop_main_facts(mainWait, &m)
	f := mainFacts{known: bool(m.known), front: int(m.front), labels: map[uint32]string{}}
	for i := range int(m.n) {
		f.labels[uint32(m.ids[i])] = take(m.names[i])
	}
	return f
}

func (nativeDesktop) axFront() int { return ax.FrontmostPID() }

func (nativeDesktop) app(pid int) appInfo {
	a := C.fz_desktop_app_info(C.int(pid))
	info := appInfo{bundle: take(a.bundle), path: take(a.path)}
	switch a.policy {
	case 0:
		info.kind = appRegular
	case 1:
		info.kind = appAccessory
	case 2:
		info.kind = appProhibited
	}
	return info
}

func (nativeDesktop) windowList(onScreen bool) ([]windowRecord, error) {
	var list *C.fz_desktop_window
	n := int(C.fz_desktop_windows(C.bool(onScreen), maxWindows, &list))
	switch {
	case n == -2:
		return nil, errTooManyWindows
	case n < 0:
		return nil, errors.New("macos: macOS did not list the windows")
	}
	defer C.free(unsafe.Pointer(list))
	out := make([]windowRecord, n)
	for i, w := range unsafe.Slice(list, n) {
		out[i] = windowRecord{id: uint32(w.id), pid: int(w.pid), layer: int(w.layer), alpha: float64(w.alpha),
			onScreen: bool(w.on_screen), title: take(w.title), owner: take(w.owner), bounds: rect(w.x, w.y, w.w, w.h)}
	}
	return out, nil
}

var captures = frames{drop: releaseImage}

func releaseImage(img uintptr) { C.fz_desktop_image_release(C.uintptr_t(img)) }

// fzDesktopCaptured is the answer to fz_desktop_capture. It runs on a thread of macOS.
//
//export fzDesktopCaptured
func fzDesktopCaptured(token C.uint64_t, img C.uintptr_t, kind C.int, why *C.char) {
	r := frame{image: uintptr(img)}
	if img == 0 {
		detail := "no reason given"
		if why != nil {
			detail = C.GoString(why)
		}
		r.err = captureError(int(kind), detail)
	}
	captures.deliver(uint64(token), r)
}

func (nativeDesktop) capture(ctx context.Context, o screenOutput) (*image.RGBA, error) {
	// Asked again here, next to the call that would prompt.
	if !C.fz_desktop_screen_allowed() {
		return nil, fmt.Errorf("macos: %w", ErrScreenRecording)
	}
	r := o.Logical
	img, err := captures.request(ctx, func(token uint64) {
		C.fz_desktop_capture(C.uint64_t(token), C.uint32_t(o.id), C.double(r.X), C.double(r.Y), C.double(r.W), C.double(r.H),
			C.int(o.w), C.int(o.h))
	})
	if err != nil {
		return nil, err
	}
	defer releaseImage(img)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return drawImage(img, o.w, o.h)
}

// drawImage converts a CGImage of exactly w by h pixels, whatever its format, to opaque RGBA.
func drawImage(img uintptr, w, h int) (*image.RGBA, error) {
	if w <= 0 || h <= 0 || w > maxCaptureSide || h > maxCaptureSide || w*h > maxCapturePixels {
		return nil, fmt.Errorf("macos: a %dx%d image is not usable", w, h)
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	switch C.fz_desktop_image_draw(C.uintptr_t(img), (*C.uint8_t)(&out.Pix[0]), C.int(w), C.int(h), C.int(out.Stride)) {
	case 0:
		return out, nil
	case 1:
		return nil, fmt.Errorf("macos: macOS delivered an image that is not %dx%d", w, h)
	}
	return nil, errors.New("macos: the captured image could not be converted")
}
