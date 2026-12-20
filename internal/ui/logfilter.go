//go:build !windows

package ui

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
)

// glibWriterPrefix names the package of gotk4's GLib log writer. gotk4 installs
// the process's only GLib writer in its init and forwards every record to
// slog.Default() from a closure in this package, so the record's PC (the caller
// of Logger.LogAttrs) tells GLib records apart from the daemon's own.
const glibWriterPrefix = "github.com/diamondburned/gotk4/pkg/glib/v2."

// debugEnv turns on every GLib level. gotk4 still drops GLib debug records of a
// named domain unless G_MESSAGES_DEBUG lists it (or "all"), before slog sees them.
const debugEnv = "FAZAI_DEBUG"

var glibLogOnce sync.Once

// installGLibLogFilter wraps the current slog default once per process so GLib
// diagnostics are limited to warnings and above, or all levels with FAZAI_DEBUG=1.
func installGLibLogFilter() {
	glibLogOnce.Do(func() {
		if _, err := installLogFilter(glibDebugEnabled()); err != nil {
			slog.Warn("ui: log records held while installing the GLib log filter failed to write", "err", err)
		}
	})
}

func glibDebugEnabled() bool { return os.Getenv(debugEnv) == "1" }

// installLogFilter makes the slog default a glibLogFilter around the previous
// default and returns a function restoring both slog and the log package.
//
// slog.SetDefault points the log package's writer at the new handler. When the
// previous handler is slog's built-in one, which itself writes through the log
// package under the same mutex, a log.Print would loop back into that mutex and
// deadlock. So the log package's writer and flags are put back right after, and
// until then the filter holds records instead of forwarding them: a log.Print in
// that window reaches the filter with the log mutex held, and must not call back
// into the log package. Held records are forwarded once the writer is restored,
// so none are lost, and log.Print and the daemon's own format stay as before.
// The error joins whatever the next handler returned for held records.
func installLogFilter(debug bool) (restore func(), err error) {
	prev := slog.Default()
	w, flags := log.Writer(), log.Flags()
	g := &logGate{}
	slog.SetDefault(slog.New(&glibLogFilter{next: prev.Handler(), debug: debug, gate: g}))
	// SetOutput takes the log mutex, so it returns only after any log.Print that
	// went through the filter has finished; none can reach it afterwards.
	log.SetOutput(w)
	log.SetFlags(flags)
	err = g.open()
	return func() {
		slog.SetDefault(prev)
		log.SetOutput(w)
		log.SetFlags(flags)
	}, err
}

// logGate holds records reaching a newly installed filter until the log
// package no longer routes through it.
type logGate struct {
	opened atomic.Bool
	mu     sync.Mutex
	held   []heldRecord
}

type heldRecord struct {
	ctx  context.Context
	next slog.Handler
	r    slog.Record
}

// hold queues r for next and reports true while the gate is closed.
func (g *logGate) hold(ctx context.Context, next slog.Handler, r slog.Record) bool {
	if g == nil || g.opened.Load() {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opened.Load() {
		return false
	}
	g.held = append(g.held, heldRecord{ctx: ctx, next: next, r: r.Clone()})
	return true
}

// open forwards held records in arrival order, then lets records through
// directly. The next handler runs without mu held, since it may log again;
// records arriving meanwhile are held and forwarded in a later round, so they
// stay behind the earlier ones. The gate opens once a round finds none.
func (g *logGate) open() error {
	var errs []error
	for {
		g.mu.Lock()
		held := g.held
		g.held = nil
		if len(held) == 0 {
			g.opened.Store(true)
			g.mu.Unlock()
			return errors.Join(errs...)
		}
		g.mu.Unlock()
		for _, h := range held {
			if err := h.next.Handle(h.ctx, h.r); err != nil {
				errs = append(errs, err)
			}
		}
	}
}

// glibLogFilter passes the daemon's records through untouched and applies the
// GLib level policy to records from gotk4's writer.
type glibLogFilter struct {
	next  slog.Handler
	debug bool
	gate  *logGate // shared by derived handlers; nil means always open
}

// Enabled reports the next handler's answer, except in debug mode, where a GLib
// record of any level must reach Handle; Enabled is not told the record's origin.
func (h *glibLogFilter) Enabled(ctx context.Context, level slog.Level) bool {
	return h.debug || h.next.Enabled(ctx, level)
}

func (h *glibLogFilter) Handle(ctx context.Context, r slog.Record) error {
	if isGLibRecord(r.PC) {
		if !h.debug && r.Level < slog.LevelWarn {
			return nil
		}
		// In debug mode GLib records bypass the next handler's level so GLib
		// info and debug show even on the default Info handler.
		if !h.debug && !h.next.Enabled(ctx, r.Level) {
			return nil
		}
	} else if h.debug && !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	if h.gate.hold(ctx, h.next, r) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h *glibLogFilter) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	return &glibLogFilter{next: h.next.WithAttrs(attrs), debug: h.debug, gate: h.gate}
}

func (h *glibLogFilter) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &glibLogFilter{next: h.next.WithGroup(name), debug: h.debug, gate: h.gate}
}

// isGLibRecord reports whether pc lies in gotk4's GLib package. A zero PC (the
// log package bridge, or a handler that does not record one) is the daemon's.
func isGLibRecord(pc uintptr) bool {
	if pc == 0 {
		return false
	}
	frame, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	return strings.HasPrefix(frame.Function, glibWriterPrefix)
}
