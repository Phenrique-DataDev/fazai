package ax

import (
	"context"
	"os"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Config tunes a Backend.
type Config struct {
	// Windows supplies the focused window and the windows of a process, with their bounds.
	Windows desktop.Windows
	// Session says why fazai must not act in this login session (a locked screen), or nil. It is
	// asked before every request.
	Session func() error
	// Act says why fazai must not act right now, such as takeover detection being down, or nil. It
	// is asked right before every change. New refuses every change without one.
	Act func() error
	// Timeout bounds one snapshot (default 8 s); OpTimeout one Do or SetText (default 10 s).
	Timeout   time.Duration
	OpTimeout time.Duration
}

// Backend implements desktop.A11y with the macOS Accessibility API. It never asks for the
// permission: without it every call fails with ErrPermission. It is safe for concurrent use.
type Backend struct {
	e *engine[element]
}

var _ desktop.A11y = (*Backend)(nil)

// New returns a Backend. Nothing is contacted before the first call.
func New(cfg Config) *Backend {
	cfg.Act = required(cfg.Act)
	return &Backend{e: newEngine[element](native{}, cfg, os.Getpid())}
}

// Snapshot reads the pruned tree of the focused window (q.PID 0) or of a window of q.PID, followed
// by the application's menu bar.
func (b *Backend) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	return b.e.Snapshot(ctx, q)
}

// Do performs an action the node advertised, or "focus" on a focusable node. An error that wraps
// ErrActionUnconfirmed means the action may have happened.
func (b *Backend) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	return b.e.Do(ctx, snapshotID, ref, action)
}

// SetText replaces an editable node's text. Errors are as in Do.
func (b *Backend) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	return b.e.SetText(ctx, snapshotID, ref, text)
}

// Close releases every element. Later calls fail.
func (b *Backend) Close() error { return b.e.Close() }

// Focuser brings windows of other applications to the front.
type Focuser struct {
	f *focuser[element]
}

// NewFocuser returns a Focuser. session and act are as in Config.
func NewFocuser(session, act func() error) *Focuser {
	return &Focuser{f: newFocuser[element](native{}, session, required(act), os.Getpid())}
}

// required is act, or a refusal when nobody supplied one.
func required(act func() error) func() error {
	if act != nil {
		return act
	}
	return func() error { return errNoActCheck }
}

// Focus raises and focuses a window and checks that it really has the focus. confirm, if set, must
// agree too.
func (f *Focuser) Focus(ctx context.Context, w Window, confirm func() (bool, error)) error {
	return f.f.Focus(ctx, w, confirm)
}

// Lists tells which of an application's windows Accessibility lists too. See focuser.Lists.
func (f *Focuser) Lists(ctx context.Context, ws []Window) ([]bool, error) {
	return f.f.Lists(ctx, ws)
}

// Trusted reports whether macOS lets fazai use Accessibility. It never prompts.
func Trusted() bool { return native{}.trusted() }

// FrontmostPID asks Accessibility which application has the keyboard focus, or 0 when it can't
// tell. It needs the permission and waits at most a messaging timeout.
func FrontmostPID() int {
	if !Trusted() {
		return 0
	}
	return frontmostPID()
}
