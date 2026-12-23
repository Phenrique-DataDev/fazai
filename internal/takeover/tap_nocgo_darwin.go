//go:build darwin && !cgo

package takeover

import (
	"context"
	"errors"
)

// ErrUnsupported means this build has no way to see the user's own input.
var ErrUnsupported = errors.New("takeover: this build can't watch the keyboard and mouse (built without cgo)")

// Runner has nothing to watch with. It reports that and fails, so whatever needs a healthy watcher
// before it acts does not act.
type Runner struct{}

// New returns a watcher that never becomes healthy.
func New() *Runner { return &Runner{} }

// Run reports the fault once and returns it.
func (*Runner) Run(ctx context.Context, _ func(Event), report func(Health)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	report(Health{Fault: ErrUnsupported.Error()})
	return ErrUnsupported
}

// Ready always fails: nothing watches.
func Ready() error { return tapReady() }
