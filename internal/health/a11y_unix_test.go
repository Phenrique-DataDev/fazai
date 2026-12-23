//go:build !windows

package health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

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
