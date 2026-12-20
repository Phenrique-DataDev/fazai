//go:build !windows

package pagetest

import (
	"image"
	"image/color"
	"image/draw"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// loop stands in for the GTK main loop: idle queues, drain runs the queue on the caller,
// as the GTK thread would.
type loop struct {
	mu sync.Mutex
	q  []func()
}

func (l *loop) idle(fn func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.q = append(l.q, fn)
}

// take removes the queued callbacks without running them.
func (l *loop) take() []func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	q := l.q
	l.q = nil
	return q
}

func (l *loop) drain() int {
	q := l.take()
	for _, fn := range q {
		fn()
	}
	return len(q)
}

func TestGateRunsOnTheLoopNotInPost(t *testing.T) {
	l := &loop{}
	g := &gate{idle: l.idle}
	ran := 0
	if !g.post(func() { ran++ }) {
		t.Fatal("post on an open gate returned false")
	}
	if ran != 0 {
		t.Fatal("post ran fn itself instead of queueing it")
	}
	if n := l.drain(); n != 1 || ran != 1 {
		t.Fatalf("drained %d, ran %d; want 1 and 1", n, ran)
	}
}

func TestGateDropsWorkAfterClose(t *testing.T) {
	l := &loop{}
	g := &gate{idle: l.idle}
	ran := 0
	if !g.post(func() { ran++ }) {
		t.Fatal("post before close returned false")
	}
	g.close()
	if g.post(func() { ran++ }) {
		t.Error("post after close returned true")
	}
	if n := l.drain(); n != 1 {
		t.Errorf("%d callbacks queued, want only the one posted before close", n)
	}
	if ran != 0 {
		t.Errorf("%d callbacks ran after close, want none", ran)
	}
}

func TestGateRefusesNil(t *testing.T) {
	l := &loop{}
	g := &gate{idle: l.idle}
	if g.post(nil) {
		t.Error("post(nil) returned true")
	}
	if n := l.drain(); n != 0 {
		t.Errorf("post(nil) queued %d callbacks", n)
	}
}

// Workers post from many goroutines while the loop drains and the test closes the gate:
// every accepted post is queued exactly once, nothing runs after close. Each worker's
// first post is accepted and queued before close, so the drop path is always exercised;
// the rest race the drains and close.
func TestGateConcurrentPostsAndClose(t *testing.T) {
	l := &loop{}
	g := &gate{idle: l.idle}
	const workers, each = 8, 50
	var accepted, ran, lateRuns atomic.Int64
	var closed atomic.Bool
	fn := func() {
		ran.Add(1)
		if closed.Load() {
			lateRuns.Add(1)
		}
	}
	var first, wg sync.WaitGroup
	first.Add(workers)
	race := make(chan struct{})
	for range workers {
		wg.Go(func() {
			if g.post(fn) {
				accepted.Add(1)
			}
			first.Done()
			<-race
			for range each - 1 {
				if g.post(fn) {
					accepted.Add(1)
				}
			}
		})
	}
	first.Wait()
	if accepted.Load() < workers {
		t.Errorf("%d of the %d first posts accepted on an open gate", accepted.Load(), workers)
	}
	// The first posts stay queued across close: the loop only reaches them afterwards.
	held := l.take()
	if len(held) != workers {
		t.Errorf("%d first posts queued, want %d", len(held), workers)
	}
	close(race)
	queued := len(held)
	for range 5 {
		queued += l.drain()
	}
	g.close()
	closed.Store(true)
	wg.Wait()
	queued += l.drain()
	before := ran.Load()
	for _, fn := range held {
		fn()
	}
	if n := ran.Load() - before; n != 0 {
		t.Errorf("%d of the %d posts queued before close ran after it", n, len(held))
	}
	if int64(queued) != accepted.Load() {
		t.Errorf("queued %d callbacks, post accepted %d", queued, accepted.Load())
	}
	if lateRuns.Load() != 0 {
		t.Errorf("%d callbacks ran after close", lateRuns.Load())
	}
	if g.post(func() {}) {
		t.Error("post after close returned true")
	}
	t.Logf("accepted %d of %d posts, ran %d before close", accepted.Load(), workers*each, ran.Load())
}

var (
	testOut   = desktop.Output{Name: "HEADLESS-1", Logical: desktop.Rect{W: 800, H: 500}, Scale: 2}
	panelFill = color.RGBA{R: 36, G: 36, B: 36, A: 255}
)

// frame draws what Show puts on out: the panel fill over the output and the marker over
// the first sideW logical px of the top sideH logical px, at the output's scale.
func frame(out desktop.Output, pixW, pixH int, sideW, sideH float64, mark color.RGBA) desktop.Capture {
	img := image.NewRGBA(image.Rect(0, 0, pixW, pixH))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: panelFill}, image.Point{}, draw.Src)
	sx, sy := float64(pixW)/out.Logical.W, float64(pixH)/out.Logical.H
	side := image.Rect(0, 0, int(sideW*sx), int(sideH*sy))
	draw.Draw(img, side, &image.Uniform{C: mark}, image.Point{}, draw.Src)
	return desktop.Capture{Output: out, Image: img}
}

func good(out desktop.Output) desktop.Capture {
	return frame(out, int(out.Logical.W*out.Scale), int(out.Logical.H*out.Scale), style.SidebarW, out.Logical.H, marker)
}

func TestCheckFrame(t *testing.T) {
	moved := desktop.Output{Name: "HEADLESS-2", Logical: desktop.Rect{X: 800, Y: 100, W: 640, H: 400}, Scale: 2}
	off := marker
	off.B += markerTol + 1
	renamed := good(testOut)
	renamed.Output.Name = "HEADLESS-2"
	shifted := good(testOut)
	shifted.Output.Logical.X = 1
	rescaled := good(testOut)
	rescaled.Output.Scale = 1
	for _, c := range []struct {
		name string
		cap  desktop.Capture
		out  desktop.Output
		ok   bool
	}{
		// Positive controls: the frames Show produces pass, at the origin and elsewhere.
		{"good", good(testOut), testOut, true},
		{"good at an offset origin", good(moved), moved, true},
		{"marker within tolerance", frame(testOut, 1600, 1000, style.SidebarW, 500,
			color.RGBA{R: marker.R + markerTol, G: marker.G, B: marker.B - markerTol, A: 255}), testOut, true},

		{"another output", renamed, testOut, false},
		{"another geometry", shifted, testOut, false},
		{"another scale", rescaled, testOut, false},
		{"downscaled", frame(testOut, 800, 500, style.SidebarW, 500, marker), testOut, false},
		{"no image", desktop.Capture{Output: testOut}, testOut, false},
		{"sidebar narrower", frame(testOut, 1600, 1000, style.SidebarW-1, 500, marker), testOut, false},
		{"sidebar one wider", frame(testOut, 1600, 1000, style.SidebarW+1, 500, marker), testOut, false},
		{"sidebar half a logical px wider", frame(testOut, 1600, 1000, style.SidebarW+0.5, 500, marker), testOut, false},
		{"window shorter", frame(testOut, 1600, 1000, style.SidebarW, 490, marker), testOut, false},
		{"no window", frame(testOut, 1600, 1000, style.SidebarW, 500, panelFill), testOut, false},
		{"marker off by more than the tolerance", frame(testOut, 1600, 1000, style.SidebarW, 500, off), testOut, false},
	} {
		err := checkFrame(c.cap, c.out)
		if (err == nil) != c.ok {
			t.Errorf("%s: checkFrame = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestSameFrame(t *testing.T) {
	a := good(testOut)
	if err := sameFrame(a, good(testOut)); err != nil {
		t.Errorf("identical frames: %v", err)
	}
	b := good(testOut)
	b.Image.SetRGBA(1599, 999, color.RGBA{A: 255})
	if err := sameFrame(a, b); err == nil {
		t.Error("frames one pixel apart passed as the same")
	}
	if err := sameFrame(a, desktop.Capture{Output: testOut}); err == nil {
		t.Error("a missing image passed as the same frame")
	}
	if err := sameFrame(a, frame(testOut, 800, 500, style.SidebarW, 500, marker)); err == nil {
		t.Error("frames of different sizes passed as the same")
	}
}

func TestFocusedOutput(t *testing.T) {
	for _, c := range []struct {
		raw, want string
		ok        bool
	}{
		// Positive control: the shape swaymsg -r -t get_outputs prints.
		{`[{"name":"HEADLESS-3","focused":false},{"name":"HEADLESS-1","focused":true},{"name":"HEADLESS-2"}]`, "HEADLESS-1", true},
		{`[{"name":"HEADLESS-1","focused":false},{"name":"HEADLESS-2","focused":false}]`, "", false},
		{`[{"name":"HEADLESS-1","focused":true},{"name":"HEADLESS-2","focused":true}]`, "", false},
		{`[]`, "", false},
		{`{"name":"HEADLESS-1","focused":true}`, "", false},
		{`not json`, "", false},
	} {
		got, err := focusedOutput([]byte(c.raw))
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("focusedOutput(%s) = %q, %v; want %q, ok %v", c.raw, got, err, c.want, c.ok)
		}
	}
}
