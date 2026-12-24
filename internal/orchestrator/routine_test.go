package orchestrator

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

// callOK runs one tool call that must succeed.
func (h *harness) callOK(a *fakeAgent, id, tool string) {
	h.t.Helper()
	if r := h.result(h.call(a, id, tool)); r.err != nil || r.res.IsError {
		h.t.Fatalf("%s = %+v", tool, r)
	}
}

func TestSaveAndRunRoutine(t *testing.T) {
	m := &fakeMemory{notes: config.Notes{{App: "Gmail", Notes: []string{"Sign as Ana"}}}}
	h := newHarness(t, withMemory(m))
	h.c.Submit("Send the weekly report")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.callOK(a, "r1", "screenshot") // reads: not part of the routine
	h.callOK(a, "r2", "click")
	h.callOK(a, "r3", "click") // the same step again: counted once
	h.tools.setErr("click", errors.New("missed"))
	if r := h.result(h.call(a, "r4", "click")); !r.res.IsError {
		t.Fatalf("failed click = %+v", r)
	}
	send := h.call(a, "r5", "send")
	h.untilState(core.StateWaiting)
	h.c.Answer(h.c.Status().Pending.ID, true)
	if r := h.result(send); r.res.IsError {
		t.Fatalf("send = %+v", r)
	}
	if _, err := h.c.SaveRoutine("too early"); !errors.Is(err, errBusy) {
		t.Fatalf("save during the turn: %v", err)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	r, err := h.c.SaveRoutine("Weekly report")
	want := config.Routine{Name: "Weekly report", Request: "Send the weekly report", Steps: []string{"click trace", "send trace"}}
	if err != nil || !reflect.DeepEqual(r, want) {
		t.Fatalf("saved %+v, %v; want %+v", r, err, want)
	}

	// Dictated: other capitals and a final period.
	h.c.Submit("run weekly report.")
	ft = h.nextTurn(a)
	for _, part := range []string{"run weekly report.\n\n", "\nSend the weekly report\n", "\n1. click trace\n2. send trace", "- Sign as Ana"} {
		if !strings.Contains(ft.text, part) {
			t.Fatalf("agent got %q, without %q", ft.text, part)
		}
	}
	// A routine skips no approval: the same consequential step asks again.
	h.tools.setErr("click", nil)
	send = h.call(a, "r6", "send")
	h.untilState(core.StateWaiting)
	h.c.Answer(h.c.Status().Pending.ID, true)
	h.result(send)
	h.finish(ft, agent.Result{}, nil)
	for _, e := range h.untilState(core.StateDone) {
		if e.Kind == core.EvUserMessage && e.Text != "run weekly report." {
			t.Fatalf("the user message shows %q", e.Text)
		}
	}
	// Saving what a routine did saves its request, not the words that named it.
	if r, err = h.c.SaveRoutine("Shorter"); err != nil || r.Request != "Send the weekly report" || len(r.Steps) != 1 {
		t.Fatalf("saved %+v, %v", r, err)
	}
}

func TestSaveRoutineNeedsAFinishedRequestWithSteps(t *testing.T) {
	m := &fakeMemory{}
	h := newHarness(t, withMemory(m))
	refused := func(when string) {
		t.Helper()
		if r, err := h.c.SaveRoutine("x"); err == nil {
			t.Fatalf("%s: saved %+v", when, r)
		}
	}
	refused("before any request")
	a := h.runTurn(nil, "what is this?", "a window")
	refused("after a request that changed nothing")

	h.c.Submit("click it")
	ft := h.nextTurn(a)
	h.callOK(a, "r1", "click")
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	h.c.Submit("click again")
	h.nextTurn(a)
	h.callOK(a, "r2", "click")
	h.c.Cancel()
	h.untilState(core.StateIdle)
	refused("after a cancelled request") // and not the finished one before it
	if len(m.routines) != 0 {
		t.Fatalf("saved %+v", m.routines)
	}
}

func TestRoutineResumesWithItsSteps(t *testing.T) {
	h := newHarness(t, withMemory(&fakeMemory{routines: config.Routines{{Name: "backup", Request: "Back up", Steps: []string{"one"}}}}))
	if err := h.c.RunRoutine("Backup"); err != nil {
		t.Fatal(err)
	}
	a := h.nextAgent()
	h.nextTurn(a)
	if err := h.c.RunRoutine("backup"); !errors.Is(err, errBusy) {
		t.Fatalf("run while busy: %v", err)
	}
	h.c.HandleTakeover(takeover.Event{})
	h.untilState(core.StatePaused)
	h.c.Resume()
	if ft := h.nextTurn(a); !strings.HasPrefix(ft.text, followUpPrefix+"backup") || strings.Count(ft.text, "1. one") != 1 {
		t.Fatalf("follow-up %q", ft.text)
	}
	h.c.Cancel()
	h.untilState(core.StateIdle)
	if err := h.c.RunRoutine("other"); err == nil {
		t.Fatal("ran a routine that isn't there")
	}
}

func TestTraceBounds(t *testing.T) {
	tr := &turn{}
	tr.traceLocked(strings.Repeat("é", config.MaxRoutineStepLen+50))
	if n := len([]rune(tr.trace[0])); n != config.MaxRoutineStepLen {
		t.Fatalf("step of %d characters", n)
	}
	for i := range config.MaxRoutineSteps {
		tr.traceLocked(fmt.Sprint(i))
	}
	if len(tr.trace) != config.MaxRoutineSteps || !tr.traceFull {
		t.Fatalf("%d steps, full %v", len(tr.trace), tr.traceFull)
	}
}
