package macos

import (
	"context"
	"errors"
	"image"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const ownPID = 77

var (
	ctxBG   = context.Background()
	errBoom = errors.New("boom")
)

// fakeSystem is a Mac with a Retina laptop panel and a monitor to its left.
type fakeSystem struct {
	state    sessionState
	allowed  Permissions
	ds       []display
	dsErr    error
	facts    mainFacts
	ax       int
	recs     []windowRecord // front to back, the ones off screen included
	recsErr  error
	apps     map[int]appInfo
	grab     func(ctx context.Context, o screenOutput) (*image.RGBA, error)
	captures int
	axAsked  int
}

var _ system = (*fakeSystem)(nil)

func (f *fakeSystem) session() sessionState        { return f.state }
func (f *fakeSystem) displays() ([]display, error) { return f.ds, f.dsErr }
func (f *fakeSystem) mainFacts() mainFacts         { return f.facts }
func (f *fakeSystem) axFront() int                 { f.axAsked++; return f.ax }
func (f *fakeSystem) app(pid int) appInfo          { return f.apps[pid] }

func (f *fakeSystem) allows(p permission) bool {
	return map[permission]bool{screenRecording: f.allowed.ScreenRecording, accessibility: f.allowed.Accessibility,
		inputMonitoring: f.allowed.InputMonitoring}[p]
}

func (f *fakeSystem) windowList(onScreen bool) ([]windowRecord, error) {
	var out []windowRecord
	for _, r := range f.recs {
		if r.onScreen || !onScreen {
			out = append(out, r)
		}
	}
	return out, f.recsErr
}

func (f *fakeSystem) capture(ctx context.Context, o screenOutput) (*image.RGBA, error) {
	f.captures++
	if f.grab != nil {
		return f.grab(ctx, o)
	}
	return image.NewRGBA(image.Rect(0, 0, o.w, o.h)), nil
}

const (
	panelUUID   = "37D8832A-2D66-02CA-B9F7-8F30A301B230"
	monitorUUID = "9C1E44F0-0000-0000-0000-000000000001"
	panelName   = "display-37d8832a"
	monitorName = "display-9c1e44f0"
)

func panel() display {
	return display{id: 1, uuid: panelUUID, bounds: desktop.Rect{W: 1440, H: 900}, modeW: 1440, pixelW: 2880, main: true}
}

func monitor() display {
	return display{id: 5, uuid: monitorUUID, bounds: desktop.Rect{X: -1920, Y: -100, W: 1920, H: 1080}, modeW: 1920, pixelW: 1920}
}

func window(id uint32, pid int, title string, r desktop.Rect) windowRecord {
	return windowRecord{id: id, pid: pid, alpha: 1, onScreen: true, title: title, owner: "owner", bounds: r}
}

func mac() *fakeSystem {
	editor, browser := desktop.Rect{X: 10, Y: 30, W: 800, H: 600}, desktop.Rect{X: -1900, Y: -50, W: 1000, H: 700}
	return &fakeSystem{
		state:   sessionState{onConsole: true},
		allowed: Permissions{ScreenRecording: true, Accessibility: true, InputMonitoring: true},
		ds:      []display{panel(), monitor()},
		facts:   mainFacts{known: true, front: 200, labels: map[uint32]string{1: "Built-in Retina Display", 5: "Dell U2419H"}},
		apps: map[int]appInfo{
			100:    {bundle: "com.example.editor", path: "/Applications/Editor.app/Contents/MacOS/Editor", kind: appRegular},
			200:    {bundle: "com.example.browser", path: "/Applications/Browser.app/Contents/MacOS/Browser", kind: appRegular},
			ownPID: {bundle: "io.example.fazai", path: "/opt/fazai", kind: appAccessory},
			78:     {path: "/elsewhere/fazai", kind: appAccessory},
		},
		recs: []windowRecord{window(9, ownPID, "fazai", editor), window(1, 100, "notes.txt", editor), window(2, 200, "Page", browser)},
	}
}

func rig(t *testing.T, f *fakeSystem) (*Screen, *Windows, *fakeFocuser) {
	t.Helper()
	d := &desk{sys: f, self: ownID{pid: ownPID, path: "/opt/fazai", bundle: "io.example.fazai"}}
	ff := &fakeFocuser{}
	return &Screen{d: d}, &Windows{d: d, focus: ff}, ff
}
