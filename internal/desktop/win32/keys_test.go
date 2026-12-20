package win32

import "testing"

func TestKeyVK(t *testing.T) {
	for tok, want := range map[string]uint16{
		"a": 'A', "Z": 'Z', "7": '7', "enter": vkReturn, " Ctrl ": vkLControl, "rshift": vkRShift,
		"cmd": vkLWin, "win": vkLWin, "f1": vkF1, "f12": vkF1 + 11, "pagedown": vkNext, "esc": vkEscape,
	} {
		if got, ok := keyVK(tok); !ok || got != want {
			t.Errorf("keyVK(%q) = %#x, %v; want %#x", tok, got, ok, want)
		}
	}
	for _, tok := range []string{"", "f13", "ab", "é", "hyper"} {
		if _, ok := keyVK(tok); ok {
			t.Errorf("keyVK(%q) accepted", tok)
		}
	}
}

func TestExtendedVK(t *testing.T) {
	for _, vk := range []uint16{vkLeft, vkDelete, vkRMenu, vkLWin} {
		if !extendedVK(vk) {
			t.Errorf("%#x should be extended", vk)
		}
	}
	for _, vk := range []uint16{'A', vkReturn, vkLShift, vkLControl} {
		if extendedVK(vk) {
			t.Errorf("%#x should not be extended", vk)
		}
	}
}

func TestNormalize(t *testing.T) {
	cases := []struct{ v, origin, size, want int32 }{
		{0, 0, 1920, 0}, {1919, 0, 1920, 65535}, {-1920, -1920, 3840, 0}, {1919, -1920, 3840, 65535},
		{960, 0, 1921, 32768}, {5, 0, 1, 0},
	}
	for _, c := range cases {
		if got := normalize(c.v, c.origin, c.size); got != c.want {
			t.Errorf("normalize(%d, %d, %d) = %d, want %d", c.v, c.origin, c.size, got, c.want)
		}
	}
}
