package winhud

import (
	"fmt"
	"math"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
)

// displayStride separates displays in the HUD's device space. macOS lays displays out in points
// and each has its own pixel density, so no single pixel space covers them. The HUD only ever
// works within one display at a time: each gets its own stretch of pixels, the main one at the
// origin, and macLayout maps a rectangle back to where it is on the desktop.
const displayStride = 1 << 20

// maxDisplays keeps every device coordinate inside an int32.
const maxDisplays = 1 << 10

// macDisplay is one display in both spaces.
type macDisplay struct {
	dev     pxRect
	logical desktop.Rect // desktop points, y down from the main display's top left
	per     float64      // pixels a point
}

type macLayout []macDisplay

// layoutScreens turns AppKit's displays into the HUD's, with the area the capsule may hang in:
// clear of the menu bar, the Dock and the camera housing.
func layoutScreens(raw []cocoa.Screen) ([]screen, macLayout, error) {
	if len(raw) == 0 {
		return nil, nil, errNoScreen
	}
	if len(raw) > maxDisplays {
		return nil, nil, fmt.Errorf("winhud: %d displays", len(raw))
	}
	top := raw[0].Frame.H // AppKit measures up from the main display's bottom edge
	down := func(r cocoa.Rect) desktop.Rect { return desktop.Rect{X: r.X, Y: top - r.Y - r.H, W: r.W, H: r.H} }
	ss := make([]screen, len(raw))
	l := make(macLayout, len(raw))
	for i, s := range raw {
		w, h := math.Round(s.Frame.W*s.Scale), math.Round(s.Frame.H*s.Scale)
		if !(w >= 1 && h >= 1 && w < displayStride && h < displayStride) {
			return nil, nil, fmt.Errorf("winhud: display %q is %v at scale %v", s.Name, s.Frame, s.Scale)
		}
		sc, err := newScale(int(math.Round(baseDPI * s.Scale)))
		if err != nil {
			return nil, nil, err
		}
		x0 := i * displayStride
		dev := pxRect{x0, 0, x0 + int(w), int(h)}
		frame := down(s.Frame)
		l[i] = macDisplay{dev: dev, logical: frame, per: s.Scale}
		ss[i] = screen{
			d: display{
				Out: desktop.Output{Name: s.Name, Logical: frame, Scale: s.Scale, Focused: i == 0},
				Dev: dev, Sc: sc, Per: s.Scale,
			},
			work: workArea(dev, frame, down(s.Visible), s.Safe, s.Scale),
		}
	}
	return ss, l, nil
}

// workArea is the usable part of a display in device pixels, only whole ones. A visible area that
// makes no sense leaves the display less what the housing covers.
func workArea(dev pxRect, frame, visible desktop.Rect, safe cocoa.Insets, per float64) pxRect {
	in := func(r desktop.Rect) pxRect {
		return pxRect{
			dev.x0 + int(math.Ceil((r.X-frame.X)*per)), dev.y0 + int(math.Ceil((r.Y-frame.Y)*per)),
			dev.x0 + int(math.Floor((r.X+r.W-frame.X)*per)), dev.y0 + int(math.Floor((r.Y+r.H-frame.Y)*per)),
		}
	}
	clear := in(desktop.Rect{
		X: frame.X + max(safe.Left, 0), Y: frame.Y + max(safe.Top, 0),
		W: frame.W - max(safe.Left, 0) - max(safe.Right, 0), H: frame.H - max(safe.Top, 0) - max(safe.Bottom, 0),
	}).intersect(dev)
	if clear.empty() {
		clear = dev
	}
	if work := in(visible).intersect(clear); !work.empty() {
		return work
	}
	return clear
}

// points is where a w×h rectangle at device (x, y) is on the desktop, in points.
func (l macLayout) points(x, y, w, h int) (cocoa.Rect, error) {
	i := int(floorDiv(int64(x), displayStride))
	if i < 0 || i >= len(l) {
		return cocoa.Rect{}, fmt.Errorf("winhud: device pixel %d,%d is on no display", x, y)
	}
	d := l[i]
	return cocoa.Rect{
		X: d.logical.X + float64(x-d.dev.x0)/d.per, Y: d.logical.Y + float64(y-d.dev.y0)/d.per,
		W: float64(w) / d.per, H: float64(h) / d.per,
	}, nil
}

// slowestFPS is the lowest top refresh rate of the displays, for how long a frame may take.
func slowestFPS(raw []cocoa.Screen) int {
	fps := defaultFPS
	for _, s := range raw {
		if s.FPS > 0 {
			fps = min(fps, s.FPS)
		}
	}
	return fps
}
