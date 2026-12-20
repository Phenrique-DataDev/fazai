//go:build !windows

package uitest

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// OutputEnv is the private multi-output session that internal/ui/testdata/live-outputs.sh
// hands a live test.
type OutputEnv struct {
	Dir      string                    // FAZAI_LIVE_DIR: write PNGs as <scene>.<output>.png
	SwaySock string                    // SWAYSOCK of the private sway, for hotplug via swaymsg
	Focus    string                    // FAZAI_LIVE_OUTPUT: the focused output
	Layout   map[string]desktop.Output // FAZAI_LIVE_LAYOUT
}

// Names returns the layout's output names, sorted.
func (e OutputEnv) Names() []string { return slices.Sorted(maps.Keys(e.Layout)) }

// RequireLiveOutputs fails the test unless it runs inside the private compositor (see
// RequirePrivateWayland) with a valid live-outputs.sh environment, checked before the
// test does anything else.
func RequireLiveOutputs(t testing.TB) OutputEnv {
	t.Helper()
	RequirePrivateWayland(t)
	e, err := LiveOutputs()
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// RequireNiriOutputs is RequireLiveOutputs for the private nested-niri session
// (live-niri.sh): NIRI_SOCKET takes the place of SWAYSOCK.
func RequireNiriOutputs(t testing.TB) OutputEnv {
	t.Helper()
	RequirePrivateWayland(t)
	e, err := liveOutputsFor("NIRI_SOCKET")
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// LiveOutputs reads the live-outputs.sh environment. FAZAI_LIVE_DIR must be the session's
// own captures dir beside the private runtime dir, and SWAYSOCK the private sway's socket
// directly inside that runtime, both real and owned by this user. Call it after
// PrivateWayland, which vets XDG_RUNTIME_DIR itself.
func LiveOutputs() (OutputEnv, error) { return liveOutputsFor("SWAYSOCK") }

// liveOutputsFor vets the shared private-session environment: FAZAI_LIVE_DIR is the
// session's own captures dir beside the private runtime dir, and the compositor's IPC
// socket named by socketEnv sits directly inside that runtime, real and owned by this
// user. The sway harness additionally exports it as OutputEnv.SwaySock.
func liveOutputsFor(socketEnv string) (OutputEnv, error) {
	e := OutputEnv{Dir: os.Getenv("FAZAI_LIVE_DIR"), Focus: os.Getenv("FAZAI_LIVE_OUTPUT")}
	xdg := os.Getenv("XDG_RUNTIME_DIR")
	if xdg == "" || filepath.Clean(xdg) != xdg || !filepath.IsAbs(xdg) {
		return e, fmt.Errorf("XDG_RUNTIME_DIR %q is not a clean absolute path", xdg)
	}
	if want := filepath.Join(filepath.Dir(xdg), "captures"); e.Dir != want {
		return e, fmt.Errorf("FAZAI_LIVE_DIR %q is not the private captures dir %q", e.Dir, want)
	}
	if err := owned(e.Dir, os.ModeDir); err != nil {
		return e, err
	}
	sock := os.Getenv(socketEnv)
	if sock == "" || filepath.Clean(sock) != sock || filepath.Dir(sock) != xdg {
		return e, fmt.Errorf("%s %q is not directly inside the private runtime %q", socketEnv, sock, xdg)
	}
	if err := owned(sock, os.ModeSocket); err != nil {
		return e, err
	}
	if socketEnv == "SWAYSOCK" {
		e.SwaySock = sock
	}
	var err error
	if e.Layout, err = ParseLayout(os.Getenv("FAZAI_LIVE_LAYOUT")); err != nil {
		return e, err
	}
	if _, ok := e.Layout[e.Focus]; !ok {
		return e, fmt.Errorf("FAZAI_LIVE_OUTPUT %q is not in FAZAI_LIVE_LAYOUT", e.Focus)
	}
	return e, nil
}

// owned: path is of the given type (not a symlink to one) and owned by this user.
func owned(path string, mode os.FileMode) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Type() != mode {
		return fmt.Errorf("%q is %v, want a real %v", path, fi.Mode().Type(), mode)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("%q is not owned by this user", path)
	}
	return nil
}

// ParseLayout reads "NAME=x,y,w,h@scale ..." into logical output geometry. Names must be
// unique, sizes and scales positive.
func ParseLayout(s string) (map[string]desktop.Output, error) {
	outs := map[string]desktop.Output{}
	for _, f := range strings.Fields(s) {
		name, spec, ok1 := strings.Cut(f, "=")
		rect, scale, ok2 := strings.Cut(spec, "@")
		parts := strings.Split(rect, ",")
		if !ok1 || !ok2 || name == "" || len(parts) != 4 {
			return nil, fmt.Errorf("FAZAI_LIVE_LAYOUT entry %q is not NAME=x,y,w,h@scale", f)
		}
		var v [5]float64
		for i, p := range append(parts, scale) {
			n, err := strconv.ParseFloat(p, 64)
			if err != nil {
				return nil, fmt.Errorf("FAZAI_LIVE_LAYOUT entry %q: %w", f, err)
			}
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return nil, fmt.Errorf("FAZAI_LIVE_LAYOUT entry %q has a non-finite value", f)
			}
			v[i] = n
		}
		if !(v[2] > 0 && v[3] > 0 && v[4] > 0) {
			return nil, fmt.Errorf("FAZAI_LIVE_LAYOUT entry %q needs a positive size and scale", f)
		}
		if _, dup := outs[name]; dup {
			return nil, fmt.Errorf("FAZAI_LIVE_LAYOUT names %s twice", name)
		}
		outs[name] = desktop.Output{Name: name, Logical: desktop.Rect{X: v[0], Y: v[1], W: v[2], H: v[3]}, Scale: v[4]}
	}
	if len(outs) == 0 {
		return nil, errors.New("FAZAI_LIVE_LAYOUT is empty")
	}
	return outs, nil
}

// CheckOutputs: outs is exactly the outputs named in want (any order, no others, none
// twice), each a layout output at its layout geometry and scale. An empty want proves
// nothing and is an error.
func (e OutputEnv) CheckOutputs(outs []desktop.Output, want []string) error {
	if len(want) == 0 {
		return errors.New("no outputs wanted: nothing to check")
	}
	var names, bad []string
	for _, w := range want {
		if _, ok := e.Layout[w]; !ok {
			bad = append(bad, fmt.Sprintf("wanted output %s is not in the layout", w))
		}
	}
	for _, o := range outs {
		names = append(names, o.Name)
		l, ok := e.Layout[o.Name]
		if !ok {
			bad = append(bad, fmt.Sprintf("output %s is not in the layout", o.Name))
			continue
		}
		if o.Logical != l.Logical || o.Scale != l.Scale {
			bad = append(bad, fmt.Sprintf("%s is %+v @%v, want %+v @%v", o.Name, o.Logical, o.Scale, l.Logical, l.Scale))
		}
	}
	slices.Sort(names)
	w := slices.Sorted(slices.Values(want))
	if len(slices.Compact(slices.Clone(names))) != len(names) || len(slices.Compact(slices.Clone(w))) != len(w) {
		bad = append(bad, fmt.Sprintf("duplicate outputs: got %v, want %v", names, w))
	} else if !slices.Equal(names, w) {
		bad = append(bad, fmt.Sprintf("outputs %v, want %v", names, w))
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "; "))
	}
	return nil
}

// CheckFullSize: the capture has the output's native pixel size, its logical size times its
// scale (a scale-2 output is captured at twice its logical size, not downscaled).
func CheckFullSize(c desktop.Capture) error {
	if c.Image == nil {
		return fmt.Errorf("%s capture has no image", c.Output.Name)
	}
	got := c.Image.Bounds().Size()
	want := image.Pt(int(c.Output.Logical.W*c.Output.Scale+0.5), int(c.Output.Logical.H*c.Output.Scale+0.5))
	if got != want {
		return fmt.Errorf("%s capture is %v, want %v (logical %gx%g @%v)", c.Output.Name, got, want,
			c.Output.Logical.W, c.Output.Logical.H, c.Output.Scale)
	}
	return nil
}

// CapturePixel maps a desktop logical point to its pixel in c, the inverse of
// desktop.Capture.ToLogical. A point outside the capture is an error, never clamped.
func CapturePixel(c desktop.Capture, p desktop.Point) (image.Point, error) {
	if c.Image == nil {
		return image.Point{}, fmt.Errorf("%s capture has no image", c.Output.Name)
	}
	b := c.Image.Bounds()
	r := c.Output.Logical
	fx := (p.X - r.X) * float64(b.Dx()) / r.W
	fy := (p.Y - r.Y) * float64(b.Dy()) / r.H
	if !(fx >= 0 && fy >= 0 && fx < float64(b.Dx()) && fy < float64(b.Dy())) {
		return image.Point{}, fmt.Errorf("%v is outside the %s capture", p, c.Output.Name)
	}
	return image.Pt(b.Min.X+int(fx), b.Min.Y+int(fy)), nil
}

// CaptureRect maps a logical rectangle to the pixels of c it touches: the rectangle is cut
// to the output in logical space, then widened to whole pixels. It is empty when they do
// not overlap or r is empty or not finite.
func CaptureRect(c desktop.Capture, r desktop.Rect) image.Rectangle {
	o := c.Output.Logical
	if c.Image == nil || !finite(r.X, r.Y, r.W, r.H) || !(r.W > 0 && r.H > 0) || !(o.W > 0 && o.H > 0) {
		return image.Rectangle{}
	}
	x0, y0 := math.Max(r.X, o.X), math.Max(r.Y, o.Y)
	x1, y1 := math.Min(r.X+r.W, o.X+o.W), math.Min(r.Y+r.H, o.Y+o.H)
	if !(x1 > x0 && y1 > y0) {
		return image.Rectangle{}
	}
	b := c.Image.Bounds()
	sx, sy := float64(b.Dx())/o.W, float64(b.Dy())/o.H
	px := image.Rect(
		b.Min.X+int(math.Floor((x0-o.X)*sx)), b.Min.Y+int(math.Floor((y0-o.Y)*sy)),
		b.Min.X+int(math.Ceil((x1-o.X)*sx)), b.Min.Y+int(math.Ceil((y1-o.Y)*sy)),
	)
	return px.Intersect(b)
}

func finite(v ...float64) bool {
	for _, f := range v {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

// DiffPixels counts the pixels of within whose color or alpha differs from b's by more than
// tol. within must be non-empty and inside both images (pass a.Bounds() for a full frame):
// an empty region would prove nothing. Images of different bounds are an error.
func DiffPixels(a, b *image.RGBA, within image.Rectangle, tol uint8) (int, error) {
	if a == nil || b == nil {
		return 0, errors.New("diff of a missing image")
	}
	if a.Bounds() != b.Bounds() {
		return 0, fmt.Errorf("capture bounds differ: %v vs %v", a.Bounds(), b.Bounds())
	}
	if within.Empty() || !within.In(a.Bounds()) {
		return 0, fmt.Errorf("diff region %v is empty or outside %v", within, a.Bounds())
	}
	n := 0
	for y := within.Min.Y; y < within.Max.Y; y++ {
		for x := within.Min.X; x < within.Max.X; x++ {
			if !Near(a.RGBAAt(x, y), b.RGBAAt(x, y), tol) {
				n++
			}
		}
	}
	return n, nil
}

// Near reports whether a and b differ by at most tol on every channel, alpha included.
func Near(a, b color.RGBA, tol uint8) bool {
	d := func(x, y uint8) bool { return max(x, y)-min(x, y) <= tol }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B) && d(a.A, b.A)
}

var safeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// WriteCapture writes c as dir/<scene>.<output>.png, the name live-outputs.sh exports. dir
// must be a clean absolute directory owned by this user (not a symlink), scene and output
// plain names, and the file new: a scene is written once and never through a link.
func WriteCapture(dir, scene string, c desktop.Capture) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("capture dir %q is not a clean absolute path", dir)
	}
	if err := owned(dir, os.ModeDir); err != nil {
		return err
	}
	if !safeName.MatchString(scene) || !safeName.MatchString(c.Output.Name) {
		return fmt.Errorf("scene %q or output %q is not a plain name", scene, c.Output.Name)
	}
	if c.Image == nil {
		return fmt.Errorf("scene %s on %s has no image", scene, c.Output.Name)
	}
	f, err := os.OpenFile(filepath.Join(dir, PNGName(scene, c.Output.Name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	err = png.Encode(f, c.Image)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write %s PNG of %s: %w", scene, c.Output.Name, err)
	}
	return nil
}
