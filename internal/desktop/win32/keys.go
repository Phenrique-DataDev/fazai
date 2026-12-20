package win32

import (
	"fmt"
	"strings"
)

// Virtual-key codes. The token vocabulary is the one the Wayland backend accepts (keymap.go),
// which is itself the Dive vocabulary shared with the macOS and Windows executors.
const (
	vkBack     = 0x08
	vkTab      = 0x09
	vkReturn   = 0x0D
	vkCapital  = 0x14
	vkEscape   = 0x1B
	vkSpace    = 0x20
	vkPrior    = 0x21
	vkNext     = 0x22
	vkEnd      = 0x23
	vkHome     = 0x24
	vkLeft     = 0x25
	vkUp       = 0x26
	vkRight    = 0x27
	vkDown     = 0x28
	vkInsert   = 0x2D
	vkDelete   = 0x2E
	vkLWin     = 0x5B
	vkRWin     = 0x5C
	vkF1       = 0x70
	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
)

var tokenVK = map[string]uint16{
	"backspace": vkBack, "tab": vkTab, "enter": vkReturn, "return": vkReturn,
	"shift": vkLShift, "lshift": vkLShift, "shiftleft": vkLShift, "rshift": vkRShift, "shiftright": vkRShift,
	"ctrl": vkLControl, "control": vkLControl, "lctrl": vkLControl, "controlleft": vkLControl,
	"rctrl": vkRControl, "controlright": vkRControl,
	"alt": vkLMenu, "option": vkLMenu, "lalt": vkLMenu, "altleft": vkLMenu, "ralt": vkRMenu, "altright": vkRMenu,
	"capslock": vkCapital, "escape": vkEscape, "esc": vkEscape, "space": vkSpace, "insert": vkInsert,
	"pageup": vkPrior, "pagedown": vkNext, "end": vkEnd, "home": vkHome,
	"left": vkLeft, "up": vkUp, "right": vkRight, "down": vkDown,
	"delete": vkDelete, "del": vkDelete,
	"cmd": vkLWin, "command": vkLWin, "meta": vkLWin, "super": vkLWin, "win": vkLWin,
	"lcmd": vkLWin, "metaleft": vkLWin, "rcmd": vkRWin, "metaright": vkRWin,
}

func init() {
	for i := 1; i <= 12; i++ {
		tokenVK[fmt.Sprintf("f%d", i)] = uint16(vkF1 + i - 1)
	}
}

// modifierVKs are released before typing and by ReleaseAll.
var modifierVKs = []uint16{vkLShift, vkRShift, vkLControl, vkRControl, vkLMenu, vkRMenu, vkLWin, vkRWin}

// keyVK maps a key token to its virtual-key code. Letters and digits map to themselves, which is
// layout independent: VK_A is the key the active layout calls A.
func keyVK(token string) (uint16, bool) {
	t := strings.ToLower(strings.TrimSpace(token))
	if vk, ok := tokenVK[t]; ok {
		return vk, true
	}
	if len(t) == 1 {
		switch c := t[0]; {
		case c >= 'a' && c <= 'z':
			return uint16(c - 'a' + 'A'), true
		case c >= '0' && c <= '9':
			return uint16(c), true
		}
	}
	return 0, false
}

// extendedVK marks keys whose scan code needs KEYEVENTF_EXTENDEDKEY, or apps that read scan codes
// see the numeric keypad versions (arrows become 2/4/6/8).
func extendedVK(vk uint16) bool {
	switch vk {
	case vkPrior, vkNext, vkEnd, vkHome, vkLeft, vkUp, vkRight, vkDown, vkInsert, vkDelete,
		vkRControl, vkRMenu, vkLWin, vkRWin:
		return true
	}
	return false
}

// normalize maps a virtual-desktop pixel to SendInput's 0..65535 absolute range over the whole
// virtual desktop (MOUSEEVENTF_VIRTUALDESK).
func normalize(v, origin, size int32) int32 {
	if size <= 1 {
		return 0
	}
	return int32((int64(v-origin)*65535 + int64(size-1)/2) / int64(size-1))
}
