//go:build darwin && cgo

package macos

import (
	"os"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop/macos/cgtest"
)

// The conversion keeps rows, columns and channels where they are, honours the source's padding,
// and makes everything opaque.
func TestDrawImage(t *testing.T) {
	const w, h, stride = 5, 3, 5*4 + 12
	src := make([]byte, stride*h)
	for y := range h {
		for x := range w {
			copy(src[y*stride+4*x:], []byte{byte(10 * x), byte(100 * y), byte(200 + x + y), 0xff}) // B G R A
		}
	}
	copy(src[4:], []byte{0, 0, 0, 0}) // a transparent pixel, as in a window's corner
	img := cgtest.BGRA(src, w, h, stride)
	defer releaseImage(img)
	out, err := drawImage(img, w, h)
	if err != nil {
		t.Fatal(err)
	}
	for y := range h {
		for x := range w {
			got := out.RGBAAt(x, y)
			if got.A != 0xff {
				t.Fatalf("(%d,%d) is not opaque: %v", x, y, got)
			}
			if x == 1 && y == 0 {
				continue
			}
			if got.R != byte(200+x+y) || got.G != byte(100*y) || got.B != byte(10*x) {
				t.Fatalf("(%d,%d) = %v", x, y, got)
			}
		}
	}
	for _, s := range [][2]int{{w + 1, h}, {w, h - 1}, {h, w}, {0, h}} {
		if _, err := drawImage(img, s[0], s[1]); err == nil {
			t.Errorf("accepted %v", s)
		}
	}
	if _, err := drawImage(0, w, h); err == nil {
		t.Error("accepted no image")
	}
}

// These ask macOS for facts only: nothing is captured, prompted for or read from another app.
func TestPassiveQueries(t *testing.T) {
	n := nativeDesktop{}
	t.Logf("session %+v, permissions %+v", n.session(), CheckPermissions())
	if a := n.app(os.Getpid()); a.path == "" {
		t.Errorf("own process: %+v", a)
	}
	if a := n.app(-1); a != (appInfo{}) {
		t.Errorf("no process: %+v", a)
	}
	ds, err := n.displays()
	if err != nil {
		t.Skipf("no window server: %v", err)
	}
	outs := layout(ds, nil)
	if len(ds) > 0 && len(outs) == 0 {
		t.Fatalf("no usable output in %+v", ds)
	}
	for _, o := range outs {
		t.Logf("%s: %+v scale %g, %dx%d pixels", o.Name, o.Logical, o.Scale, o.w, o.h)
	}
	if in, cp := ProbeCapabilities(ctxBG); in == nil && cp == nil {
		t.Log("input and capture are allowed")
	} else {
		t.Logf("input: %v; capture: %v", in, cp)
	}
	t.Logf("accessibility: %v", ProbeAccessibility(ctxBG))
}
