package macos

import (
	"context"
	"errors"
	"image"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestOutputs(t *testing.T) {
	f := mac()
	s, _, _ := rig(t, f)
	outs, err := s.Outputs(ctxBG)
	if err != nil {
		t.Fatal(err)
	}
	want := []desktop.Output{
		{Name: monitorName, Label: "Dell U2419H", Logical: desktop.Rect{X: -1920, Y: -100, W: 1920, H: 1080}, Scale: 1, Focused: true},
		{Name: panelName, Label: "Built-in Retina Display", Logical: desktop.Rect{W: 1440, H: 900}, Scale: 2},
	}
	if !reflect.DeepEqual(outs, want) {
		t.Fatalf("%+v", outs)
	}
	// The main thread stops answering: Accessibility tells the front application, and the names
	// stay.
	f.facts, f.ax = mainFacts{}, 100
	if outs, err = s.Outputs(ctxBG); err != nil || outs[1].Label != "Built-in Retina Display" || !outs[1].Focused || outs[0].Focused {
		t.Fatalf("%+v, %v", outs, err)
	}
	// Nothing known, fazai in front, or no window list: the main display.
	for _, change := range []func(){func() { f.ax = 0 }, func() { f.ax = ownPID }, func() { f.ax, f.recsErr = 200, errBoom }} {
		change()
		if outs, err = s.Outputs(ctxBG); err != nil || outs[0].Focused || !outs[1].Focused {
			t.Fatalf("%+v, %v", outs, err)
		}
	}
	f.ds = nil
	if _, err := s.Outputs(ctxBG); !errors.Is(err, errNoDisplays) {
		t.Fatal(err)
	}
}

func TestLayoutScales(t *testing.T) {
	turned := monitor()
	turned.bounds.W, turned.bounds.H = 1080, 1920 // the mode still says 1920 wide
	turned.modeW, turned.pixelW = 1920, 3840
	scaled := panel()
	scaled.bounds.W, scaled.bounds.H, scaled.modeW, scaled.pixelW = 1680, 1050, 1680, 3360
	fractional := panel()
	fractional.bounds.W, fractional.bounds.H, fractional.modeW, fractional.pixelW = 1367, 769, 1367, 2050.5
	noMode := panel()
	noMode.modeW, noMode.pixelW = 0, 0
	for name, c := range map[string]struct {
		d     display
		scale float64
		w, h  int
	}{
		"retina": {panel(), 2, 2880, 1800}, "turned by 90 degrees": {turned, 2, 2160, 3840},
		"scaled": {scaled, 2, 3360, 2100}, "fractional": {fractional, 1.5, 2051, 1154}, "no mode": {noMode, 1, 1440, 900},
	} {
		out := layout([]display{c.d}, nil)
		if len(out) != 1 || out[0].Scale != c.scale || out[0].w != c.w || out[0].h != c.h {
			t.Errorf("%s: %+v", name, out)
		}
		if len(out) == 1 && out[0].Label != out[0].Name {
			t.Errorf("%s: label %q", name, out[0].Label)
		}
	}
}

func TestLayoutMirrorsAndNonsense(t *testing.T) {
	hw := monitor()
	hw.mirrors = 1
	sw := monitor()
	sw.bounds = panel().bounds
	empty := monitor()
	empty.bounds = desktop.Rect{}
	huge := monitor()
	huge.bounds.W, huge.bounds.H = 40000, 40000
	for name, d := range map[string]display{"hardware mirror": hw, "software mirror": sw, "no area": empty, "too large": huge} {
		out := layout([]display{panel(), d}, nil)
		if len(out) != 1 || out[0].id != 1 {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

func TestDisplayNames(t *testing.T) {
	d := func(id uint32, uuid string) display { return display{id: id, uuid: uuid} }
	got := names([]display{d(1, "AAAAAAAA-1"), d(2, "AAAAAAAA-2"), d(3, "BBBBBBBB-1"), d(4, ""), d(5, "CCCCCCCC-1"), d(6, "CCCCCCCC-1")})
	want := []string{"display-aaaaaaaa-1", "display-aaaaaaaa-2", "display-bbbbbbbb", "display-id4", "display-cccccccc-1-id5", "display-cccccccc-1-id6"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestCapture(t *testing.T) {
	f := mac()
	s, _, _ := rig(t, f)
	c, err := s.Capture(ctxBG, panelName)
	if err != nil {
		t.Fatal(err)
	}
	if c.Output.Name != panelName || c.Image.Bounds() != image.Rect(0, 0, 2880, 1800) {
		t.Fatalf("%+v %v", c.Output, c.Image.Bounds())
	}
	if p := c.ToLogical(1440, 900); p != (desktop.Point{X: 720, Y: 450}) {
		t.Fatalf("%+v", p)
	}
	if c, err = s.Capture(ctxBG, ""); err != nil || c.Output.Name != monitorName {
		t.Fatalf("focused: %+v, %v", c.Output, err)
	}
	if _, err = s.Capture(ctxBG, "display-gone"); err == nil || f.captures != 2 {
		t.Fatalf("%v after %d captures", err, f.captures)
	}
}

// Without the permission or an unlocked session the capture service is never asked: asking is what
// makes macOS prompt.
func TestCaptureRefusedBeforeAsking(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fakeSystem)
		want   error
	}{
		"no permission": {func(f *fakeSystem) { f.allowed.ScreenRecording = false }, ErrScreenRecording},
		"locked":        {func(f *fakeSystem) { f.state.locked = true }, ErrLocked},
		"other user":    {func(f *fakeSystem) { f.state.onConsole = false }, ErrNotOnConsole},
		"no session":    {func(f *fakeSystem) { f.state = sessionState{} }, ErrNotOnConsole},
		"no display":    {func(f *fakeSystem) { f.ds = nil }, errNoDisplays},
	} {
		f := mac()
		c.change(f)
		s, _, _ := rig(t, f)
		if _, err := s.Capture(ctxBG, ""); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if f.captures != 0 {
			t.Errorf("%s: captured", name)
		}
	}
	if !strings.Contains(ErrScreenRecording.Error(), "Screen & System Audio Recording") {
		t.Error("the error doesn't name the setting")
	}
}

// Pixels that no longer belong to the reported layout, or that a lock screen may show, are thrown
// away.
func TestCaptureChecksAfterwards(t *testing.T) {
	full := func(o screenOutput) *image.RGBA { return image.NewRGBA(image.Rect(0, 0, o.w, o.h)) }
	for name, c := range map[string]struct {
		during func(f *fakeSystem)
		want   string
	}{
		"moved":              {func(f *fakeSystem) { f.ds[0].bounds.X = 50 }, "display changed"},
		"rescaled":           {func(f *fakeSystem) { f.ds[0].pixelW = 1440 }, "display changed"},
		"unplugged":          {func(f *fakeSystem) { f.ds = f.ds[1:] }, "display changed"},
		"locked":             {func(f *fakeSystem) { f.state.locked = true }, "locked"},
		"permission revoked": {func(f *fakeSystem) { f.allowed.ScreenRecording = false }, "Screen & System Audio"},
	} {
		f := mac()
		f.grab = func(_ context.Context, o screenOutput) (*image.RGBA, error) { c.during(f); return full(o), nil }
		s, _, _ := rig(t, f)
		if got, err := s.Capture(ctxBG, panelName); err == nil || !strings.Contains(err.Error(), c.want) || got.Image != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	f := mac()
	f.grab = func(context.Context, screenOutput) (*image.RGBA, error) {
		return image.NewRGBA(image.Rect(0, 0, 10, 10)), nil
	}
	s, _, _ := rig(t, f)
	if _, err := s.Capture(ctxBG, panelName); err == nil || !strings.Contains(err.Error(), "10x10") {
		t.Errorf("%v", err)
	}
}

func TestCaptureTimes(t *testing.T) {
	f := mac()
	f.grab = func(ctx context.Context, _ screenOutput) (*image.RGBA, error) { <-ctx.Done(); return nil, ctx.Err() }
	s, _, _ := rig(t, f)
	s.timeout = 20 * time.Millisecond
	if _, err := s.Capture(ctxBG, ""); err == nil || !strings.Contains(err.Error(), "did not deliver") {
		t.Fatalf("%v", err)
	}
	s.timeout = time.Minute
	ctx, cancel := context.WithTimeout(ctxBG, 20*time.Millisecond)
	defer cancel()
	if _, err := s.Capture(ctx, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Capture(ctx, ""); !errors.Is(err, context.DeadlineExceeded) || f.captures != 2 {
		t.Fatalf("%v after %d captures", err, f.captures)
	}
}

func TestCaptureError(t *testing.T) {
	if err := captureError(captureDenied, "x"); !errors.Is(err, ErrScreenRecording) {
		t.Error(err)
	}
	if err := captureError(captureNoDisplay, "x"); !strings.Contains(err.Error(), "try again") {
		t.Error(err)
	}
	if err := captureError(3, "the reason"); !strings.Contains(err.Error(), "the reason") {
		t.Error(err)
	}
}
