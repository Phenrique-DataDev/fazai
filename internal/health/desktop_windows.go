//go:build windows

package health

import "context"

// DesktopOptions configures DesktopProbe.
type DesktopOptions struct {
	// Capabilities reports whether synthetic input and screen capture can work in this session
	// (win32.ProbeCapabilities in production). It never sends input or keeps a capture.
	Capabilities func(ctx context.Context) (input, capture error)
}

// DesktopProbe is the Windows counterpart of WaylandProbe: the interactive desktop must accept
// SendInput and allow screen capture. Both fail in a service session or on a locked workstation.
func DesktopProbe(o DesktopOptions) Probe {
	return Probe{Checks: []Check{Input, Capture}, Run: func(ctx context.Context) []Result {
		in, cp := o.Capabilities(ctx)
		return []Result{
			desktopResult(ctx, Input, in, "Windows accepts synthetic pointer and keyboard input",
				"Windows refused synthetic input",
				"Run fazai in your own signed-in desktop session, not as a service or over a disconnected remote session."),
			desktopResult(ctx, Capture, cp, "Windows allows screen capture",
				"The screen can't be captured",
				"Unlock the session and run fazai on the interactive desktop."),
		}
	}}
}

func desktopResult(ctx context.Context, c Check, err error, okText, failText, fix string) Result {
	r := Result{Check: c, Required: true}
	switch {
	case err == nil:
		r.Status, r.Summary = OK, okText
	case ctx.Err() != nil:
		r.Status, r.Summary = Failed, "The desktop check didn't finish in time"
		r.Detail = ctx.Err().Error()
	default:
		r.Status, r.Summary, r.Fix, r.Detail = Failed, failText, fix, err.Error()
	}
	return r
}

// A11yProbe checks that UI Automation answers. nil reports the check as skipped: without it
// fazai works from screenshots alone.
func A11yProbe(dial func(ctx context.Context) error) Probe {
	return Probe{Checks: []Check{A11y}, Run: func(ctx context.Context) []Result {
		r := Result{Check: A11y}
		if dial == nil {
			r.Status, r.Summary = Skipped, "UI Automation isn't used by this build yet"
			return []Result{r}
		}
		if err := dial(ctx); err != nil {
			r.Status, r.Summary = Failed, "UI Automation isn't available"
			r.Fix = "Optional: fazai works from screenshots without it."
			r.Detail = err.Error()
		} else {
			r.Status, r.Summary = OK, "UI Automation reachable"
		}
		return []Result{r}
	}}
}
