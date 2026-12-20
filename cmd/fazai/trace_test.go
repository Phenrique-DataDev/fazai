package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
)

func TestTraceRecordsTurnWithoutLevels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(traceEnv, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctl := fake.New()
	ctl.Speed = 0
	startTrace(ctx, ctl)
	ch, stop := ctl.Subscribe()
	defer stop()
	ctl.Submit("open the settings")
	deadline := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-ch:
			if ev.Kind == core.EvApprovalRequested {
				ctl.Answer(ev.Approval.ID, true)
			}
			done = ev.Kind == core.EvTurnDone
		case <-deadline:
			t.Fatal("the scripted turn did not finish")
		}
	}

	var path string
	var kinds map[core.EventKind]int
	for range 50 { // the trace writer runs on its own subscription: give it time to catch up
		entries, _ := os.ReadDir(dir)
		if len(entries) == 1 {
			path = dir + "/" + entries[0].Name()
			kinds = readTraceKinds(t, path)
			if kinds[core.EvTurnDone] > 0 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if path == "" {
		t.Fatal("no trace file written")
	}
	for _, k := range []core.EventKind{core.EvUserMessage, core.EvStepStarted, core.EvStepFinished, core.EvTurnDone} {
		if kinds[k] == 0 {
			t.Errorf("trace lacks %s events: %v", k, kinds)
		}
	}
	for _, k := range []core.EventKind{core.EvLevel, core.EvAssistantDelta} {
		if kinds[k] != 0 {
			t.Errorf("trace keeps %s events", k)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("trace file mode %v (%v), want 0600", fi.Mode().Perm(), err)
		}
	}
}

func readTraceKinds(t *testing.T, path string) map[core.EventKind]int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	kinds := map[core.EventKind]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var ev core.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad trace line %q: %v", sc.Text(), err)
		}
		kinds[ev.Kind]++
	}
	return kinds
}

func TestTraceOffByDefault(t *testing.T) {
	t.Setenv(traceEnv, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startTrace(ctx, fake.New()) // must not subscribe or create anything
}
