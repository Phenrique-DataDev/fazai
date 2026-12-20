//go:build !windows

package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/diamondburned/gotk4/pkg/glib/v2"
)

// lockedBuffer is a bytes.Buffer safe for the log package's and slog's writers.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// keepLogState restores the slog default and the log package's writer, flags and
// prefix when the test ends, whatever the test installed.
func keepLogState(t *testing.T) {
	t.Helper()
	prev := slog.Default()
	w, flags, prefix := log.Writer(), log.Flags(), log.Prefix()
	t.Cleanup(func() {
		slog.SetDefault(prev)
		log.SetOutput(w)
		log.SetFlags(flags)
		log.SetPrefix(prefix)
	})
}

// withinDeadline runs fn and fails if it does not return in time, as a log call
// stuck on the log package's mutex would.
func withinDeadline(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return: a log call is stuck (deadlock)", what)
	}
}

// glibEmit logs through GLib itself, so the record reaches slog through
// gotk4's writer exactly as GTK's own warnings do.
func glibEmit(domain string, level glib.LogLevelFlags, msg string) {
	fields := glib.NewVariantDict(nil)
	fields.InsertValue("MESSAGE", glib.NewVariantString(msg))
	glib.LogVariant(domain, level, fields.End())
}

type jsonRecord map[string]any

func (r jsonRecord) msg() string   { s, _ := r["msg"].(string); return s }
func (r jsonRecord) level() string { s, _ := r["level"].(string); return s }

func parseJSONLines(t *testing.T, out string) []jsonRecord {
	t.Helper()
	var recs []jsonRecord
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var rec jsonRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse %q: %v", line, err)
		}
		recs = append(recs, rec)
	}
	return recs
}

func messages(recs []jsonRecord, prefix string) []string {
	var out []string
	for _, r := range recs {
		if strings.HasPrefix(r.msg(), prefix) {
			out = append(out, r.msg())
		}
	}
	return out
}

func findRecord(t *testing.T, recs []jsonRecord, msg string) jsonRecord {
	t.Helper()
	for _, r := range recs {
		if r.msg() == msg {
			return r
		}
	}
	t.Fatalf("no record %q in %v", msg, recs)
	return nil
}

// recordingHandler keeps every record it is given, at every level.
type recordingHandler struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r.Clone())
	return nil
}
func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordingHandler) byMessage(t *testing.T, msg string) slog.Record {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.recs {
		if r.Message == msg {
			return r
		}
	}
	t.Fatalf("no record %q", msg)
	return slog.Record{}
}

// The classifier is checked against records as they are really emitted: by
// GLib through gotk4's writer, and by daemon code through slog and the log
// package. No test hook stands in for either side.
func TestGLibRecordClassifierOnEmittedRecords(t *testing.T) {
	keepLogState(t)
	rec := &recordingHandler{}
	slog.SetDefault(slog.New(rec))

	glibEmit("", glib.LogLevelWarning, "2f classify glib")
	glibEmit("fazai-test", glib.LogLevelCritical, "2f classify glib domain")
	slog.Warn("2f classify slog")
	slog.Default().With("a", 1).WithGroup("g").Error("2f classify derived")
	log.Print("2f classify log")

	for _, c := range []struct {
		msg  string
		glib bool
	}{
		{"2f classify glib", true},
		{"2f classify glib domain", true},
		{"2f classify slog", false},
		{"2f classify derived", false},
		{"2f classify log", false},
	} {
		r := rec.byMessage(t, c.msg)
		if got := isGLibRecord(r.PC); got != c.glib {
			t.Errorf("%q (pc %#x): isGLibRecord = %v, want %v", c.msg, r.PC, got, c.glib)
		}
	}
	if isGLibRecord(0) {
		t.Error("a record without a PC must count as the daemon's")
	}
}

// Real GLib records at every level that gotk4 forwards, filtered by the policy:
// warnings and above by default, everything with debug on. Daemon records keep
// their own level, and attributes of the previous default reach GLib records.
func TestGLibLogFilterLevelsThroughGotk4(t *testing.T) {
	domainDebug := false
	for _, d := range strings.Fields(os.Getenv("G_MESSAGES_DEBUG")) {
		if d == "all" || d == "fazai-test" {
			domainDebug = true
		}
	}

	for _, c := range []struct {
		name  string
		debug bool
		want  []string
	}{
		{"default", false, []string{"2f warning", "2f critical"}},
		{"debug", true, []string{"2f debug", "2f info", "2f message", "2f warning", "2f critical"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			keepLogState(t)
			var out lockedBuffer
			// The previous default models the daemon's: Info and up, with an attribute.
			slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo})).With("svc", "fazai"))
			restore, err := installLogFilter(c.debug)
			if err != nil {
				t.Fatalf("install: %v", err)
			}
			defer restore()

			glibEmit("", glib.LogLevelDebug, "2f debug")
			glibEmit("", glib.LogLevelInfo, "2f info")
			glibEmit("", glib.LogLevelMessage, "2f message")
			glibEmit("fazai-test", glib.LogLevelWarning, "2f warning")
			glibEmit("", glib.LogLevelCritical, "2f critical")
			// gotk4 drops a named domain's debug before slog unless G_MESSAGES_DEBUG lists it.
			glibEmit("fazai-test", glib.LogLevelDebug, "2f domain debug")
			slog.Debug("daemon debug")
			slog.Info("daemon info")

			recs := parseJSONLines(t, out.String())
			want := slices.Clone(c.want)
			if c.debug && domainDebug {
				want = append(want, "2f domain debug")
			}
			if got := messages(recs, "2f "); !slices.Equal(got, want) {
				t.Errorf("GLib records %q, want %q", got, want)
			}
			if got := messages(recs, "daemon "); !slices.Equal(got, []string{"daemon info"}) {
				t.Errorf("daemon records %q, want only %q: its own level must stand", got, "daemon info")
			}

			warn := findRecord(t, recs, "2f warning")
			if warn.level() != "WARN" || warn["glib_domain"] != "fazai-test" || warn["svc"] != "fazai" {
				t.Errorf("warning record %v: want level WARN, glib_domain fazai-test, svc fazai", warn)
			}
			if crit := findRecord(t, recs, "2f critical"); crit.level() != "ERROR" {
				t.Errorf("critical record level %q, want ERROR", crit.level())
			}
			if c.debug {
				if dbg := findRecord(t, recs, "2f debug"); dbg.level() != "DEBUG" || dbg["svc"] != "fazai" {
					t.Errorf("debug record %v: want level DEBUG and svc fazai", dbg)
				}
			}
		})
	}
}

// Derived loggers built from the filter carry their attributes and groups to the
// next handler, in both modes, and keep the next handler's level.
func TestGLibLogFilterPropagatesAttrsAndGroups(t *testing.T) {
	for _, debug := range []bool{false, true} {
		var out lockedBuffer
		next := slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo})
		f := &glibLogFilter{next: next, debug: debug}
		if f.WithAttrs(nil) != slog.Handler(f) || f.WithGroup("") != slog.Handler(f) {
			t.Errorf("debug %v: empty WithAttrs or WithGroup must return the same handler", debug)
		}
		l := slog.New(f).With("a", 1).WithGroup("g").With("b", 2)
		l.Info("grouped", "k", 3)
		l.Debug("hidden", "k", 4)

		recs := parseJSONLines(t, out.String())
		if len(recs) != 1 {
			t.Fatalf("debug %v: records %v, want only the Info one", debug, recs)
		}
		rec := recs[0]
		g, _ := rec["g"].(map[string]any)
		if rec.msg() != "grouped" || rec["a"] != float64(1) || g["b"] != float64(2) || g["k"] != float64(3) {
			t.Errorf("debug %v: record %v, want a=1 and g{b=2,k=3}", debug, rec)
		}
		if !f.Enabled(context.Background(), slog.LevelInfo) {
			t.Errorf("debug %v: Info must be enabled", debug)
		}
		if got := f.Enabled(context.Background(), slog.LevelDebug); got != debug {
			t.Errorf("debug %v: Enabled(Debug) = %v, want %v (only debug mode lets GLib debug through)", debug, got, debug)
		}
	}
}

// Installing over slog's built-in handler leaves the log package writing where it
// did, in the same format, and both slog and log.Print keep working afterwards.
func TestInstallLogFilterKeepsLogPackageAndFormat(t *testing.T) {
	keepLogState(t)
	var out lockedBuffer
	log.SetOutput(&out)
	log.SetFlags(0)
	log.SetPrefix("")

	emit := func() {
		slog.Info("2f same", "k", 1)
		slog.Default().With("a", 1).WithGroup("g").Warn("2f grouped", "k", 2)
		log.Print("2f plain")
	}
	withinDeadline(t, "logging before install", emit)
	before := out.String()
	out.Reset()

	prev := slog.Default()
	restore, err := installLogFilter(false)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if log.Writer() != &out || log.Flags() != 0 {
		t.Fatalf("install changed the log package: writer %T flags %d", log.Writer(), log.Flags())
	}
	withinDeadline(t, "logging after install", emit)
	if after := out.String(); after != before || !strings.Contains(after, "2f plain") {
		t.Errorf("output changed by install:\nbefore %q\nafter  %q", before, after)
	}

	restore()
	if slog.Default() != prev || log.Writer() != &out {
		t.Error("restore must put back the previous slog default and log writer")
	}
}

// While installation is in flight the log package routes through the filter,
// with its own mutex held. A record arriving then must be held, not forwarded to
// slog's built-in handler (which would take that mutex again), and must come out
// once the writer is restored.
func TestLogFilterHoldsRecordsDuringInstall(t *testing.T) {
	keepLogState(t)
	var out lockedBuffer
	log.SetOutput(&out)
	log.SetFlags(0)
	log.SetPrefix("")

	gate := &logGate{}
	f := &glibLogFilter{next: slog.Default().Handler(), gate: gate}
	// What slog.SetDefault does to the log package, before installLogFilter undoes it.
	log.SetOutput(slog.NewLogLogger(f, slog.LevelInfo).Writer())

	withinDeadline(t, "log.Print during install", func() { log.Print("2f during") })
	withinDeadline(t, "slog during install", func() { slog.New(f).With("a", 1).Info("2f slog during") })
	if got := out.String(); got != "" {
		t.Fatalf("records written before the gate opened: %q", got)
	}

	log.SetOutput(&out)
	withinDeadline(t, "opening the gate", func() {
		if err := gate.open(); err != nil {
			t.Errorf("open: %v", err)
		}
	})
	withinDeadline(t, "logging after open", func() { slog.New(f).Info("2f after") })

	got := out.String()
	iDuring, iSlog, iAfter := strings.Index(got, "2f during"), strings.Index(got, "2f slog during"), strings.Index(got, "2f after")
	if iDuring < 0 || iSlog < 0 || iAfter < 0 || !(iDuring < iSlog && iSlog < iAfter) {
		t.Errorf("held records must come out in order before later ones: %q", got)
	}
	if !strings.Contains(got, "a=1") {
		t.Errorf("held record lost its attributes: %q", got)
	}
}

// reentrantHandler logs through the filter again while handling a record, as a
// handler that reports its own trouble through slog would, and fails one record.
type reentrantHandler struct {
	mu   sync.Mutex
	msgs []string
	via  slog.Handler
	fail error
}

func (h *reentrantHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *reentrantHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.msgs = append(h.msgs, r.Message)
	h.mu.Unlock()
	switch r.Message {
	case "first":
		slog.New(h.via).Info("from handler")
	case "fail":
		return h.fail
	}
	return nil
}
func (h *reentrantHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *reentrantHandler) WithGroup(string) slog.Handler      { return h }

func (h *reentrantHandler) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.msgs)
}

// Opening the gate calls the next handler without its own lock, so a handler
// that logs again does not deadlock; that record is forwarded after the held
// ones, and a handler error is returned rather than dropped.
func TestLogGateOpenReentrantAndErrors(t *testing.T) {
	gate := &logGate{}
	next := &reentrantHandler{fail: errors.New("disk full")}
	f := &glibLogFilter{next: next, gate: gate}
	next.via = f
	l := slog.New(f)

	l.Info("first")
	l.Info("fail")
	if got := next.seen(); len(got) != 0 {
		t.Fatalf("records reached the next handler before the gate opened: %q", got)
	}

	var err error
	withinDeadline(t, "opening the gate with a handler that logs", func() { err = gate.open() })
	if !errors.Is(err, next.fail) {
		t.Errorf("open error %v, want the handler's %v", err, next.fail)
	}
	l.Info("direct")
	if got, want := next.seen(), []string{"first", "fail", "from handler", "direct"}; !slices.Equal(got, want) {
		t.Errorf("forwarded %q, want %q", got, want)
	}
}

func TestGLibDebugEnabled(t *testing.T) {
	for _, c := range []struct {
		val  string
		want bool
	}{{"", false}, {"0", false}, {"true", false}, {"yes", false}, {" 1", false}, {"1", true}} {
		t.Setenv(debugEnv, c.val)
		if got := glibDebugEnabled(); got != c.want {
			t.Errorf("%s=%q: debug %v, want %v", debugEnv, c.val, got, c.want)
		}
	}
}
