package winhud

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

func TestLayoutScreens(t *testing.T) {
	raw := []cocoa.Screen{
		// A notched laptop: 38 points of menu bar, 32 of them beside the camera housing.
		{Name: "a", Frame: cocoa.Rect{W: 1512, H: 982}, Visible: cocoa.Rect{Y: 80, W: 1512, H: 864}, Safe: cocoa.Insets{Top: 32}, Scale: 2, FPS: 120},
		// A plain display to its left, taller, with its bottom edges level.
		{Name: "b", Frame: cocoa.Rect{X: -1920, W: 1920, H: 1080}, Visible: cocoa.Rect{X: -1920, W: 1920, H: 1055}, Scale: 1, FPS: 30},
	}
	ss, l, err := layoutScreens(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ss[0].d.Dev, (pxRect{0, 0, 3024, 1964}); got != want {
		t.Errorf("main display at %v, want %v", got, want)
	}
	if got, want := ss[0].work, (pxRect{0, 76, 3024, 1804}); got != want {
		t.Errorf("main work area %v, want %v", got, want)
	}
	if got, want := ss[1].d.Out.Logical, (desktop.Rect{X: -1920, Y: -98, W: 1920, H: 1080}); got != want {
		t.Errorf("second display is %v on the desktop, want %v", got, want)
	}
	if ss[0].d.Sc.dpi != 192 || ss[1].d.Sc.dpi != 96 || ss[0].d.Per != 2 || ss[1].d.Per != 1 {
		t.Errorf("scales %v and %v", ss[0].d, ss[1].d)
	}
	if ss[0].d.Dev.x1 > ss[1].d.Dev.x0 {
		t.Error("the displays share device pixels")
	}
	if main, err := hudScreen(ss); err != nil || main.d.Out.Name != "a" {
		t.Errorf("the HUD hangs on %q, %v", main.d.Out.Name, err)
	}
	at, err := l.points(ss[1].d.Dev.x0+100, 200, 50, 20)
	if err != nil || at != (cocoa.Rect{X: -1820, Y: 102, W: 50, H: 20}) {
		t.Errorf("points on the second display: %v, %v", at, err)
	}
	at, err = l.points(100, 200, 50, 20)
	if err != nil || at != (cocoa.Rect{X: 50, Y: 100, W: 25, H: 10}) {
		t.Errorf("points on the main display: %v, %v", at, err)
	}
	for _, x := range []int{-1, 2 * displayStride} {
		if at, err := l.points(x, 0, 1, 1); err == nil {
			t.Errorf("pixel %d is on no display but maps to %v", x, at)
		}
	}
	if fps := slowestFPS(raw); fps != 30 {
		t.Errorf("slowest refresh %d", fps)
	}
}

func TestWorkAreaAvoidsHousing(t *testing.T) {
	// With the menu bar hidden the visible area reaches under the housing.
	s := cocoa.Screen{Name: "a", Frame: cocoa.Rect{W: 1512, H: 982}, Visible: cocoa.Rect{W: 1512, H: 982}, Safe: cocoa.Insets{Top: 32}, Scale: 2}
	ss, _, err := layoutScreens([]cocoa.Screen{s})
	if err != nil {
		t.Fatal(err)
	}
	if ss[0].work.y0 != 64 {
		t.Errorf("work area %v goes under the camera housing", ss[0].work)
	}
	// A visible area that is nowhere on the display is no reason to hide the HUD.
	s.Visible = cocoa.Rect{X: 5000, W: 10, H: 10}
	if ss, _, err = layoutScreens([]cocoa.Screen{s}); err != nil || ss[0].work != (pxRect{0, 64, 3024, 1964}) {
		t.Errorf("work area %v, %v", ss[0].work, err)
	}
}

func TestLayoutRefusesOddDisplays(t *testing.T) {
	if _, _, err := layoutScreens(nil); err == nil {
		t.Error("no display was accepted")
	}
	for name, s := range map[string]cocoa.Screen{
		"empty":     {Name: "a", Scale: 2},
		"no scale":  {Name: "a", Frame: cocoa.Rect{W: 100, H: 100}},
		"too large": {Name: "a", Frame: cocoa.Rect{W: displayStride, H: 100}, Scale: 1},
		"too dense": {Name: "a", Frame: cocoa.Rect{W: 100, H: 100}, Scale: 9},
	} {
		if _, _, err := layoutScreens([]cocoa.Screen{s}); err == nil {
			t.Errorf("%s display accepted", name)
		}
	}
}
