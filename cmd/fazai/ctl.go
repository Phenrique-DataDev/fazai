package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ipc"
)

func runCtl(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("ctl needs a command\n\n%s", usage)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := ipc.Dial(ctx, "")
	if err != nil {
		return err
	}
	defer c.Close()
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "talk":
		action := ""
		if len(rest) > 0 {
			action = rest[0]
		}
		return c.Call(ctx, "ctl.talk", map[string]string{"Action": action}, nil)
	case "ask":
		return c.Call(ctx, "ctl.ask", map[string]string{"Text": strings.Join(rest, " ")}, nil)
	case "cancel", "resume", "new", "approve", "deny":
		return c.Call(ctx, "ctl."+cmd, nil, nil)
	case "show":
		what := ""
		if len(rest) > 0 {
			what = rest[0]
		}
		return c.Call(ctx, "ctl.show", map[string]string{"What": what}, nil)
	case "yolo":
		if len(rest) != 1 {
			return fmt.Errorf("ctl yolo needs on, off or toggle\n\n%s", usage)
		}
		switch rest[0] {
		case "on", "off", "toggle":
		default:
			return fmt.Errorf("ctl yolo needs on, off or toggle, not %q\n\n%s", rest[0], usage)
		}
		var out struct {
			Approvals core.ApprovalMode
		}
		if err := c.Call(ctx, "ctl.yolo", map[string]string{"Mode": rest[0]}, &out); err != nil {
			return err
		}
		_, err := fmt.Fprintf(os.Stdout, "approvals: %s\n", out.Approvals)
		return err
	case "notes":
		return runCtlNotes(ctx, c, rest)
	case "routine":
		return runCtlRoutine(ctx, c, rest)
	case "status":
		var out json.RawMessage
		if err := c.Call(ctx, "ctl.status", nil, &out); err != nil {
			return err
		}
		_, err := fmt.Fprintln(os.Stdout, string(out))
		return err
	}
	return fmt.Errorf("unknown ctl command %q\n\n%s", cmd, usage)
}

// registerYolo exposes `fazai ctl yolo on|off|toggle`: on never asks for approval (not even for
// run_command), off restores the consequential default, and toggle flips between the two. The
// read-modify-update through UpdateSettings (which emits EvSettings) is serialized so two
// toggles racing over the socket can't both read the same starting mode.
func registerYolo(srv *ipc.Server, ctl core.Controller) {
	var mu sync.Mutex
	srv.Handle("ctl.yolo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Mode string
		}
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("ctl.yolo: %w", err)
		}
		mu.Lock()
		defer mu.Unlock()
		set := ctl.Settings()
		switch p.Mode {
		case "on":
			set.Approvals = core.ApproveYolo
		case "off":
			set.Approvals = core.ApproveConsequential
		case "toggle":
			if set.Approvals == core.ApproveYolo {
				set.Approvals = core.ApproveConsequential
			} else {
				set.Approvals = core.ApproveYolo
			}
		default:
			return nil, fmt.Errorf("ctl.yolo: mode must be on, off or toggle, not %q", p.Mode)
		}
		if err := ctl.UpdateSettings(set); err != nil {
			return nil, err
		}
		return map[string]any{"approvals": set.Approvals}, nil
	})
}
