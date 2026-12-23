package ax

import (
	"errors"
	"math"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Window tells which window of an application is meant, as the window list describes it. macOS has
// no public way from a window's number to its accessibility element, so the element is found by
// place and title.
type Window struct {
	PID    int
	Title  string       // "" when unknown: without the Screen Recording permission macOS hides it
	Bounds desktop.Rect // global points
	Front  bool         // the list says it is the application's front window
	Hidden bool         // it is not on screen: minimized, on another Space or a background tab
}

// axWindow is one of an application's windows as Accessibility lists it.
type axWindow[E comparable] struct {
	el            E
	title         string
	bounds        desktop.Rect
	minimized     bool
	focused, main bool
}

var (
	errNoWindow = errors.New("Accessibility doesn't list this window; it may be on another Space or be a background tab")
	errWhich    = errors.New("the application has several windows in the same place with the same title, and fazai can't tell them apart")
)

// sameRect allows a point of rounding on each side.
func sameRect(a, b desktop.Rect) bool {
	near := func(x, y float64) bool { return math.Abs(x-y) <= 1 }
	return near(a.X, b.X) && near(a.Y, b.Y) && near(a.W, b.W) && near(a.H, b.H)
}

// sameTitle accepts what some applications append for Accessibility ("Page - Google Chrome").
func sameTitle(ax, listed string) bool {
	return ax == listed || (listed != "" && strings.HasPrefix(ax, listed))
}

// matchWindow returns the index of the one window want describes, or an error when none or more
// than one fits: acting on the wrong window is worse than not acting. A window that is not on screen
// needs its title to agree even when it is the only one: Accessibility may not list it, and the one
// in its place is then another (two full-size windows on two Spaces, or two tabs).
func matchWindow[E comparable](ws []axWindow[E], want Window) (int, error) {
	var fit []int
	for i, w := range ws {
		if sameRect(w.bounds, want.Bounds) && (!want.Hidden || sameTitle(w.title, want.Title)) {
			fit = append(fit, i)
		}
	}
	keep := func(ok func(axWindow[E]) bool) {
		var out []int
		for _, i := range fit {
			if ok(ws[i]) {
				out = append(out, i)
			}
		}
		if len(out) > 0 {
			fit = out
		}
	}
	if len(fit) > 1 && want.Title != "" {
		keep(func(w axWindow[E]) bool { return sameTitle(w.title, want.Title) })
	}
	if len(fit) > 1 && want.Title != "" {
		keep(func(w axWindow[E]) bool { return w.title == want.Title })
	}
	if len(fit) > 1 && want.Front {
		keep(func(w axWindow[E]) bool { return w.focused })
	}
	switch len(fit) {
	case 0:
		return -1, errNoWindow
	case 1:
		return fit[0], nil
	}
	return -1, errWhich
}
