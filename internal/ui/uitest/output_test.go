//go:build !windows

package uitest

import (
	"image"
	"image/color"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const testLayout = "HEADLESS-1=0,0,800,500@2 HEADLESS-2=800,0,1280,800@1 HEADLESS-3=-1024,0,1024,768@1"

func TestParseLayout(t *testing.T) {
	outs, err := ParseLayout(testLayout)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]desktop.Output{
		"HEADLESS-1": {Name: "HEADLESS-1", Logical: desktop.Rect{W: 800, H: 500}, Scale: 2},
		"HEADLESS-2": {Name: "HEADLESS-2", Logical: desktop.Rect{X: 800, W: 1280, H: 800}, Scale: 1},
		"HEADLESS-3": {Name: "HEADLESS-3", Logical: desktop.Rect{X: -1024, W: 1024, H: 768}, Scale: 1},
	}
	if len(outs) != len(want) {
		t.Fatalf("got %d outputs, want %d", len(outs), len(want))
	}
	for k, w := range want {
		if outs[k] != w {
			t.Errorf("%s = %+v, want %+v", k, outs[k], w)
		}
	}
	for _, bad := range []string{
		"", "   ", "HEADLESS-1", "HEADLESS-1=0,0,800,500", "=0,0,1,1@1", "A=0,0,1@1", "A=0,0,1,x@1",
		"A=0,0,0,1@1", "A=0,0,1,1@0", "A=0,0,1,-1@1", "A=0,0,1,1@1 A=1,0,1,1@1",
		"A=NaN,0,1,1@1", "A=0,Inf,1,1@1", "A=0,0,+Inf,1@1", "A=0,0,1,nan@1", "A=0,0,1,1@inf", "A=-Inf,0,1,1@1",
	} {
		if _, err := ParseLayout(bad); err == nil {
			t.Errorf("ParseLayout(%q) accepted", bad)
		}
	}
}

func testEnv(t *testing.T) OutputEnv {
	t.Helper()
	l, err := ParseLayout(testLayout)
	if err != nil {
		t.Fatal(err)
	}
	return OutputEnv{Layout: l, Focus: "HEADLESS-1"}
}

func TestCheckOutputs(t *testing.T) {
	e := testEnv(t)
	all := []desktop.Output{e.Layout["HEADLESS-2"], e.Layout["HEADLESS-3"], e.Layout["HEADLESS-1"]}
	if err := e.CheckOutputs(all, e.Names()); err != nil {
		t.Fatalf("exact layout rejected: %v", err)
	}
	two := []string{"HEADLESS-1", "HEADLESS-2"}
	moved := e.Layout["HEADLESS-2"]
	moved.Scale = 2
	for name, c := range map[string]struct {
		outs []desktop.Output
		want []string
	}{
		"missing":  {all[:2], e.Names()},
		"extra":    {all, two},
		"rescaled": {[]desktop.Output{e.Layout["HEADLESS-1"], moved}, two},
		"unknown":  {append(all[:2:2], desktop.Output{Name: "X", Logical: desktop.Rect{W: 1, H: 1}, Scale: 1}), two},
		"empty":    {nil, two},
		"no proof": {nil, nil},
		"unknown wanted": {
			append(all[:2:2], desktop.Output{Name: "X", Logical: desktop.Rect{W: 1, H: 1}, Scale: 1}),
			[]string{"HEADLESS-2", "HEADLESS-3", "X"},
		},
		// The same duplicate on both sides: only duplicate detection can refuse it.
		"duplicates": {[]desktop.Output{all[0], all[0], all[1]}, []string{"HEADLESS-2", "HEADLESS-2", "HEADLESS-3"}},
	} {
		if err := e.CheckOutputs(c.outs, c.want); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := e.CheckOutputs(all[1:], two); err == nil || !strings.Contains(err.Error(), "outputs") {
		t.Errorf("wrong set: %v", err)
	}
}

func capOf(o desktop.Output, w, h int) desktop.Capture {
	return desktop.Capture{Output: o, Image: opaque(w, h)}
}

// opaque is a black image with full alpha, like a compositor capture.
func opaque(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	return img
}

func TestCheckFullSize(t *testing.T) {
	e := testEnv(t)
	if err := CheckFullSize(capOf(e.Layout["HEADLESS-1"], 1600, 1000)); err != nil {
		t.Errorf("scale 2 native: %v", err)
	}
	if err := CheckFullSize(capOf(e.Layout["HEADLESS-1"], 800, 500)); err == nil {
		t.Error("scale 2 captured at logical size accepted")
	}
	if err := CheckFullSize(capOf(e.Layout["HEADLESS-3"], 1024, 768)); err != nil {
		t.Errorf("scale 1: %v", err)
	}
	if err := CheckFullSize(desktop.Capture{Output: e.Layout["HEADLESS-3"]}); err == nil {
		t.Error("nil image accepted")
	}
}

func TestCapturePixelRoundTrip(t *testing.T) {
	e := testEnv(t)
	for _, c := range []struct {
		cap  desktop.Capture
		p    desktop.Point
		want image.Point
	}{
		{capOf(e.Layout["HEADLESS-1"], 1600, 1000), desktop.Point{X: 0, Y: 0}, image.Pt(0, 0)},
		{capOf(e.Layout["HEADLESS-1"], 1600, 1000), desktop.Point{X: 200.5, Y: 150.25}, image.Pt(401, 300)},
		{capOf(e.Layout["HEADLESS-1"], 1600, 1000), desktop.Point{X: 799.9, Y: 499.9}, image.Pt(1599, 999)},
		{capOf(e.Layout["HEADLESS-3"], 1024, 768), desktop.Point{X: -1024, Y: 0}, image.Pt(0, 0)},
		{capOf(e.Layout["HEADLESS-3"], 1024, 768), desktop.Point{X: -1, Y: 767}, image.Pt(1023, 767)},
	} {
		got, err := CapturePixel(c.cap, c.p)
		if err != nil || got != c.want {
			t.Errorf("%s %v = %v, %v; want %v", c.cap.Output.Name, c.p, got, err, c.want)
			continue
		}
		// The pixel's top-left corner maps back to within one pixel below the point.
		back := c.cap.ToLogical(float64(got.X), float64(got.Y))
		px := 1 / c.cap.Output.Scale
		if dx, dy := back.X-c.p.X, back.Y-c.p.Y; dx > 0 || dx <= -px || dy > 0 || dy <= -px {
			t.Errorf("%s %v: ToLogical(%v) = %v", c.cap.Output.Name, c.p, got, back)
		}
	}
	for _, p := range []desktop.Point{{X: 800, Y: 0}, {X: -0.1, Y: 0}, {X: 0, Y: 500}, {X: 0, Y: -1}} {
		if got, err := CapturePixel(capOf(e.Layout["HEADLESS-1"], 1600, 1000), p); err == nil {
			t.Errorf("HEADLESS-1 %v outside mapped to %v", p, got)
		}
	}
}

func TestCaptureRect(t *testing.T) {
	e := testEnv(t)
	h1 := capOf(e.Layout["HEADLESS-1"], 1600, 1000)
	if got, want := CaptureRect(h1, desktop.Rect{X: 10, Y: 20, W: 30, H: 40}), image.Rect(20, 40, 80, 120); got != want {
		t.Errorf("inside = %v, want %v", got, want)
	}
	// A rect across the seam at x=800 keeps only this output's part.
	if got, want := CaptureRect(h1, desktop.Rect{X: 700, Y: 0, W: 200, H: 10}), image.Rect(1400, 0, 1600, 20); got != want {
		t.Errorf("seam = %v, want %v", got, want)
	}
	h3 := capOf(e.Layout["HEADLESS-3"], 1024, 768)
	if got, want := CaptureRect(h3, desktop.Rect{X: -100, Y: 0, W: 200, H: 10}), image.Rect(924, 0, 1024, 10); got != want {
		t.Errorf("negative origin = %v, want %v", got, want)
	}
	// Fractional logical edges widen to whole pixels on a scale-2 output.
	if got, want := CaptureRect(h1, desktop.Rect{X: 10.25, Y: 0.75, W: 0.5, H: 0.5}), image.Rect(20, 1, 22, 3); got != want {
		t.Errorf("fractional = %v, want %v", got, want)
	}
	for name, r := range map[string]desktop.Rect{
		"disjoint":     {X: 5, Y: 0, W: 10, H: 10},
		"touching":     {X: 0, Y: 0, W: 10, H: 10},
		"zero width":   {X: -10, Y: 0, W: 0, H: 10},
		"negative":     {X: -10, Y: 0, W: -5, H: 10},
		"nan":          {X: math.NaN(), Y: 0, W: 10, H: 10},
		"inf size":     {X: -10, Y: 0, W: math.Inf(1), H: 10},
		"below output": {X: -10, Y: 768, W: 5, H: 5},
	} {
		if got := CaptureRect(h3, r); !got.Empty() {
			t.Errorf("%s = %v, want empty", name, got)
		}
	}
	if got := CaptureRect(desktop.Capture{Output: e.Layout["HEADLESS-3"]}, desktop.Rect{X: -10, W: 5, H: 5}); !got.Empty() {
		t.Errorf("no image = %v, want empty", got)
	}
}

func TestDiffPixels(t *testing.T) {
	a, b := opaque(4, 4), opaque(4, 4)
	b.SetRGBA(1, 1, color.RGBA{R: 9, A: 255})
	b.SetRGBA(3, 3, color.RGBA{R: 3, A: 255})
	b.SetRGBA(0, 3, color.RGBA{A: 200}) // alpha alone differs
	if n, err := DiffPixels(a, b, a.Bounds(), 4); err != nil || n != 2 {
		t.Errorf("whole = %d, %v; want 2", n, err)
	}
	if n, err := DiffPixels(a, b, a.Bounds(), 0); err != nil || n != 3 {
		t.Errorf("tol 0 = %d, %v; want 3", n, err)
	}
	if n, err := DiffPixels(a, b, image.Rect(2, 2, 4, 4), 0); err != nil || n != 1 {
		t.Errorf("window = %d, %v; want 1", n, err)
	}
	for name, r := range map[string]image.Rectangle{
		"empty":   {},
		"zero":    image.Rect(1, 1, 1, 3),
		"outside": image.Rect(2, 2, 9, 9),
	} {
		if _, err := DiffPixels(a, b, r, 0); err == nil {
			t.Errorf("%s region accepted", name)
		}
	}
	if _, err := DiffPixels(a, opaque(4, 5), a.Bounds(), 0); err == nil {
		t.Error("size mismatch accepted")
	}
	if _, err := DiffPixels(a, nil, a.Bounds(), 0); err == nil {
		t.Error("nil image accepted")
	}
}

func TestWriteCapture(t *testing.T) {
	dir := t.TempDir()
	c := capOf(desktop.Output{Name: "HEADLESS-1", Logical: desktop.Rect{W: 2, H: 2}, Scale: 1}, 2, 2)
	c.Image.SetRGBA(1, 0, color.RGBA{R: 200, A: 255})
	if err := WriteCapture(dir, "shown", c); err != nil {
		t.Fatal(err)
	}
	s, err := LoadPNG(filepath.Join(dir, "shown.HEADLESS-1.png"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.At(image.Pt(1, 0)); err != nil || got != (color.NRGBA{R: 200, A: 255}) {
		t.Errorf("written pixel = %v, %v", got, err)
	}
	if err := WriteCapture(dir, "shown", c); err == nil {
		t.Error("overwrote an existing scene")
	}
	link := filepath.Join(dir, "linked.HEADLESS-1.png")
	if err := os.Symlink(filepath.Join(dir, "target"), link); err != nil {
		t.Fatal(err)
	}
	if err := WriteCapture(dir, "linked", c); err == nil {
		t.Error("wrote through a symlink")
	}
	if _, err := os.Lstat(filepath.Join(dir, "target")); err == nil {
		t.Error("symlink target was created")
	}
	linkDir := filepath.Join(t.TempDir(), "d")
	if err := os.Symlink(dir, linkDir); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.Output.Name = "../x"
	for name, call := range map[string]func() error{
		"relative dir": func() error { return WriteCapture("captures", "a", c) },
		"unclean dir":  func() error { return WriteCapture(dir+"/.", "a", c) },
		"symlink dir":  func() error { return WriteCapture(linkDir, "a", c) },
		"missing dir":  func() error { return WriteCapture(filepath.Join(dir, "none"), "a", c) },
		"scene path":   func() error { return WriteCapture(dir, "../a", c) },
		"scene dot":    func() error { return WriteCapture(dir, ".a", c) },
		"scene empty":  func() error { return WriteCapture(dir, "", c) },
		"output path":  func() error { return WriteCapture(dir, "a", bad) },
		"no image":     func() error { return WriteCapture(dir, "a", desktop.Capture{Output: c.Output}) },
	} {
		if err := call(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestLiveOutputsRefusesForeignPaths(t *testing.T) {
	root := t.TempDir()
	xdg := filepath.Join(root, "xdg")
	caps := filepath.Join(root, "captures")
	for _, d := range []string{xdg, caps} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	sock := filepath.Join(xdg, "sway-ipc.sock")
	// A real socket of this user outside the runtime: only the "directly inside" guard refuses it.
	foreign := filepath.Join(root, "sway-ipc.sock")
	for _, p := range []string{sock, foreign} {
		ln, err := net.Listen("unix", p)
		if err != nil {
			t.Fatalf("listen on %s: %v", p, err)
		}
		defer ln.Close()
	}
	plain := filepath.Join(xdg, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	good := map[string]string{
		"XDG_RUNTIME_DIR": xdg, "FAZAI_LIVE_DIR": caps, "SWAYSOCK": sock,
		"FAZAI_LIVE_LAYOUT": testLayout, "FAZAI_LIVE_OUTPUT": "HEADLESS-1",
	}
	set := func(over map[string]string) {
		for k, v := range good {
			if o, ok := over[k]; ok {
				v = o
			}
			t.Setenv(k, v)
		}
	}
	set(nil)
	e, err := LiveOutputs()
	if err != nil {
		t.Fatalf("valid environment rejected: %v", err)
	}
	if e.Dir != caps || e.SwaySock != sock || e.Focus != "HEADLESS-1" || len(e.Layout) != 3 {
		t.Errorf("env = %+v", e)
	}
	for name, over := range map[string]map[string]string{
		"other dir":       {"FAZAI_LIVE_DIR": xdg},
		"no dir":          {"FAZAI_LIVE_DIR": ""},
		"sock outside":    {"SWAYSOCK": foreign},
		"sock not clean":  {"SWAYSOCK": xdg + "/./sway-ipc.sock"},
		"sock plain file": {"SWAYSOCK": plain},
		"no sock":         {"SWAYSOCK": ""},
		"bad layout":      {"FAZAI_LIVE_LAYOUT": "HEADLESS-1"},
		"focus unknown":   {"FAZAI_LIVE_OUTPUT": "HEADLESS-9"},
		"relative xdg":    {"XDG_RUNTIME_DIR": "xdg"},
	} {
		set(over)
		if _, err := LiveOutputs(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A captures dir that is a symlink to a real one is refused.
	if err := os.Rename(caps, caps+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(caps+".real", caps); err != nil {
		t.Fatal(err)
	}
	set(nil)
	if _, err := LiveOutputs(); err == nil {
		t.Error("symlinked captures dir accepted")
	}
}
