package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
)

type routineParams struct {
	Action string // "list", "save", "run", "show" or "remove"
	Name   string // every action but list
}

type routineReply struct {
	Routines config.Routines // list: all of them; save and show: the one named
}

// runCtlRoutine is `fazai ctl routine`.
func runCtlRoutine(ctx context.Context, c *ipc.Client, args []string) error {
	p, err := parseRoutine(args)
	if err != nil {
		return fmt.Errorf("%w\n\n%s", err, usage)
	}
	var out routineReply
	if err := c.Call(ctx, "ctl.routine", p, &out); err != nil {
		return err
	}
	return printRoutines(os.Stdout, p.Action, out.Routines)
}

func parseRoutine(args []string) (routineParams, error) {
	if len(args) == 0 {
		return routineParams{Action: "list"}, nil
	}
	name := strings.Join(args[1:], " ") // no quotes needed around a name with spaces
	switch args[0] {
	case "list":
		if name == "" {
			return routineParams{Action: "list"}, nil
		}
	case "save", "run", "show", "remove":
		if strings.TrimSpace(name) == "" {
			return routineParams{}, fmt.Errorf("ctl routine %s needs the routine's name", args[0])
		}
		return routineParams{Action: args[0], Name: name}, nil
	}
	return routineParams{}, fmt.Errorf("ctl routine takes list, save, run, show or remove, not %q", strings.Join(args, " "))
}

func printRoutines(w io.Writer, action string, rs config.Routines) error {
	var b strings.Builder
	switch action {
	case "list":
		if len(rs) == 0 {
			b.WriteString("no routines\n")
		}
		for _, r := range rs {
			request, _, _ := strings.Cut(r.Request, "\n")
			fmt.Fprintf(&b, "%s: %s (%s)\n", r.Name, strings.TrimSpace(request), stepCount(r))
		}
	case "save":
		for _, r := range rs {
			fmt.Fprintf(&b, "saved %s (%s)\n", r.Name, stepCount(r))
		}
	case "show":
		for _, r := range rs {
			fmt.Fprintf(&b, "%s\n%s\n", r.Name, r.Request)
			for i, s := range r.Steps {
				fmt.Fprintf(&b, "  %d. %s\n", i+1, s)
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func stepCount(r config.Routine) string {
	if len(r.Steps) == 1 {
		return "1 step"
	}
	return fmt.Sprintf("%d steps", len(r.Steps))
}

// registerRoutines serves `fazai ctl routine`. As with the notes, the agent gets no tool for it:
// the user decides what is worth repeating.
func registerRoutines(srv *ipc.Server, ctl *orchestrator.Controller) {
	srv.Handle("ctl.routine", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p routineParams
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("ctl.routine: %w", err)
		}
		switch p.Action {
		case "list":
			rs, err := ctl.Routines()
			if err != nil {
				return nil, err
			}
			return routineReply{Routines: rs}, nil
		case "save":
			r, err := ctl.SaveRoutine(p.Name)
			if err != nil {
				return nil, err
			}
			return routineReply{Routines: config.Routines{r}}, nil
		case "show":
			rs, err := ctl.Routines()
			if err != nil {
				return nil, err
			}
			r, ok := rs.Find(p.Name)
			if !ok {
				return nil, fmt.Errorf("there is no routine named %q", p.Name)
			}
			return routineReply{Routines: config.Routines{r}}, nil
		case "run":
			return nil, ctl.RunRoutine(p.Name)
		case "remove":
			return nil, ctl.RemoveRoutine(p.Name)
		}
		return nil, fmt.Errorf("ctl.routine: unknown action %q", p.Action)
	})
}
