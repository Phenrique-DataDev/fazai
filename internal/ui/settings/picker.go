//go:build linux

package settings

import (
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
)

// pickerPageSize bounds the model rows that exist at once, however large the returned
// catalog is. The CLI-default row is separate and always exists.
const pickerPageSize = 8

// pickerPageSlice is one clamped page of a filtered catalog: page and pages are zero-based
// internally, start is inclusive and end exclusive.
type pickerPageSlice struct {
	page  int
	pages int
	start int
	end   int
}

// pickerSlice clamps page into the pages needed for total rows. An empty catalog still has
// one empty page, so the controls never show a zero denominator.
func pickerSlice(total, page int) pickerPageSlice {
	pages := (total + pickerPageSize - 1) / pickerPageSize
	if pages < 1 {
		pages = 1
	}
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	start := page * pickerPageSize
	end := start + pickerPageSize
	if end > total {
		end = total
	}
	return pickerPageSlice{page: page, pages: pages, start: start, end: end}
}

// pickerSelectionPage is the page containing id in models, or -1 when the selection is the
// CLI default or absent. IDs, never row positions, carry the selection across paging.
func pickerSelectionPage(models []core.ModelInfo, id string) int {
	if id == "" {
		return -1
	}
	for i, m := range models {
		if m.ID == id {
			return i / pickerPageSize
		}
	}
	return -1
}

// pickerKey is a key the picker handles itself. Modified chords stay unknown so GTK keeps
// its usual meaning; Enter and Space are never here because buttons activate natively.
type pickerKey int

const (
	pickerKeyUnknown pickerKey = iota
	pickerKeyUp
	pickerKeyDown
	pickerKeyHome
	pickerKeyEnd
	pickerKeyPageUp
	pickerKeyPageDown
)

func pickerKeyOf(keyval uint, mods gdk.ModifierType) pickerKey {
	if mods != 0 {
		return pickerKeyUnknown
	}
	switch keyval {
	case gdk.KEY_Up, gdk.KEY_KP_Up:
		return pickerKeyUp
	case gdk.KEY_Down, gdk.KEY_KP_Down:
		return pickerKeyDown
	case gdk.KEY_Home, gdk.KEY_KP_Home:
		return pickerKeyHome
	case gdk.KEY_End, gdk.KEY_KP_End:
		return pickerKeyEnd
	case gdk.KEY_Page_Up, gdk.KEY_KP_Page_Up:
		return pickerKeyPageUp
	case gdk.KEY_Page_Down, gdk.KEY_KP_Page_Down:
		return pickerKeyPageDown
	}
	return pickerKeyUnknown
}
