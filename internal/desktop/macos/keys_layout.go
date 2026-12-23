package macos

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Virtual key codes (HIToolbox/Events.h). They name positions on the keyboard, not characters.
const (
	keyReturn       = 0x24
	keyTab          = 0x30
	keyLeftCommand  = 0x37
	keyLeftShift    = 0x38
	keyLeftOption   = 0x3A
	keyLeftControl  = 0x3B
	keyRightCommand = 0x36
	keyRightShift   = 0x3C
	keyRightOption  = 0x3D
	keyRightControl = 0x3E
)

// Event flags (CGEventTypes.h, IOLLEvent.h).
const (
	flagShift   = 0x020000
	flagControl = 0x040000
	flagOption  = 0x080000
	flagCommand = 0x100000
)

// keyModifiers are the modifiers a chord may hold and the flags each one sets: the bit for the
// modifier and the one for its side.
var keyModifiers = map[uint16]uint64{
	keyLeftCommand: flagCommand | 0x08, keyRightCommand: flagCommand | 0x10,
	keyLeftShift: flagShift | 0x02, keyRightShift: flagShift | 0x04,
	keyLeftOption: flagOption | 0x20, keyRightOption: flagOption | 0x40,
	keyLeftControl: flagControl | 0x01, keyRightControl: flagControl | 0x2000,
}

// keyFlags are the event flags while the given keys are held.
func keyFlags(held []uint16) uint64 {
	var flags uint64
	for _, k := range held {
		flags |= keyModifiers[k]
	}
	return flags
}

// keyNames are the tokens that mean the same key on every layout, the vocabulary of the other
// backends. Super and its synonyms are Command. Insert is Help, the key in its place on a Mac.
// Caps Lock is left out: macOS doesn't toggle it for synthetic events.
var keyNames = map[string]uint16{
	"backspace": 0x33, "tab": keyTab, "enter": keyReturn, "return": keyReturn,
	"escape": 0x35, "esc": 0x35, "space": 0x31, "insert": 0x72, "delete": 0x75, "del": 0x75,
	"pageup": 0x74, "pagedown": 0x79, "home": 0x73, "end": 0x77,
	"left": 0x7B, "right": 0x7C, "down": 0x7D, "up": 0x7E,
	"f1": 0x7A, "f2": 0x78, "f3": 0x63, "f4": 0x76, "f5": 0x60, "f6": 0x61,
	"f7": 0x62, "f8": 0x64, "f9": 0x65, "f10": 0x6D, "f11": 0x67, "f12": 0x6F,
	"shift": keyLeftShift, "lshift": keyLeftShift, "shiftleft": keyLeftShift,
	"rshift": keyRightShift, "shiftright": keyRightShift,
	"ctrl": keyLeftControl, "control": keyLeftControl, "lctrl": keyLeftControl, "controlleft": keyLeftControl,
	"rctrl": keyRightControl, "controlright": keyRightControl,
	"alt": keyLeftOption, "option": keyLeftOption, "lalt": keyLeftOption, "altleft": keyLeftOption,
	"ralt": keyRightOption, "altright": keyRightOption,
	"super": keyLeftCommand, "cmd": keyLeftCommand, "command": keyLeftCommand, "meta": keyLeftCommand,
	"win": keyLeftCommand, "lcmd": keyLeftCommand, "metaleft": keyLeftCommand,
	"rcmd": keyRightCommand, "metaright": keyRightCommand,
}

// keyPunct is the punctuation the other backends take as a key token.
const keyPunct = "`-=[]\\;',./"

const (
	keyLayerPlain   = 0 // nothing else held
	keyLayerCommand = 1 // Command held: some layouts, like Dvorak - QWERTY ⌘, change with it
	keyLayers       = 2

	keyExtraShift  = 1 << 0
	keyExtraOption = 1 << 1
	keyExtras      = 4

	keyCodes = 128
)

// keyTable is what the current layout types: the UTF-16 unit for each layer, extra modifiers and
// key code; 0 where a key types nothing, a dead key, or more than one unit.
type keyTable [keyLayers][keyExtras][keyCodes]uint16

// keyOnMainBlock reports whether a key is part of the main block. The keypad types digits and
// punctuation too, but apps treat its keys differently. 0x5D and 0x5E are extra keys of Japanese
// and Brazilian keyboards: ABNT2 has its slash on 0x5E.
func keyOnMainBlock(code uint16) bool { return (code < 0x41 || code > 0x5C) && code != 0x5F }

// find returns the key that types c on a layer with the fewest extra modifiers.
func (t *keyTable) find(layer int, c rune) (code uint16, extra int, ok bool) {
	for extra := range keyExtras {
		for code := range uint16(keyCodes) {
			if rune(t[layer][extra][code]) == c && keyOnMainBlock(code) {
				return code, extra, true
			}
		}
	}
	return 0, 0, false
}

// keyChord resolves key tokens to the key codes to press, in order. A character is looked up in
// the layout as it is with the chord's Command held or not, then in the other layer: a Cyrillic
// layout has its Latin letters only under Command. Modifiers the character needs are added; a key
// already in the chord is pressed once. layout is only called when a character needs it.
func keyChord(keys []string, layout func() (*keyTable, error)) ([]uint16, error) {
	if len(keys) == 0 {
		return nil, errors.New("macos: no keys")
	}
	tokens := make([]string, len(keys))
	layer := keyLayerPlain
	for i, k := range keys {
		tokens[i] = strings.ToLower(strings.TrimSpace(k))
		if c := keyNames[tokens[i]]; c == keyLeftCommand || c == keyRightCommand {
			layer = keyLayerCommand
		}
	}
	var codes []uint16
	add := func(code uint16) {
		if !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	// A modifier the user named counts on either side.
	addModifier := func(left, right uint16) {
		if !slices.Contains(codes, right) {
			add(left)
		}
	}
	var table *keyTable
	for i, t := range tokens {
		if code, ok := keyNames[t]; ok {
			add(code)
			continue
		}
		if len(t) != 1 || (t[0] < 'a' || t[0] > 'z') && (t[0] < '0' || t[0] > '9') && !strings.Contains(keyPunct, t) {
			return nil, fmt.Errorf("macos: unknown key %q", keys[i])
		}
		if table == nil {
			var err error
			if table, err = layout(); err != nil {
				return nil, err
			}
		}
		code, extra, ok := table.find(layer, rune(t[0]))
		if !ok {
			code, extra, ok = table.find(keyLayers-1-layer, rune(t[0]))
		}
		if !ok {
			return nil, fmt.Errorf("macos: the current keyboard layout has no key for %q", keys[i])
		}
		if extra&keyExtraOption != 0 {
			addModifier(keyLeftOption, keyRightOption)
		}
		if extra&keyExtraShift != 0 {
			addModifier(keyLeftShift, keyRightShift)
		}
		add(code)
	}
	return codes, nil
}
