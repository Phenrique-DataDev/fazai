//go:build !windows

package window

import "testing"

func TestFitSize(t *testing.T) {
	open := monitorSize{}
	for _, c := range []struct {
		name string
		want monitorSize
		mons []monitorSize
		w, h int
	}{
		{"no monitors", open, nil, openW, openH},
		{"roomy", open, []monitorSize{{2560, 1440}}, openW, openH},
		{"exactly fits with margin", open, []monitorSize{{openW + screenMargin, openH + screenMargin}}, openW, openH},
		{"one px short", open, []monitorSize{{openW + screenMargin - 1, openH + screenMargin - 1}}, openW - 1, openH - 1},
		{"800x500", open, []monitorSize{{800, 500}}, 752, 452},
		{"smallest per axis", open, []monitorSize{{2560, 600}, {700, 1440}}, 652, 552},
		{"tiny, below 640x400", open, []monitorSize{{480, 320}}, 432, 272},
		{"too small to spare a margin", open, []monitorSize{{90, 60}}, 90, 60},
		{"sizeless monitors ignored", open, []monitorSize{{0, 0}, {-5, 900}, {800, 500}}, 752, 452},

		// Remaps keep the user's size, still capped by the screens.
		{"user made it smaller", monitorSize{480, 320}, []monitorSize{{2560, 1440}}, 480, 320},
		{"user made it larger", monitorSize{1800, 1000}, []monitorSize{{2560, 1440}}, 1800, 1000},
		{"larger than a screen now", monitorSize{1800, 1000}, []monitorSize{{1280, 800}}, 1232, 752},
		{"half a size means the open size", monitorSize{500, 0}, []monitorSize{{2560, 1440}}, openW, openH},
	} {
		w, h := fitSize(c.want, c.mons)
		if w != c.w || h != c.h {
			t.Errorf("%s: fitSize(%v, %v) = %dx%d, want %dx%d", c.name, c.want, c.mons, w, h, c.w, c.h)
		}
	}
}
