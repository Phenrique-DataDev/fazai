package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func TestRunCtlRoutine(t *testing.T) {
	st, opts := memoryStore(t)
	h := newHarness(t, opts)
	t.Setenv("FAZAI_SOCKET", h.sock)
	run := func(args ...string) (string, error) {
		return captureStdout(t, func() error { return runCtl(append([]string{"routine"}, args...)) })
	}
	if out, err := run(); err != nil || out != "no routines\n" {
		t.Fatalf("empty list %q, %v", out, err)
	}
	if err := st.SaveRoutines(config.Routines{{Name: "Weekly report", Request: "Send it\nto Ana", Steps: []string{"press_keys ctrl+s"}}}); err != nil {
		t.Fatal(err)
	}
	if out, err := run("list"); err != nil || out != "Weekly report: Send it (1 step)\n" {
		t.Fatalf("list %q, %v", out, err)
	}
	if out, err := run("show", "weekly", "report"); err != nil || out != "Weekly report\nSend it\nto Ana\n  1. press_keys ctrl+s\n" {
		t.Fatalf("show %q, %v", out, err)
	}
	for _, args := range [][]string{{"save"}, {"save", " "}, {"run"}, {"run", "other"}, {"show", "other"}, {"remove", "other"}, {"list", "x"}, {"rename", "x"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("ctl routine %q accepted", args)
		}
	}
	if _, err := run("save", "x"); err == nil || !strings.Contains(err.Error(), "no finished request") {
		t.Errorf("save with nothing done: %v", err)
	}
	if out, err := run("remove", "Weekly", "report"); err != nil || out != "" {
		t.Fatalf("remove %q, %v", out, err)
	}
	if rs, err := st.LoadRoutines(); err != nil || len(rs) != 0 {
		t.Fatalf("left %+v, %v", rs, err)
	}
}

// The whole path over the socket, with the real tools on the fake desktop: a finished request is
// saved, and asking for it by name hands the agent the request and what was done.
func TestRoutineFromARealTurn(t *testing.T) {
	_, opts := memoryStore(t)
	var h *harness
	texts := make(chan string, 2)
	opts.script = func(ctx context.Context, s *fakeSession, text string, fn func(agent.Event)) error {
		texts <- text
		proxy := mcp.NewIPCProxy(h.client, s.opts.SessionCapability)
		for _, call := range []mcp.CallParams{
			{Name: "screenshot"},
			{Name: "click", Arguments: json.RawMessage(`{"x":10,"y":10,"label":"Search"}`)},
			{Name: "type_text", Arguments: json.RawMessage(`{"text":"quarterly numbers"}`)},
			{Name: "press_keys", Arguments: json.RawMessage(`{"keys":["enter"]}`)},
		} {
			if res, err := proxy.CallTool(ctx, call); err != nil || res.IsError {
				return fmt.Errorf("%s: %+v, %v", call.Name, res, err)
			}
		}
		fn(agent.AssistantText{ID: "m", Text: "done"})
		return nil
	}
	h = newHarness(t, opts)
	c := h.subscribe()
	h.ask("find the numbers")
	c.untilState(core.StateDone)
	<-texts
	h.mustCall("ctl.routine", routineParams{Action: "save", Name: "numbers"}, nil)
	h.mustCall("ctl.routine", routineParams{Action: "run", Name: "Numbers"}, nil)
	c.untilState(core.StateDone)
	got := <-texts
	want := "\nfind the numbers\n"
	steps := "\n1. click on \"Search\"\n2. type_text (the text isn't kept)\n3. press_keys enter"
	if !strings.HasPrefix(got, "numbers\n\n") || !strings.Contains(got, want) || !strings.HasSuffix(got, steps) {
		t.Fatalf("agent got %q", got)
	}
	if strings.Contains(got, "quarterly") {
		t.Fatalf("the routine kept typed text: %q", got)
	}
}
