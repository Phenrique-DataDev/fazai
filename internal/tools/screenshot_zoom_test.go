package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
)

func TestFitImage(t *testing.T) {
	cases := []struct {
		w, h, edge, tokens int
		ww, wh             int
	}{
		// The API's own examples (standard tier): fitImage must agree with its resize exactly.
		{1075, 1520, 1568, 1568, 924, 1307},
		{1920, 1080, 1568, 1568, 1456, 819},
		{200, 200, 1568, 1568, 200, 200},
		// fazai's cap: 16:9 and 16:10 keep the old 1280-wide images.
		{2560, 1440, maxImageEdge, maxImageTokens, 1280, 720},
		{1920, 1200, maxImageEdge, maxImageTokens, 1280, 800},
	}
	for _, c := range cases {
		if w, h := fitImage(c.w, c.h, c.edge, c.tokens); w != c.ww || h != c.wh {
			t.Errorf("fitImage(%d,%d,%d,%d) = %dx%d, want %dx%d", c.w, c.h, c.edge, c.tokens, w, h, c.ww, c.wh)
		}
	}
	// 4:3, 5:4, square and portrait monitors: the edge cap alone gave images over the token
	// budget, which the API would downscale again behind fazai's back.
	for _, sz := range [][2]int{{2048, 1536}, {1280, 1024}, {2560, 2048}, {1600, 1600}, {1440, 2560}, {1200, 1920}} {
		w, h := fitImage(sz[0], sz[1], maxImageEdge, maxImageTokens)
		if imageTokens(w, h) > maxImageTokens || max(w, h) > maxImageEdge {
			t.Errorf("%v → %dx%d costs %d tokens", sz, w, h, imageTokens(w, h))
		}
		if imageTokens(w+1, h+1) <= maxImageTokens && max(w+1, h+1) <= maxImageEdge {
			t.Errorf("%v → %dx%d is not the largest fit", sz, w, h)
		}
	}
}

func TestScreenshotFourByThreeStaysInBudget(t *testing.T) {
	d := newDeps(t)
	d.scr.Layout = []desktop.Output{{Name: "VGA-1", Logical: desktop.Rect{W: 2048, H: 1536}, Scale: 1, Focused: true}}
	w, h := decodeImage(t, d.shoot(t, ""))
	if imageTokens(w, h) > maxImageTokens {
		t.Fatalf("4:3 screenshot %dx%d costs %d tokens, over %d", w, h, imageTokens(w, h), maxImageTokens)
	}
}

func TestZoomShowsNativePixelsAndRegroundsClicks(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "") // eDP-1: 1536x960 logical at 1.25 → 1920x1200 captured → 1280x800 image
	res := d.run(t, "screenshot", `{"x":640,"y":400,"width":320,"height":200}`)
	// Logical box (768,480) 384x240 → 480x300 captured pixels, sent unscaled.
	w, h := decodeImage(t, res)
	if w != 480 || h != 300 {
		t.Fatalf("zoom image %dx%d, want 480x300", w, h)
	}
	if !strings.Contains(res.Content[0].Text, "zoom of output eDP-1: logical rect (768,480) 384x240") {
		t.Fatalf("inventory does not describe the zoom:\n%s", res.Content[0].Text)
	}
	// Pointer pixels now refer to the zoomed image.
	p := d.prepare(t, "click", `{"x":240,"y":150}`)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "click 960,600 left x1" {
		t.Fatalf("input %v, want click 960,600 left x1", got)
	}
	// The zoom is the output's last screenshot: its own bounds limit pointer pixels.
	if _, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":600,"y":10}`)); err == nil {
		t.Fatal("a pixel outside the zoomed image must be rejected")
	}
}

func TestZoomOfZoom(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	d.run(t, "screenshot", `{"x":640,"y":400,"width":320,"height":200}`)
	res := d.run(t, "screenshot", `{"x":0,"y":0,"width":240,"height":150}`)
	if w, h := decodeImage(t, res); w != 240 || h != 150 {
		t.Fatalf("zoom of zoom %dx%d, want 240x150", w, h)
	}
	if !strings.Contains(res.Content[0].Text, "logical rect (768,480) 192x120") {
		t.Fatalf("inventory:\n%s", res.Content[0].Text)
	}
}

func TestZoomRejections(t *testing.T) {
	prep := func(d *deps, args string) error {
		_, err := d.reg.Prepare(context.Background(), "screenshot", json.RawMessage(args))
		return err
	}
	d := newDeps(t)
	if err := prep(d, `{"x":0,"y":0,"width":100,"height":100}`); err == nil {
		t.Fatal("a zoom needs an earlier screenshot to draw its box on")
	}
	d.shoot(t, "")
	for _, args := range []string{
		`{"x":0,"y":0,"width":100}`,                              // partial box
		`{"x":1200,"y":0,"width":100,"height":100}`,              // reaches past the right edge
		`{"x":-1,"y":0,"width":100,"height":100}`,                // negative origin
		`{"x":0,"y":0,"width":0,"height":100}`,                   // empty
		`{"x":0,"y":0,"width":100,"height":100,"output":"DP-7"}`, // DP-7 was never captured
	} {
		if err := prep(d, args); err == nil {
			t.Errorf("%s: want error", args)
		}
	}

	// A box too small to read is refused when captured.
	p := d.prepare(t, "screenshot", `{"x":10,"y":10,"width":5,"height":5}`)
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "at least") {
		t.Fatalf("tiny zoom: err %v", err)
	}

	// The output moved between the screenshot and the zoom: the box no longer means anything.
	d = newDeps(t)
	d.shoot(t, "")
	p = d.prepare(t, "screenshot", `{"x":0,"y":0,"width":200,"height":200}`)
	moved := fake.Outputs()
	moved[0].Logical.X = 10
	d.scr.Layout = moved
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("moved output: err %v", err)
	}
}
