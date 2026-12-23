//go:build darwin && cgo

package cocoa

import (
	"slices"
	"testing"
)

// The menu is filled and chosen from without ever opening it, and no item is put in the menu bar.
func TestMenu(t *testing.T) {
	items := []MenuItem{
		{ID: 3, Label: "Nova conversa", Enabled: true},
		{ID: 5, Label: "Yolo mode", Enabled: true, Checked: true},
		{ID: 6, Label: "Pause"},
	}
	var chosen []int
	var filled, empty, live int
	var failed error
	onMain(func() {
		ref, id, err := newMenu(MenuEvents{
			Fill:   func(uint64, bool) []MenuItem { return items },
			Up:     func(bool) { t.Error("a menu that never opened says it did") },
			Choose: func(id int, _ bool) { chosen = append(chosen, id) },
		})
		if err != nil {
			failed = err
			return
		}
		filled = filledMenu(ref)
		chooseItem(ref, 1)
		chooseItem(ref, 2) // disabled
		chooseItem(ref, 0)
		items = nil
		empty = filledMenu(ref)
		freeMenu(ref, id)
		live = len(menus)
	})
	if failed != nil {
		t.Fatal(failed)
	}
	if filled != 3 || empty != 0 || live != 0 {
		t.Errorf("filled %d items, then %d, and %d menus are left", filled, empty, live)
	}
	if !slices.Equal(chosen, []int{5, 3}) {
		t.Errorf("chose %v", chosen)
	}
}

func TestMenuNeedsEveryCallback(t *testing.T) {
	onMain(func() {
		if _, err := NewStatusItem(MenuEvents{}); err == nil {
			t.Error("a menu bar item without callbacks was made")
		}
	})
}
