package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/mcp"
)

// On niri and sway xdg-open is the browser's parent, or the browser itself. Neither the end of the
// wait nor a takeover may close it.
func TestOpenURLNeverKillsTheBrowser(t *testing.T) {
	for _, canceled := range []bool{true, false} {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pid")
		trackProc(t, pidFile)
		// Records itself as idleJob does, then becomes the browser.
		script := "#!/bin/sh\n" + `echo "$$ $(sed 's/.*) //' /proc/$$/stat | cut -d' ' -f20)" > pid.tmp
mv pid.tmp pid
exec sleep 10
`
		if err := os.WriteFile(filepath.Join(dir, "xdg-open"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		r, err := New(Dependencies{Exec: Exec{Dir: dir, Environ: func() []string {
			return []string{"PATH=" + dir + ":" + testPath}
		}}})
		if err != nil {
			t.Fatal(err)
		}
		p, err := r.Prepare(boundedCtx(t), "open_url", json.RawMessage(`{"url":"https://example.com"}`))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(boundedCtx(t))
		type outcome struct {
			res mcp.CallResult
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			res, err := p.Run(ctx)
			done <- outcome{res, err}
		}()
		browser := waitProc(t, pidFile)
		if canceled {
			cancel()
		}
		o := <-done
		cancel()
		res, err := o.res, o.err
		if canceled && !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled: err %v", err)
		}
		if !canceled && (err != nil || !strings.HasPrefix(resText(t, res), "Opening https://example.com")) {
			t.Fatalf("result %+v, err %v", res, err)
		}
		time.Sleep(200 * time.Millisecond) // a kill would have landed by now
		if !browser.alive() {
			t.Fatalf("canceled %v: the browser was killed", canceled)
		}
	}
}
