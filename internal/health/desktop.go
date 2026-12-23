//go:build windows || darwin

package health

import "context"

// DesktopOptions configures DesktopProbe.
type DesktopOptions struct {
	// Capabilities reports whether synthetic input and screen capture can work in this session
	// (win32.ProbeCapabilities or macos.ProbeCapabilities in production, passed by the caller). It
	// never sends input, keeps no pixels and never prompts. nil fails both checks: the probe never
	// picks a native check on its own.
	Capabilities func(ctx context.Context) (input, capture error)
}

// desktopText is what the desktop checks say on one platform. The check logic is the same.
type desktopText struct {
	inputOK, inputFailed, inputFix       string
	captureOK, captureFailed, captureFix string
	lateFix                              string
}

// DesktopProbe is the Windows and macOS counterpart of WaylandProbe: fazai must run in the session
// the user is working in, where it can send input to windows and read the screen. Both checks fail
// in a locked or background session.
func DesktopProbe(o DesktopOptions) Probe {
	return Probe{Checks: []Check{Input, Capture}, Run: func(ctx context.Context) []Result {
		if o.Capabilities == nil {
			const detail = "no desktop capability check is configured"
			return []Result{
				{Check: Input, Required: true, Status: Failed, Summary: "Virtual input can't be checked", Detail: detail},
				{Check: Capture, Required: true, Status: Failed, Summary: "Screen capture can't be checked", Detail: detail},
			}
		}
		in, cp := o.Capabilities(ctx)
		t := platformDesktop
		return []Result{
			desktopResult(ctx, Input, in, t.inputOK, t.inputFailed, t.inputFix),
			desktopResult(ctx, Capture, cp, t.captureOK, t.captureFailed, t.captureFix),
		}
	}}
}

func desktopResult(ctx context.Context, c Check, err error, okText, failText, fix string) Result {
	r := Result{Check: c, Required: true}
	switch {
	case err == nil && ctx.Err() == nil:
		r.Status, r.Summary = OK, okText
	case ctx.Err() != nil:
		r.Status, r.Summary = Failed, "The desktop didn't answer in time"
		r.Fix, r.Detail = platformDesktop.lateFix, ctx.Err().Error()
	default:
		r.Status, r.Summary, r.Fix, r.Detail = Failed, failText, fix, err.Error()
	}
	return r
}
