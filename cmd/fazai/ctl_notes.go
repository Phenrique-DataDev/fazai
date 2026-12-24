package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
)

type notesParams struct {
	Action string // "list", "add" or "remove"
	App    string
	Text   string // add
	Number int    // remove: counted from 1; 0 removes all of the app's notes
}

type notesReply struct {
	Notes config.Notes
}

// runCtlNotes is `fazai ctl notes`. Every form prints the notes as they are afterwards.
func runCtlNotes(ctx context.Context, c *ipc.Client, args []string) error {
	p, err := parseNotes(args)
	if err != nil {
		return fmt.Errorf("%w\n\n%s", err, usage)
	}
	var out notesReply
	if err := c.Call(ctx, "ctl.notes", p, &out); err != nil {
		return err
	}
	return printNotes(os.Stdout, out.Notes)
}

func parseNotes(args []string) (notesParams, error) {
	if len(args) == 0 {
		return notesParams{Action: "list"}, nil
	}
	switch rest := args[1:]; args[0] {
	case "list":
		if len(rest) == 0 {
			return notesParams{Action: "list"}, nil
		}
	case "add":
		if len(rest) < 2 {
			return notesParams{}, fmt.Errorf("ctl notes add needs an app and the note")
		}
		return notesParams{Action: "add", App: rest[0], Text: strings.Join(rest[1:], " ")}, nil
	case "remove":
		switch len(rest) {
		case 1:
			return notesParams{Action: "remove", App: rest[0]}, nil
		case 2:
			n, err := strconv.Atoi(rest[1])
			if err != nil || n < 1 {
				return notesParams{}, fmt.Errorf("ctl notes remove needs the note's number, not %q (quote an app name with spaces)", rest[1])
			}
			return notesParams{Action: "remove", App: rest[0], Number: n}, nil
		}
		return notesParams{}, fmt.Errorf("ctl notes remove needs an app and, for one note only, its number")
	}
	return notesParams{}, fmt.Errorf("ctl notes takes list, add or remove, not %q", strings.Join(args, " "))
}

func printNotes(w io.Writer, notes config.Notes) error {
	var b strings.Builder
	if len(notes) == 0 {
		b.WriteString("no notes\n")
	}
	for _, a := range notes {
		fmt.Fprintf(&b, "%s\n", a.App)
		for i, n := range a.Notes {
			fmt.Fprintf(&b, "  %d. %s\n", i+1, n)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// registerNotes serves `fazai ctl notes`. Only fazai ctl has it: no tool of the agent can write
// a note, so nothing on screen can leave one behind.
func registerNotes(srv *ipc.Server, ctl *orchestrator.Controller) {
	srv.Handle("ctl.notes", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p notesParams
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("ctl.notes: %w", err)
		}
		var notes config.Notes
		var err error
		switch p.Action {
		case "list":
			notes, err = ctl.Notes()
		case "add":
			notes, err = ctl.UpdateNotes(func(n config.Notes) (config.Notes, error) { return n.Add(p.App, p.Text) })
		case "remove":
			notes, err = ctl.UpdateNotes(func(n config.Notes) (config.Notes, error) { return n.Remove(p.App, p.Number) })
		default:
			return nil, fmt.Errorf("ctl.notes: unknown action %q", p.Action)
		}
		if err != nil {
			return nil, err
		}
		return notesReply{Notes: notes}, nil
	})
}
