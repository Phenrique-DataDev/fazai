//go:build linux

package hud

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/glib/v2"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// The B-M4 review set: the HUD scenes the --demo flow of live-capture.sh does not reach,
// built by layout.Present from synthetic views as the real model would yield them, captured
// at the output's native scale and checked twice, by GTK and by the pixels. Every scene has
// a control that breaks what its checks look for; the control's capture must fail them.
// Run on Boat by live-capture.sh hud-states, hud-panels and hud-controls, each test in a
// process of its own, never on a user's session.

// reviewLine is a synthetic line of reply text.
const reviewLine = "now we can move on across a narrow screen"

func reviewLines(n int) string {
	return strings.TrimSuffix(strings.Repeat(reviewLine+"\n", n), "\n")
}

type reviewScene struct {
	name   string
	before []hudmodel.View // shown first, in order: a stream's earlier deltas
	view   hudmodel.View
	hold   time.Duration // after settling, for a field following its level
	check  func(l *liveHUD, s reviewShot, v hudmodel.View) []string
	breaks func(*layout.Scene) // removes what check looks for
	// wants are the problems the broken scene must be caught by: what GTK shows and what
	// the pixels show.
	wants []string
}

func stateScenes() []reviewScene {
	return []reviewScene{
		{name: "hud-transcribing",
			view:  hudmodel.View{Visible: true, State: core.StateTranscribing, Stable: "now we can move", Tentative: "across rooms"},
			check: checkWords, breaks: func(s *layout.Scene) { s.Tentative = "" },
			wants: []string{"tentative words shows", "tentative words has no ink"}},
		{name: "hud-thinking",
			view:  hudmodel.View{Visible: true, State: core.StateThinking},
			check: checkIsland, breaks: func(s *layout.Scene) { s.Label = "" },
			wants: []string{"status label is hidden", "status label has no ink"}},
		{name: "hud-yolo-idle",
			view:  hudmodel.View{Visible: false, State: core.StateIdle, Yolo: true},
			check: checkYoloIdle, breaks: func(s *layout.Scene) { s.Yolo = false },
			wants: []string{"yolo marker is hidden", "yolo marker has no ink"}},
		{name: "hud-yolo-thinking",
			view:  hudmodel.View{Visible: true, State: core.StateThinking, Yolo: true},
			check: checkYoloBusy, breaks: func(s *layout.Scene) { s.Yolo = false },
			wants: []string{"yolo marker is hidden", "yolo marker has no ink"}},
		{name: "hud-acting",
			view: hudmodel.View{Visible: true, State: core.StateActing, HasStep: true,
				Step: hudmodel.Step{ID: "s2", Title: "Opening the browser"}, StepCount: 2},
			check: checkStep, breaks: func(s *layout.Scene) { s.Count = "" },
			wants: []string{"step count shows", "step count has no ink"}},
		{name: "hud-paused",
			view:  hudmodel.View{Visible: true, State: core.StatePaused, Reason: "You moved the mouse, so fazai paused"},
			check: checkPaused, breaks: func(s *layout.Scene) { s.Reason = "" },
			wants: []string{"pause reason shows", "pause reason has no ink"}},
	}
}

func panelScenes() []reviewScene {
	stream := func(lines int, expanded bool) hudmodel.View {
		return hudmodel.View{Visible: true, State: core.StateThinking, Turn: 3,
			AssistantMessage: reviewLines(lines), Expanded: expanded}
	}
	question := hudmodel.View{Visible: true, State: core.StateWaiting, Turn: 4, Yolo: true,
		HasApproval: true, Approval: hudmodel.Approval{
			ID: "a-yolo", Title: "Run a command?", Risk: "Changes files",
			Detail: "rm -rf ./build && make all",
		}}
	return []reviewScene{
		{name: "hud-listening-tentative",
			view: hudmodel.View{Visible: true, State: core.StateListening, Level: 0.6,
				Stable: "now move", Tentative: "across"},
			// The voice comes alive over liveTime and its history travels out over a second.
			hold:  1200 * time.Millisecond,
			check: checkListening, breaks: func(s *layout.Scene) { s.Field = dots.Work },
			wants: []string{"the field is in mode", "not following the voice"}},
		{name: "hud-reply-streamed-expanded",
			before: []hudmodel.View{stream(1, false), stream(2, false), stream(6, false)},
			// Taller than the open cap, so the expanded card scrolls.
			view:  stream(20, true),
			check: checkStream, breaks: func(s *layout.Scene) { s.Expanded = false },
			wants: []string{"want the expanded height", "within the collapsed cap"}},
		{name: "hud-error",
			view:  hudmodel.View{Visible: true, State: core.StateError, Error: "The browser closed before the page loaded"},
			check: checkError, breaks: func(s *layout.Scene) { s.Error = "" },
			wants: []string{"error text shows", "error text has no ink"}},
		{name: "hud-yolo-approval",
			view:  question,
			check: checkYoloApproval, breaks: func(s *layout.Scene) { s.Yolo = false },
			wants: []string{"yolo marker is hidden", "yolo marker has no ink"}},
	}
}

// TestLiveHUDStates captures the busy and paused states: two banners, an island, a panel.
func TestLiveHUDStates(t *testing.T) { runReview(t, stateScenes()) }

// TestLiveHUDPanels captures live words with the voice field, a streamed reply expanded
// before it is final, and an error.
func TestLiveHUDPanels(t *testing.T) { runReview(t, panelScenes()) }

func runReview(t *testing.T, scenes []reviewScene) {
	l := startLiveHUD(t)
	total := 0
	for _, sc := range scenes {
		l.stage(sc, false)
		mon := l.monitor()
		s := l.shoot(sc.name, mon)
		total += s.emit(sc.name)
		got := append(l.shotOK(s, mon), sc.check(l, s, sc.view)...)
		for _, p := range got {
			t.Errorf("%s: %s", sc.name, p)
		}
		if len(got) > 0 {
			total += s.emitCapsule("diag-" + sc.name)
		}
	}
	fmt.Printf("live-review: %d scenes, %d bytes of PNG base64\n", len(scenes), total)
}

// emitCapsule writes the capsule, cropped with a few pixels of margin, as a diagnostic
// PNG block, and returns the base64 length.
func (s reviewShot) emitCapsule(scene string) int {
	if s.drawn.Empty() {
		return 0
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, s.img.SubImage(s.drawn.Inset(-8).Intersect(s.img.Bounds()))); err != nil {
		fmt.Printf("live-review: %s: encode the crop: %v\n", scene, err)
		return 0
	}
	return reviewShot{output: s.output, scale: s.scale, raw: buf.Bytes()}.emit(scene)
}

// TestLiveHUDControls proves the review's checks and counters are not blind. Each scene,
// broken, must fail its checks; the after-paint observer must see a ticking capsule; the
// wakeup counter must see a known timer; a hidden capsule must leave no pixel behind.
func TestLiveHUDControls(t *testing.T) {
	l := startLiveHUD(t)
	for _, sc := range append(stateScenes(), panelScenes()...) {
		l.stage(sc, true)
		mon := l.monitor()
		s := l.shoot("control "+sc.name, mon)
		got := append(l.shotOK(s, mon), sc.check(l, s, sc.view)...)
		t.Logf("control %s: caught %q", sc.name, got)
		missed := false
		for _, want := range sc.wants {
			if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
				t.Errorf("control %s: no problem says %q", sc.name, want)
				missed = true
			}
		}
		if missed {
			s.emitCapsule("diag-control-" + sc.name)
		}
	}

	// The perf run's observers, on a capsule that is known to animate: the frame recorder
	// sees frames with their work, the quiet window sees after-paints and the tick callback.
	l.show(layout.Present(hudmodel.View{Visible: true, State: core.StateThinking}), nil)
	mon, clock := l.monitor(), l.frameClock()
	r := l.record(clock)
	l.hold(time.Second)
	r.stop()
	measured, blind := 0, 0
	for _, f := range r.frames {
		switch {
		case f.work < 0:
			blind++
		case f.work > 0:
			measured++
		}
	}
	t.Logf("control busy island: the recorder saw %d frames, %d with work measured, %d without", len(r.frames), measured, blind)
	if len(r.frames) == 0 || measured == 0 || blind > 0 {
		t.Errorf("control busy island: the recorder saw %d frames, %d with work, %d without a before-paint: it is blind",
			len(r.frames), measured, blind)
	}
	q := l.quiet(clock, quietWindow, 0)
	t.Logf("control busy island: %v", q)
	if q.err != nil {
		t.Errorf("control busy island: %v", q.err)
	}
	if q.paints == 0 || !q.ticking {
		t.Errorf("control busy island: the observer saw %d after-paints, ticking %v: it is blind", q.paints, q.ticking)
	}

	l.show(layout.Present(hudmodel.View{Visible: false, State: core.StateIdle, Yolo: true}), nil)
	l.iterate("yolo idle at rest", func() bool { return l.h.tickID == 0 })
	q = l.quiet(clock, quietWindow, 100*time.Millisecond)
	t.Logf("control yolo idle with a 100 ms probe timer: %v", q)
	if q.err != nil {
		t.Errorf("control yolo idle: %v", q.err)
	}
	if q.paints != 0 || q.ticking {
		t.Errorf("control yolo idle: %d after-paints, tick callback seen %v: the static marker still renders", q.paints, q.ticking)
	}
	if q.hits == 0 || q.dispatches < q.hits || q.wakeups < q.dispatches {
		t.Errorf("control yolo idle: %d probe hits, %d dispatches, %d wakeups: the counter is blind",
			q.hits, q.dispatches, q.wakeups)
	}

	l.hide(clock)
	q = l.quiet(clock, quietWindow, 100*time.Millisecond)
	t.Logf("control hidden with a 100 ms probe timer: %v", q)
	if q.err != nil {
		t.Errorf("control hidden: %v", q.err)
	}
	// The probe is a plain timer: it wakes the main loop but must not make the hidden
	// capsule paint.
	if q.paints != 0 || q.ticking {
		t.Errorf("control hidden: %d after-paints, tick callback seen %v, with only a timer running", q.paints, q.ticking)
	}
	// One source dispatches at most once an iteration, so every counted hit is a dispatch.
	if q.hits == 0 || q.dispatches < q.hits || q.wakeups < q.dispatches {
		t.Errorf("control hidden: %d probe hits, %d dispatches, %d wakeups: the counter is blind",
			q.hits, q.dispatches, q.wakeups)
	}
	if s := l.shoot("control hidden", mon); !s.drawn.Empty() {
		t.Errorf("control hidden: the capture still shows pixels at %v", s.drawn)
	}
}

// stage shows sc's scene, broken when asked, after its earlier deltas, with its level fed
// to the field as Refresh does.
func (l *liveHUD) stage(sc reviewScene, broken bool) {
	l.t.Helper()
	for _, v := range sc.before {
		l.show(layout.Present(v), nil)
	}
	s := layout.Present(sc.view)
	if broken {
		sc.breaks(&s)
	}
	l.h.field.SetLevel(sc.view.Level)
	l.show(s, nil)
	if sc.hold > 0 {
		l.hold(sc.hold)
	}
}

// hold runs the main loop for d with one source of its own, the deadline.
func (l *liveHUD) hold(d time.Duration) {
	done := false
	src := coreglib.TimeoutAdd(uint(d.Milliseconds()), func() bool { done = true; return false })
	defer func() { // a test that fails mid-loop leaves no callback behind
		if !done {
			coreglib.SourceRemove(src)
		}
	}()
	ctx := glib.MainContextDefault()
	for !done {
		ctx.Iteration(true)
	}
}

// settleAfterHide is how long the hidden capsule is left to settle before a quiet window.
const settleAfterHide = 500 * time.Millisecond

// hide fades the capsule out and waits until it is gone and unmapped, with its tick
// callback removed. It then runs the main loop for settleAfterHide, logging the after-paints
// clock shows meanwhile, since a frame may still follow the unmap, and lets whatever
// is still pending run, at most 100 iterations. A capsule already gone is not hidden again:
// Refresh never re-applies an unchanged hidden scene, and apply would install a tick
// callback that an unmapped surface's clock may never run.
func (l *liveHUD) hide(clock *gdk.FrameClock) {
	l.t.Helper()
	if !l.h.pose.Gone() {
		l.h.apply(layout.Scene{Shape: layout.Hidden})
	}
	l.iterate("hide", func() bool { return l.h.tickID == 0 && l.h.pose.Gone() && !l.h.w.win.Visible() })
	paints := 0
	h := clock.ConnectAfterPaint(func() { paints++ })
	l.hold(settleAfterHide)
	clock.HandlerDisconnect(h)
	l.t.Logf("hide: %d after-paints while settling %v after the unmap", paints, settleAfterHide)
	ctx := glib.MainContextDefault()
	for range 100 {
		if !ctx.Pending() {
			return
		}
		ctx.Iteration(false)
	}
	l.t.Log("hide: the main context still has work pending after 100 iterations")
}

func (l *liveHUD) monitor() *gdk.Monitor {
	l.t.Helper()
	native := l.h.w.win.Widget.Native()
	if native == nil || native.Surface() == nil {
		l.t.Fatal("the HUD has no surface")
	}
	m := l.h.display.MonitorAtSurface(native.Surface())
	if m == nil {
		l.t.Fatal("the HUD is not on an output")
	}
	return m
}

// reviewShot is one grim frame of an output, decoded, with the bounds of every pixel off
// the background: the capsule.
type reviewShot struct {
	output string
	scale  int
	img    *image.RGBA
	raw    []byte
	drawn  image.Rectangle
}

// reviewScale is the private output's scale: the review is evidence at 2×.
const reviewScale = 2

// shoot captures mon with grim at its own scale and bounds the capsule's pixels, off the
// GTK thread and bounded by commandBudget, while the main loop keeps iterating. A frame that
// is not the whole output at 2× fails the test before any pixel is read.
func (l *liveHUD) shoot(what string, mon *gdk.Monitor) reviewShot {
	l.t.Helper()
	s := reviewShot{output: mon.Connector(), scale: mon.ScaleFactor()}
	if s.scale != reviewScale {
		l.t.Fatalf("%s: output %s is at ×%d, the review needs ×%d", what, s.output, s.scale, reviewScale)
	}
	g := mon.Geometry()
	want := image.Pt(g.Width()*s.scale, g.Height()*s.scale)
	path := filepath.Join(l.t.TempDir(), uitest.PNGName("review", s.output))
	l.offThread(what+": grim -o "+s.output, func() error {
		ctx, cancel := context.WithTimeout(l.t.Context(), commandBudget)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "grim", "-o", s.output, path).CombinedOutput(); err != nil {
			return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if got := img.Bounds().Size(); got != want {
			return fmt.Errorf("the capture is %v px, want the %d×%d output at ×%d, %v px", got, g.Width(), g.Height(), s.scale, want)
		}
		s.raw, s.img = raw, image.NewRGBA(image.Rectangle{Max: want})
		draw.Draw(s.img, s.img.Bounds(), img, img.Bounds().Min, draw.Src)
		s.drawn = s.scan()
		return nil
	})
	return s
}

// scan bounds every pixel off the background, the output's bottom-left corner, far from the
// top-centred capsule; the capsule's shadow stays black on the private sway's black
// background.
func (s reviewShot) scan() image.Rectangle {
	size := s.img.Bounds().Size()
	bg := s.at(0, size.Y-1)
	minX, minY, maxX, maxY := size.X, size.Y, -1, -1
	for y := range size.Y {
		for x := range size.X {
			if chroma(s.at(x, y), bg) > 2 {
				minX, minY, maxX, maxY = min(minX, x), min(minY, y), max(maxX, x), max(maxY, y)
			}
		}
	}
	if maxX < 0 {
		return image.Rectangle{}
	}
	return image.Rect(minX, minY, maxX+1, maxY+1)
}

// emit writes the PNG to the log between the markers uitest.Extract reads, and returns the
// base64 length.
func (s reviewShot) emit(scene string) int {
	b64 := base64.StdEncoding.EncodeToString(s.raw)
	fmt.Printf("%sscene=%s output=%s scale=%d\n%s\n%s\n", uitest.BeginMarker, scene, s.output, s.scale, b64, uitest.EndMarker)
	return len(b64)
}

func (s reviewShot) at(x, y int) [3]uint8 {
	i := s.img.PixOffset(x, y)
	return [3]uint8{s.img.Pix[i], s.img.Pix[i+1], s.img.Pix[i+2]}
}

// chroma is the largest channel difference between two pixels.
func chroma(a, b [3]uint8) int {
	d := 0
	for i := range a {
		d = max(d, int(max(a[i], b[i])-min(a[i], b[i])))
	}
	return d
}

// shotOK checks the capsule's pixels are where the HUD reports it, as tall as GTK laid it
// out. shoot already checked the frame is the whole output at 2×.
func (l *liveHUD) shotOK(s reviewShot, mon *gdk.Monitor) []string {
	var p []string
	g := mon.Geometry()
	if s.drawn.Empty() {
		return append(p, "the capture shows no capsule")
	}
	on := l.h.placed.On(g.Width(), g.Height())
	if want := image.Rect(on.X*s.scale, on.Y*s.scale, (on.X+on.W)*s.scale, (on.Y+on.H)*s.scale); !nearRect(s.drawn, want) {
		p = append(p, fmt.Sprintf("capsule pixels at %v, the placement says %v", s.drawn, want))
	}
	if got, want := s.drawn.Dy(), l.height()*s.scale; got < want-1 || got > want+1 {
		p = append(p, fmt.Sprintf("capsule is %d px high in the capture, GTK laid out %d px", got, want))
	}
	return p
}
