package macos

import (
	"context"
	"errors"
)

// ProbeCapabilities reports why synthetic input and screen capture can't work in this session, nil
// where they can. It only asks macOS for facts: it sends nothing, captures nothing and never
// prompts for a permission.
func ProbeCapabilities(ctx context.Context) (input, capture error) {
	return probeCapabilities(ctx, nativeDesktop{})
}

// ProbeAccessibility reports why fazai can't read and act on apps through Accessibility, or nil. It
// asks only for the permission and contacts no app.
func ProbeAccessibility(ctx context.Context) error {
	return probeAccessibility(ctx, nativeDesktop{})
}

// passive is all a probe may ask of macOS. It has no way to prompt, capture or act.
type passive interface {
	session() sessionState
	allows(p permission) bool
	displays() ([]display, error)
}

func probeCapabilities(ctx context.Context, p passive) (input, capture error) {
	if err := ctx.Err(); err != nil {
		return err, err
	}
	session := p.session().err()
	input, capture = session, session
	if session == nil {
		if !p.allows(accessibility) {
			input = ErrAccessibility
		}
		capture = captureErr(p)
	}
	return input, capture
}

func captureErr(p passive) error {
	if !p.allows(screenRecording) {
		return ErrScreenRecording
	}
	ds, err := p.displays()
	if err != nil {
		return err
	}
	if len(layout(ds, nil)) == 0 {
		return errNoDisplays
	}
	return nil
}

func probeAccessibility(ctx context.Context, p passive) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.session().err(); err != nil {
		return err
	}
	if !p.allows(accessibility) {
		return ErrAccessibility
	}
	return nil
}

var errNoDisplays = errors.New("macos: no display is connected and awake")
