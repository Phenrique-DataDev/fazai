//go:build darwin && cgo

package cocoa

/*
#include "hotkey.h"
*/
import "C"

import (
	"errors"
	"unsafe"
)

// HotKey is a system-wide shortcut fazai holds.
type HotKey struct {
	ref unsafe.Pointer
	id  uint32
}

// hotKeys are the held shortcuts by id, main-thread state.
var hotKeys = map[uint32]func(at uint64, own bool){}

// NewHotKey takes a shortcut from every app until Close. pressed runs on the main thread, with
// when it was pressed and whether fazai injected it. One another app holds is an error.
func NewHotKey(k Key, pressed func(at uint64, own bool)) (*HotKey, error) {
	if pressed == nil {
		return nil, errors.New("cocoa: a shortcut that does nothing")
	}
	h := &HotKey{id: uint32(lastID.Add(1))}
	if err := failure("register a shortcut", C.fz_ui_hotkey_new(C.uint32_t(h.id), C.uint32_t(k.Code), C.uint32_t(k.Mods), &h.ref)); err != nil {
		return nil, err
	}
	hotKeys[h.id] = pressed
	return h, nil
}

// Close gives the shortcut back. After an error it is still held and Close may be tried again.
func (h *HotKey) Close() error {
	if h.ref == nil {
		return nil
	}
	if err := failure("release a shortcut", C.fz_ui_hotkey_free(h.ref)); err != nil {
		return err
	}
	delete(hotKeys, h.id)
	h.ref = nil
	return nil
}

// SystemHas reports whether macOS uses the shortcut itself, by its keyboard settings.
func SystemHas(k Key) bool { return C.fz_ui_hotkey_taken(C.uint32_t(k.Code), C.uint32_t(k.Mods)) != 0 }

//export fz_ui_go_hotkey
func fz_ui_go_hotkey(id C.uint32_t, at C.uint64_t, own C.int) {
	if fn := hotKeys[uint32(id)]; fn != nil {
		fn(uint64(at), own != 0)
	}
}
