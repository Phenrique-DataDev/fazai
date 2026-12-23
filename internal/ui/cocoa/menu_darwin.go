//go:build darwin && cgo

package cocoa

/*
#include <stdlib.h>
#include "menu.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"unsafe"
)

// StatusItem is fazai's item in the menu bar, with its menu.
type StatusItem struct {
	item, menu unsafe.Pointer
	id         uint64
}

// menus are the live menus by id, main-thread state.
var menus = map[uint64]*openMenu{}

type openMenu struct {
	ref unsafe.Pointer
	ev  MenuEvents
}

// newMenu makes a menu that is nowhere yet.
func newMenu(ev MenuEvents) (unsafe.Pointer, uint64, error) {
	if ev.Fill == nil || ev.Up == nil || ev.Choose == nil {
		return nil, 0, errors.New("cocoa: a menu callback is missing")
	}
	id := lastID.Add(1)
	var ref unsafe.Pointer
	if err := failure("make a menu", C.fz_ui_menu_new(C.uint64_t(id), &ref)); err != nil {
		return nil, 0, err
	}
	menus[id] = &openMenu{ref, ev}
	return ref, id, nil
}

func freeMenu(ref unsafe.Pointer, id uint64) {
	delete(menus, id)
	C.fz_ui_menu_free(ref)
}

// NewStatusItem puts an item in the menu bar. It has no picture until SetIcon.
func NewStatusItem(ev MenuEvents) (*StatusItem, error) {
	s := &StatusItem{}
	var err error
	if s.menu, s.id, err = newMenu(ev); err != nil {
		return nil, err
	}
	if err := failure("add a menu bar item", C.fz_ui_status_new(s.menu, &s.item)); err != nil {
		freeMenu(s.menu, s.id)
		return nil, err
	}
	return s, nil
}

// SetIcon changes the picture and the title assistive technology reads.
func (s *StatusItem) SetIcon(i Icon) error {
	if s.item == nil {
		return errors.New("cocoa: menu bar item is closed")
	}
	for _, p := range []struct {
		pix  []byte
		side int
	}{{i.Small, i.SmallSide}, {i.Large, i.LargeSide}} {
		if p.side <= 0 || p.side > 1024 || len(p.pix) != p.side*p.side*4 {
			return fmt.Errorf("cocoa: %d bytes for an icon %d pixels a side", len(p.pix), p.side)
		}
	}
	title := C.CString(i.Title)
	defer C.free(unsafe.Pointer(title))
	msg := C.fz_ui_status_icon(s.item, (*C.uint8_t)(unsafe.Pointer(&i.Small[0])), C.size_t(i.SmallSide),
		(*C.uint8_t)(unsafe.Pointer(&i.Large[0])), C.size_t(i.LargeSide), C.double(i.Points), title)
	runtime.KeepAlive(i)
	return failure("set the menu bar icon", msg)
}

// Cancel closes the menu at once if it is open, with nothing chosen.
func (s *StatusItem) Cancel() {
	if s.menu != nil {
		C.fz_ui_menu_cancel(s.menu)
	}
}

// Close takes the item out of the menu bar. Later calls do nothing.
func (s *StatusItem) Close() {
	if s.item == nil {
		return
	}
	freeMenu(s.menu, s.id)
	C.fz_ui_status_free(s.item)
	s.item, s.menu = nil, nil
}

//export fz_ui_go_menu_fill
func fz_ui_go_menu_fill(id, at C.uint64_t, own C.int) {
	m := menus[uint64(id)]
	if m == nil {
		return
	}
	for _, it := range m.ev.Fill(uint64(at), own != 0) {
		label := C.CString(it.Label)
		err := failure("add a menu item", C.fz_ui_menu_add(m.ref, C.int(it.ID), label, flag(it.Enabled), flag(it.Checked)))
		C.free(unsafe.Pointer(label))
		if err != nil {
			slog.Warn("cocoa: menu", "err", err)
		}
	}
}

//export fz_ui_go_menu_up
func fz_ui_go_menu_up(id C.uint64_t, up C.int) {
	if m := menus[uint64(id)]; m != nil {
		m.ev.Up(up != 0)
	}
}

//export fz_ui_go_menu_choose
func fz_ui_go_menu_choose(id C.uint64_t, tag, own C.int) {
	if m := menus[uint64(id)]; m != nil {
		m.ev.Choose(int(tag), own != 0)
	}
}

// filledMenu and chooseItem drive a menu that is never opened, for tests.
func filledMenu(ref unsafe.Pointer) int        { return int(C.fz_ui_menu_filled(ref)) }
func chooseItem(ref unsafe.Pointer, index int) { C.fz_ui_menu_choose(ref, C.int(index)) }
