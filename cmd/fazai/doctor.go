package main

// Part A owns this file: `fazai doctor`. It prints the shared setup checks (internal/health) in
// plain text and fails when a required one fails. It never touches GTK, never starts a recording,
// never sends input and never makes a model call.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("usage: fazai doctor")
			return nil
		}
		return fmt.Errorf("doctor: %w", err)
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("doctor: unexpected argument %q", fs.Arg(0))
	}
	// Read-only: the settings decide whether takeover detection is required or an opt-out.
	store, err := config.New(config.Dirs{})
	if err != nil {
		return fmt.Errorf("doctor: settings: %w", err)
	}
	settings, err := store.LoadSettings()
	if err != nil {
		return fmt.Errorf("doctor: settings: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return doctor(ctx, os.Stdout, doctorChecker(settings, takeover.New()))
}

// doctorChecker is the production probe set. The daemon builds the same probes minus takeover,
// whose health its own watcher reports live. Takeover is required unless the user turned it off in
// Settings, in which case a failure only warns. The accessibility bus is optional.
func doctorChecker(s core.Settings, w health.Watcher) *health.Checker {
	return &health.Checker{Probes: append([]health.Probe{
		health.ClaudeProbe(health.ClaudeOptions{}),
		health.HexProbe(health.HexOptions{}),
		health.TakeoverProbe(w, s.NeedTakeover),
	}, desktopProbes()...)}
}

// doctor runs the checks, prints the report to w and returns an error when a required check failed.
func doctor(ctx context.Context, w io.Writer, ck *health.Checker) error {
	rep := ck.Run(ctx)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("doctor: %w", err)
	}
	return renderDoctor(w, rep)
}

func renderDoctor(w io.Writer, rep health.Report) error {
	var b strings.Builder
	b.WriteString("fazai doctor\n\n")
	for _, r := range rep.Results {
		fmt.Fprintf(&b, "  %-5s %-18s %s\n", doctorLabel(r), r.Check.Title(), r.Summary)
		if r.Status == health.Failed {
			if r.Fix != "" {
				fmt.Fprintf(&b, "  %-5s %-18s %s\n", "", "", r.Fix)
			}
			if r.Detail != "" {
				fmt.Fprintf(&b, "  %-5s %-18s (%s)\n", "", "", r.Detail)
			}
		}
	}
	problems := rep.Problems()
	switch len(problems) {
	case 0:
		b.WriteString("\nEverything fazai needs is working.\n")
	case 1:
		b.WriteString("\n1 problem to fix.\n")
	default:
		fmt.Fprintf(&b, "\n%d problems to fix.\n", len(problems))
	}
	if _, err := io.WriteString(w, b.String()); err != nil {
		return fmt.Errorf("doctor: %w", err)
	}
	switch len(problems) {
	case 0:
		return nil
	case 1:
		return errors.New("1 setup problem to fix")
	}
	return fmt.Errorf("%d setup problems to fix", len(problems))
}

func doctorLabel(r health.Result) string {
	switch {
	case r.Status == health.OK:
		return "ok"
	case r.Status == health.Skipped:
		return "skip"
	case r.Required:
		return "fail"
	}
	return "warn"
}
