//go:build !windows

package health

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

// WaylandOptions configures WaylandProbe.
type WaylandOptions struct {
	// Capabilities reports input and capture availability from the advertised protocols only
	// (wayland.ProbeCapabilities in production).
	Capabilities func(ctx context.Context) (input, capture error)
	// Getenv selects the compositor hint; default os.Getenv.
	Getenv func(string) string
}

// WaylandProbe checks that the compositor offers virtual input and screen capture. It reads the
// protocol list only: it never creates a virtual device, sends a key or takes a screenshot.
func WaylandProbe(o WaylandOptions) Probe {
	return Probe{Checks: []Check{Input, Capture}, Run: func(ctx context.Context) []Result {
		caps := o.Capabilities
		if caps == nil {
			caps = wayland.ProbeCapabilities
		}
		getenv := o.Getenv
		if getenv == nil {
			getenv = os.Getenv
		}
		in, cp := caps(ctx)
		hint := compositorHint(getenv)
		return []Result{
			protocolResult(ctx, Input, in, "Compositor offers virtual pointer and keyboard", "The compositor has no virtual pointer or keyboard", hint, wayland.ErrInputUnavailable),
			protocolResult(ctx, Capture, cp, "Compositor offers screen capture", "The compositor can't capture the screen (no screencopy)", hint, desktop.ErrUnsupported),
		}
	}}
}

func protocolResult(ctx context.Context, c Check, err error, okText, missing, hint string, missingErr error) Result {
	r := Result{Check: c, Required: true}
	switch {
	case err == nil:
		r.Status, r.Summary = OK, okText
	case ctx.Err() != nil:
		r.Status, r.Summary = Failed, "The compositor didn't answer in time"
		r.Fix, r.Detail = "Check that your session isn't frozen, then check again.", ctx.Err().Error()
	case errors.Is(err, wire.ErrUnavailable):
		r.Status, r.Summary = Failed, "No Wayland session found"
		r.Fix = "Run fazai inside your Wayland session; WAYLAND_DISPLAY isn't set or can't be reached."
		r.Detail = err.Error()
	case errors.Is(err, missingErr):
		r.Status, r.Summary, r.Fix = Failed, missing, hint
	default:
		r.Status, r.Summary = Failed, "Couldn't ask the compositor what it supports"
		r.Detail = err.Error()
	}
	return r
}

// compositorHint says what to do when protocols are missing, from the session's desktop name.
func compositorHint(getenv func(string) string) string {
	desktopName := strings.ToLower(getenv("XDG_CURRENT_DESKTOP"))
	switch {
	case getenv("NIRI_SOCKET") != "" || strings.Contains(desktopName, "niri"):
		return "niri offers these; check that fazai runs inside the niri session you are using."
	case strings.Contains(desktopName, "gnome"), strings.Contains(desktopName, "kde"):
		return "GNOME and KDE don't offer them. fazai works on niri, sway and other wlroots compositors."
	}
	return "fazai needs a compositor with virtual pointer, virtual keyboard and screencopy, such as niri or sway."
}

// A11yProbe checks that the accessibility bus can be reached. dial connects (and closes) via the
// AT-SPI package once it exists; nil reports the check as skipped. The feature is optional:
// without it fazai works from screenshots alone.
func A11yProbe(dial func(ctx context.Context) error) Probe {
	return Probe{Checks: []Check{A11y}, Run: func(ctx context.Context) []Result {
		r := Result{Check: A11y}
		switch {
		case dial == nil:
			r.Status, r.Summary = Skipped, "Accessibility bus isn't checked in this build"
		default:
			if err := dial(ctx); err != nil {
				r.Status, r.Summary = Failed, "The accessibility bus isn't available"
				r.Fix = "Optional: start at-spi2-core to let fazai read window text; fazai works from screenshots without it."
				r.Detail = err.Error()
				if ctx.Err() != nil {
					r.Summary = "The accessibility bus didn't answer in time"
				}
			} else {
				r.Status, r.Summary = OK, "Accessibility bus reachable"
			}
		}
		return []Result{r}
	}}
}
