package winhud

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

const (
	// DefaultShortcut opens the prompt from anywhere.
	DefaultShortcut = "ctrl+alt+space"
	// NoShortcut turns it off.
	NoShortcut = "off"
)

// hotKeyOps is a cocoa.HotKey.
type hotKeyOps interface{ Close() error }

// macModifiers are the modifier names the input tools use, and macOS's own names for them.
var macModifiers = map[string]uint32{
	"ctrl": cocoa.ModControl, "control": cocoa.ModControl,
	"alt": cocoa.ModOption, "option": cocoa.ModOption,
	"super": cocoa.ModCommand, "cmd": cocoa.ModCommand, "command": cocoa.ModCommand,
	"shift": cocoa.ModShift,
}

// macKeys are the virtual codes of HIToolbox/Events.h. A code is a place on the keyboard, named
// after a US one: on another layout a letter's shortcut is the key where the US has it.
var macKeys = map[string]uint32{
	"a": 0x00, "s": 0x01, "d": 0x02, "f": 0x03, "h": 0x04, "g": 0x05, "z": 0x06, "x": 0x07, "c": 0x08, "v": 0x09,
	"b": 0x0b, "q": 0x0c, "w": 0x0d, "e": 0x0e, "r": 0x0f, "y": 0x10, "t": 0x11, "1": 0x12, "2": 0x13, "3": 0x14,
	"4": 0x15, "6": 0x16, "5": 0x17, "9": 0x19, "7": 0x1a, "8": 0x1c, "0": 0x1d, "o": 0x1f, "u": 0x20, "i": 0x22,
	"p": 0x23, "l": 0x25, "j": 0x26, "k": 0x28, "n": 0x2d, "m": 0x2e, "enter": 0x24, "tab": 0x30, "space": 0x31,
	"home": 0x73, "pageup": 0x74, "end": 0x77, "pagedown": 0x79,
	"f1": 0x7a, "f2": 0x78, "f3": 0x63, "f4": 0x76, "f5": 0x60, "f6": 0x61, "f7": 0x62, "f8": 0x64, "f9": 0x65,
	"f10": 0x6d, "f11": 0x67, "f12": 0x6f, "f13": 0x69, "f14": 0x6b, "f15": 0x71, "f16": 0x6a, "f17": 0x40,
	"f18": 0x4f, "f19": 0x50, "f20": 0x5a,
}

// parseShortcut reads a chord such as "ctrl+alt+space". It needs Control, Option or Command, so
// that no key typed on its own is ever taken from the app in front.
func parseShortcut(s string) (cocoa.Key, error) {
	var k cocoa.Key
	parts := strings.Split(strings.ToLower(s), "+")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if i < len(parts)-1 {
			mod, ok := macModifiers[p]
			if !ok || k.Mods&mod != 0 {
				return cocoa.Key{}, fmt.Errorf("winhud: shortcut %q: %q is not a modifier or is there twice", s, p)
			}
			k.Mods |= mod
			continue
		}
		code, ok := macKeys[p]
		if !ok {
			return cocoa.Key{}, fmt.Errorf("winhud: shortcut %q: no key %q", s, p)
		}
		k.Code = code
	}
	if k.Mods&^cocoa.ModShift == 0 {
		return cocoa.Key{}, fmt.Errorf("winhud: shortcut %q needs Control, Option or Command", s)
	}
	return k, nil
}

// startShortcut takes the shortcut that opens the prompt. Without it the menu bar item and
// "fazai ctl" still do, so a failure is only logged.
func (h *HUD) startShortcut() {
	name := h.opts.Shortcut
	if name == NoShortcut {
		return
	}
	if name == "" {
		name = DefaultShortcut
	}
	k, err := parseShortcut(name)
	if err == nil {
		if h.host.shortcutTaken(k) {
			// Both would act on it: macOS keeps its own.
			slog.Warn("winhud: macOS uses this shortcut too; change one of them", "keys", name)
		}
		h.hotKey, err = h.host.newHotKey(k, h.pressed)
	}
	if err != nil {
		h.hotKey = nil
		slog.Warn("winhud: no shortcut to type a request", "keys", name, "err", err)
	}
}

// pressed is the shortcut. It opens the prompt or closes an open one.
func (h *HUD) pressed(at uint64, own bool) {
	if !h.fromUser(at, own) {
		return
	}
	h.later("toggle the prompt", func() {
		if h.prompt.isOpen() {
			h.prompt.close()
		} else {
			h.prompt.open()
		}
	})
}

// fromUser reports input that is the user's: not injected by fazai, not from before the last
// guard edge, and with no guard now. Main thread, once the loop exists.
func (h *HUD) fromUser(at uint64, own bool) bool {
	if own {
		return false
	}
	h.loop.checkGuard()
	return h.ov.inputAllowed() && at > h.loop.inputSince
}

// later runs fn in the next pass.
func (h *HUD) later(what string, fn func()) {
	if err := h.q.post(fn); err != nil {
		slog.Debug("winhud: too late", "to", what, "err", err)
	}
}

// macPageKeys are the paging shortcuts as macOS takes them.
var macPageKeys = [pageKeys]cocoa.Key{
	pageKeyPrevious: {Code: macKeys["pageup"], Mods: cocoa.ModControl | cocoa.ModOption},
	pageKeyNext:     {Code: macKeys["pagedown"], Mods: cocoa.ModControl | cocoa.ModOption},
}

var _ pageKeyOps = (*macPanel)(nil)

func (m *macPanel) registerPageKey(k pageKey) error {
	if m.in == nil {
		return errors.New("winhud: this panel takes no input")
	}
	if k >= pageKeys {
		return fmt.Errorf("winhud: no paging shortcut %d", k)
	}
	if m.keys[k] != nil {
		return nil
	}
	key, err := m.plat.host.newHotKey(macPageKeys[k], func(at uint64, own bool) {
		if own || m.in == nil {
			return
		}
		m.in(pointerPageKey, int(k), 0, uint32(at))
		m.plat.host.signal()
	})
	if err != nil {
		return err
	}
	m.keys[k] = key
	return nil
}

func (m *macPanel) unregisterPageKey(k pageKey) error {
	if k >= pageKeys || m.keys[k] == nil {
		return nil
	}
	if err := m.keys[k].Close(); err != nil {
		return err
	}
	m.keys[k] = nil
	return nil
}
