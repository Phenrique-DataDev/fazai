//go:build !windows

package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func runWayland(t *testing.T, ctx context.Context, in, cp error, e map[string]string) (Result, Result) {
	t.Helper()
	p := WaylandProbe(WaylandOptions{
		Capabilities: func(context.Context) (error, error) { return in, cp },
		Getenv:       env(e),
	})
	rep := (&Checker{Probes: []Probe{p}}).Run(ctx)
	i, _ := rep.Result(Input)
	c, _ := rep.Result(Capture)
	return i, c
}

func TestWaylandAllAvailable(t *testing.T) {
	i, c := runWayland(t, context.Background(), nil, nil, nil)
	if i.Status != OK || c.Status != OK || !i.Required || !c.Required {
		t.Fatalf("%+v %+v", i, c)
	}
}

func TestWaylandMissingProtocolsAreReportedSeparately(t *testing.T) {
	i, c := runWayland(t, context.Background(), nil, fmt.Errorf("%w: no screencopy", desktop.ErrUnsupported), nil)
	if i.Status != OK || c.Status != Failed || !strings.Contains(c.Summary, "screencopy") {
		t.Fatalf("%+v %+v", i, c)
	}
	i, c = runWayland(t, context.Background(), wayland.ErrInputUnavailable, nil, nil)
	if i.Status != Failed || !strings.Contains(i.Summary, "virtual pointer or keyboard") || c.Status != OK {
		t.Fatalf("%+v %+v", i, c)
	}
}

func TestWaylandCompositorHints(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"niri socket", map[string]string{"NIRI_SOCKET": "/run/user/1000/niri.sock"}, "niri session"},
		{"niri desktop", map[string]string{"XDG_CURRENT_DESKTOP": "niri"}, "niri session"},
		{"gnome", map[string]string{"XDG_CURRENT_DESKTOP": "ubuntu:GNOME"}, "GNOME and KDE"},
		{"kde", map[string]string{"XDG_CURRENT_DESKTOP": "KDE"}, "GNOME and KDE"},
		{"other", map[string]string{"XDG_CURRENT_DESKTOP": "river"}, "such as niri or sway"},
		{"unknown", nil, "such as niri or sway"},
	}
	for _, c := range cases {
		i, cp := runWayland(t, context.Background(), wayland.ErrInputUnavailable, desktop.ErrUnsupported, c.env)
		if !strings.Contains(i.Fix, c.want) || !strings.Contains(cp.Fix, c.want) {
			t.Errorf("%s: input fix %q, capture fix %q, want %q", c.name, i.Fix, cp.Fix, c.want)
		}
	}
}

func TestWaylandNoSession(t *testing.T) {
	err := fmt.Errorf("dial: %w", wire.ErrUnavailable)
	i, c := runWayland(t, context.Background(), err, err, nil)
	for _, r := range []Result{i, c} {
		if r.Status != Failed || !strings.Contains(r.Summary, "No Wayland session") || !strings.Contains(r.Fix, "WAYLAND_DISPLAY") {
			t.Fatalf("%+v", r)
		}
	}
}

func TestWaylandOtherErrorAndTimeout(t *testing.T) {
	i, _ := runWayland(t, context.Background(), errors.New("protocol error: bad"), nil, nil)
	if i.Status != Failed || !strings.Contains(i.Summary, "Couldn't ask the compositor") || !strings.Contains(i.Detail, "bad") {
		t.Fatalf("%+v", i)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	<-ctx.Done()
	i, c := runWayland(t, ctx, context.DeadlineExceeded, context.DeadlineExceeded, nil)
	if !strings.Contains(i.Summary, "in time") || !strings.Contains(c.Summary, "in time") {
		t.Fatalf("%+v %+v", i, c)
	}
}

func TestA11y(t *testing.T) {
	run := func(ctx context.Context, dial func(context.Context) error) Result {
		r, _ := (&Checker{Probes: []Probe{A11yProbe(dial)}}).Run(ctx).Result(A11y)
		return r
	}
	if r := run(context.Background(), nil); r.Status != Skipped || r.Required {
		t.Fatalf("nil dial: %+v", r)
	}
	if r := run(context.Background(), func(context.Context) error { return nil }); r.Status != OK || r.Required {
		t.Fatalf("ok: %+v", r)
	}
	r := run(context.Background(), func(context.Context) error { return errors.New("no bus") })
	if r.Status != Failed || r.Required || !strings.Contains(r.Fix, "screenshots") || r.Detail != "no bus" {
		t.Fatalf("err: %+v", r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	r = run(ctx, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	if r.Status != Failed || !strings.Contains(r.Summary, "in time") {
		t.Fatalf("timeout: %+v", r)
	}
	// An optional failure doesn't make a report unhealthy.
	rep := Report{Results: []Result{r}}
	if !rep.Healthy() {
		t.Fatal("a11y failure marked the report unhealthy")
	}
}
