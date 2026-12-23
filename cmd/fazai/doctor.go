package main

// Part A owns this file: `fazai doctor`. It prints the shared setup checks (internal/health) in
// plain text and fails when a required one fails. It never touches GTK, never starts a recording,
// never sends input and never makes a model call.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/ipc"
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
	return doctor(ctx, os.Stdout, doctorChecker(platformSettings(settings), takeover.New()))
}

// doctorBrowserTimeout keeps the optional daemon query from dominating doctor's budget. The
// checker's per-probe deadline still applies when it is shorter.
const doctorBrowserTimeout = 1500 * time.Millisecond

// errBrowserStatusMalformed means the daemon answered, but not with the protocol's mandatory
// non-null status string. An empty string is a valid connected status and is never this error.
var errBrowserStatusMalformed = errors.New("browser.status response did not include a non-null status string")

// doctorChecker is the production probe set. The daemon builds the same checks minus takeover,
// whose health its own watcher reports live, and minus browser, whose session it reports live.
// Takeover is required unless the user turned it off in Settings, in which case a failure only
// warns. The desktop probes come from platform_<os>.go. The accessibility backend and browser
// extension are optional.
func doctorChecker(s core.Settings, w health.Watcher) *health.Checker {
	probes := []health.Probe{
		health.AgentProbe(s.Agent),
		health.HexProbe(health.HexOptions{}),
		health.TakeoverProbe(w, s.NeedTakeover),
	}
	probes = append(probes, desktopProbes()...)
	probes = append(probes, browserStatusProbe(""))
	return &health.Checker{Probes: probes}
}

// browserStatusProbe asks the running daemon whether its extension session is live. The browser
// integration is optional, so every failure — including no daemon at all — is a warning only.
func browserStatusProbe(socket string) health.Probe {
	return health.Probe{Checks: []health.Check{health.Browser}, Run: func(ctx context.Context) []health.Result {
		r := health.Result{Check: health.Browser}
		status, err := queryBrowserStatus(ctx, socket)
		switch {
		case err == nil && status == "":
			r.Status, r.Summary = health.OK, "Browser extension connected"
		case err == nil:
			r.Status, r.Summary = health.Failed, status
			r.Fix = "Optional: install or enable the fazai browser extension; fazai can still use desktop tools in web pages."
		case errors.Is(err, errBrowserStatusMalformed):
			r.Status, r.Summary = health.Failed, "fazai returned a malformed browser extension status"
			r.Fix = "Optional: restart fazai, then check again; browser tasks can still use the desktop tools."
			r.Detail = err.Error()
		case errors.Is(err, ipc.ErrNotRunning):
			r.Status, r.Summary = health.Failed, "fazai isn't running, so the browser extension status is unknown"
			r.Fix = "Optional: start fazai, then check again; browser tasks can still use the desktop tools."
		case errors.Is(err, context.DeadlineExceeded):
			r.Status, r.Summary = health.Failed, "fazai didn't answer the browser status check in time"
			r.Fix = "Optional: restart fazai, then check again; browser tasks can still use the desktop tools."
			r.Detail = err.Error()
		default:
			r.Status, r.Summary = health.Failed, "Couldn't ask fazai about the browser extension"
			r.Fix = "Optional: start fazai, then check again; browser tasks can still use the desktop tools."
			r.Detail = err.Error()
		}
		return []health.Result{r}
	}}
}

func queryBrowserStatus(ctx context.Context, socket string) (string, error) {
	qctx, cancel := context.WithTimeout(ctx, doctorBrowserTimeout)
	defer cancel()
	client, err := ipc.Dial(qctx, socket)
	if err != nil {
		return "", err
	}
	defer client.Close()
	var raw json.RawMessage
	if err := client.Call(qctx, "browser.status", nil, &raw); err != nil {
		return "", err
	}
	if len(raw) == 0 {
		return "", errBrowserStatusMalformed
	}
	// Status is a pointer so a missing or null field cannot impersonate the valid connected
	// empty string. JSON's type check also rejects a non-string status here.
	var res struct {
		Status *string `json:"status"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("%w: %v", errBrowserStatusMalformed, err)
	}
	if res.Status == nil {
		return "", errBrowserStatusMalformed
	}
	return *res.Status, nil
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
		fmt.Fprintf(&b, "  %-5s %-18s %s\n", doctorLabel(r), r.Title(), r.Summary)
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
