package winhud

import (
	"context"
	"fmt"
	"log/slog"
)

// onGuard sets what must succeed before any guard's callback may run: the loop gives its
// system-wide shortcuts back there. UI thread.
func (o *overlay) onGuard(release func() error) { o.beforeGuard = release }

// releaseForGuard runs the loop's release at the start of an acquisition. UI thread.
func (o *overlay) releaseForGuard() error {
	if o.beforeGuard == nil {
		return nil
	}
	if err := o.beforeGuard(); err != nil {
		return fmt.Errorf("winhud: release shortcuts for a guard: %w", err)
	}
	return nil
}

// onScreen reports ref's surface visible, as last confirmed, with no guard held, being acquired
// or owed a restoration. UI thread.
func (o *overlay) onScreen(ref intent) bool {
	s, ok := ref.(*surfaceRef)
	return ok && s.o == o && !s.gone && s.shownNow() && s.want() && o.inputAllowed()
}

// flushed has the compositor present the changes made so far and answers once on the returned
// channel. The wait is off the UI thread and lasts one flush; the channel holds the answer, so
// it survives a wake that could not be queued and a loop that no longer reads it.
func (o *overlay) flushed() <-chan error {
	res := make(chan error, 1)
	go func() {
		if err := o.stillRunning(context.Background()); err != nil {
			res <- err
			return
		}
		if c, ok := o.d.Platform.(screenConfirmer); ok {
			res <- c.confirm()
		} else {
			res <- o.d.Platform.flush()
		}
		// Only a wake: the settle after it reads the channel.
		if err := o.d.Post(func() {}); err != nil {
			slog.Debug("winhud: wake for a presented page", "err", err)
		}
	}()
	return res
}
