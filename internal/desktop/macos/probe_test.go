package macos

import (
	"context"
	"errors"
	"testing"
)

// A probe asks for facts only: it neither captures nor contacts an app.
func TestProbes(t *testing.T) {
	for name, c := range map[string]struct {
		change             func(f *fakeSystem)
		input, screen, a11 error
	}{
		"all allowed":         {},
		"nothing allowed":     {func(f *fakeSystem) { f.allowed = Permissions{} }, ErrAccessibility, ErrScreenRecording, ErrAccessibility},
		"no screen recording": {func(f *fakeSystem) { f.allowed.ScreenRecording = false }, nil, ErrScreenRecording, nil},
		"locked":              {func(f *fakeSystem) { f.state.locked = true }, ErrLocked, ErrLocked, ErrLocked},
		"other user":          {func(f *fakeSystem) { f.state.onConsole = false }, ErrNotOnConsole, ErrNotOnConsole, ErrNotOnConsole},
		"no display":          {func(f *fakeSystem) { f.ds = nil }, nil, errNoDisplays, nil},
		"displays fail":       {func(f *fakeSystem) { f.dsErr = errBoom }, nil, errBoom, nil},
	} {
		f := mac()
		if c.change != nil {
			c.change(f)
		}
		in, cp := probeCapabilities(ctxBG, f)
		a := probeAccessibility(ctxBG, f)
		if !errors.Is(in, c.input) || !errors.Is(cp, c.screen) || !errors.Is(a, c.a11) {
			t.Errorf("%s: %v / %v / %v", name, in, cp, a)
		}
		if f.captures != 0 || f.axAsked != 0 {
			t.Errorf("%s: a probe did more than ask", name)
		}
	}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	in, cp := probeCapabilities(ctx, mac())
	if a := probeAccessibility(ctx, mac()); in == nil || cp == nil || a == nil {
		t.Error("a cancelled probe succeeded")
	}
}
