package health

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The checks run against fake capabilities: macOS is asked nothing.
func macDesktop(caps func(context.Context) (error, error)) Report {
	return (&Checker{Probes: []Probe{DesktopProbe(DesktopOptions{Capabilities: caps})}}).Run(context.Background())
}

func TestMacDesktop(t *testing.T) {
	rep := macDesktop(func(context.Context) (error, error) { return nil, nil })
	if !rep.Healthy() || len(rep.Results) != 2 {
		t.Fatalf("%+v", rep)
	}
	in, cp := errors.New("no accessibility"), errors.New("no recording")
	rep = macDesktop(func(context.Context) (error, error) { return in, cp })
	i, _ := rep.Result(Input)
	c, _ := rep.Result(Capture)
	if rep.Healthy() || i.Status != Failed || !i.Required || i.Detail != in.Error() || !strings.Contains(i.Fix, "Accessibility") {
		t.Fatalf("%+v", i)
	}
	if c.Status != Failed || !c.Required || c.Detail != cp.Error() || !strings.Contains(c.Fix, "Screen & System Audio Recording") {
		t.Fatalf("%+v", c)
	}
	for _, r := range rep.Results {
		for _, w := range []string{"Windows", "Wayland", "compositor", "service"} {
			if strings.Contains(r.Summary+r.Fix, w) {
				t.Errorf("%q in %+v", w, r)
			}
		}
	}
}

// Without a check, or with one that outlives its time, nothing looks healthy.
func TestMacDesktopFailsClosed(t *testing.T) {
	if rep := macDesktop(nil); rep.Healthy() || len(rep.Results) != 2 {
		t.Fatalf("%+v", rep)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rep := (&Checker{Probes: []Probe{DesktopProbe(DesktopOptions{Capabilities: func(context.Context) (error, error) {
		cancel()
		return nil, nil
	}})}}).Run(ctx)
	if rep.Healthy() {
		t.Fatalf("a late answer was trusted: %+v", rep)
	}
}
