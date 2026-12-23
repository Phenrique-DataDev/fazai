package macos

import (
	"errors"
	"slices"
	"testing"
)

func TestKeyChord(t *testing.T) {
	abnt2 := func() (*keyTable, error) { return inputABNT2(), nil }
	// Latin letters only under Command, digits need Shift, a different key under Command.
	odd := &keyTable{}
	odd[keyLayerCommand][0][0x08] = 'c'
	odd[keyLayerPlain][keyExtraShift][0x12] = '1'
	odd[keyLayerPlain][keyExtraOption|keyExtraShift][0x21] = '['
	odd[keyLayerPlain][0][0x2C] = 'z'
	odd[keyLayerCommand][0][0x06] = 'z'
	other := func() (*keyTable, error) { return odd, nil }

	for _, tt := range []struct {
		name   string
		keys   []string
		layout func() (*keyTable, error)
		want   []uint16
	}{
		{"super is command", []string{"super", "c"}, abnt2, []uint16{keyLeftCommand, 0x08}},
		{"case and spaces", []string{" Ctrl", "SHIFT", "T"}, abnt2, []uint16{keyLeftControl, keyLeftShift, 0x11}},
		{"abnt2 slash", []string{"cmd", "/"}, abnt2, []uint16{keyLeftCommand, 0x5E}},
		{"abnt2 bracket", []string{"cmd", "["}, abnt2, []uint16{keyLeftCommand, 0x1E}},
		{"abnt2 semicolon", []string{";"}, abnt2, []uint16{0x2C}},
		{"named key", []string{"alt", "pagedown"}, nil, []uint16{keyLeftOption, 0x79}},
		{"repeated key", []string{"ctrl", "control", "a"}, abnt2, []uint16{keyLeftControl, 0x00}},
		{"latin letter on a cyrillic layout", []string{"ctrl", "c"}, other, []uint16{keyLeftControl, 0x08}},
		{"needs shift", []string{"cmd", "1"}, other, []uint16{keyLeftCommand, keyLeftShift, 0x12}},
		{"shift already there", []string{"rshift", "1"}, other, []uint16{keyRightShift, 0x12}},
		{"needs shift and option", []string{"["}, other, []uint16{keyLeftOption, keyLeftShift, 0x21}},
		{"plain layer", []string{"z"}, other, []uint16{0x2C}},
		{"command layer", []string{"z", "cmd"}, other, []uint16{0x06, keyLeftCommand}},
	} {
		got, err := keyChord(tt.keys, tt.layout)
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %#x, %v; want %#x", tt.name, got, err, tt.want)
		}
	}
	boom := errors.New("no layout")
	for _, tt := range []struct {
		name   string
		keys   []string
		layout func() (*keyTable, error)
	}{
		{"nothing", nil, abnt2},
		{"unknown", []string{"hyper"}, abnt2},
		{"not a token", []string{"ç"}, abnt2},
		{"empty", []string{""}, abnt2},
		{"keypad only", []string{"."}, abnt2},
		{"not on the layout", []string{"'"}, abnt2},
		{"layout unreadable", []string{"a"}, func() (*keyTable, error) { return nil, boom }},
	} {
		if got, err := keyChord(tt.keys, tt.layout); err == nil {
			t.Errorf("%s: accepted as %#x", tt.name, got)
		}
	}
}

func TestKeyNamesCoverTheContract(t *testing.T) {
	for _, k := range []string{"ctrl", "shift", "alt", "super", "enter", "tab", "esc", "backspace", "delete", "space",
		"up", "down", "left", "right", "home", "end", "pageup", "pagedown", "insert",
		"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11", "f12"} {
		if _, ok := keyNames[k]; !ok {
			t.Errorf("%q has no key", k)
		}
	}
}

func TestInputChordFlags(t *testing.T) {
	cmd, shift := keyModifiers[keyLeftCommand], keyModifiers[keyLeftShift]
	want := []inputEvent{
		{kind: inputKey, key: keyLeftCommand, down: true, flags: cmd},
		{kind: inputKey, key: keyLeftShift, down: true, flags: cmd | shift},
		{kind: inputKey, key: 0x06, down: true, flags: cmd | shift},
		{kind: inputKey, key: 0x06, flags: cmd | shift},
		{kind: inputKey, key: keyLeftShift, flags: cmd},
		{kind: inputKey, key: keyLeftCommand},
	}
	if got := inputChord([]uint16{keyLeftCommand, keyLeftShift, 0x06}); !slices.EqualFunc(got, want, inputSame) {
		t.Errorf("got %+v", got)
	}
}
