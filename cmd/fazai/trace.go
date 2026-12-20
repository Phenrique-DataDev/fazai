package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// traceEnv names a folder that, when set, receives one JSON-lines file per daemon run with every
// controller event: states, the dictation partials and final transcript, replies, steps with their
// start and end times, approvals and turn usage. It is for measuring real sessions. It holds what
// the user said and typed, so it is opt-in and written for the user only (0600); it never holds
// screenshots or audio. Microphone levels and reply deltas are left out: they are noise for timing
// and the complete message follows.
const traceEnv = "FAZAI_TRACE_DIR"

func startTrace(ctx context.Context, ctl core.Controller) {
	dir := os.Getenv(traceEnv)
	if dir == "" {
		return
	}
	path, err := openTrace(dir, time.Now())
	if err != nil {
		slog.Error("trace", "err", err)
		return
	}
	slog.Info("trace", "file", path)
	ch, stop := ctl.Subscribe()
	go func() {
		defer stop()
		if err := writeTrace(ctx, ch, path); err != nil {
			slog.Error("trace", "err", err)
		}
	}()
}

func openTrace(dir string, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("trace folder: %w", err)
	}
	return filepath.Join(dir, "fazai-trace-"+now.Format("20060102-150405")+".jsonl"), nil
}

// writeTrace appends each kept event as one line, flushing after every line so a crash or a
// killed daemon loses nothing already seen.
func writeTrace(ctx context.Context, ch <-chan core.Event, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open trace: %w", err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	for {
		select {
		case <-ctx.Done():
			return w.Flush()
		case ev, ok := <-ch:
			if !ok {
				return w.Flush()
			}
			if !traced(ev.Kind) {
				continue
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			w.Write(b)
			w.WriteByte('\n')
			if err := w.Flush(); err != nil {
				return fmt.Errorf("write trace: %w", err)
			}
		}
	}
}

func traced(k core.EventKind) bool {
	return k != core.EvLevel && k != core.EvAssistantDelta
}
