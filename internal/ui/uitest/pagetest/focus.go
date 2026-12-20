//go:build !windows

package pagetest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// checkFocusedOutput asks the private sway, off the GTK thread, which output is focused:
// it must be the harness's FAZAI_LIVE_OUTPUT, the one the window was checked to fill.
func (w *Window) checkFocusedOutput() {
	w.t.Helper()
	sock := w.env.SwaySock
	if sock == "" {
		w.t.Fatal("no SWAYSOCK of the private sway to ask for the focused output")
	}
	want := w.env.Focus
	w.off("the focused output", func(ctx context.Context) error {
		cmd := exec.CommandContext(ctx, "swaymsg", "-s", sock, "-r", "-t", "get_outputs")
		cmd.Env = append(os.Environ(), "SWAYSOCK="+sock)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("swaymsg get_outputs: %w: %s", err, stderr.String())
		}
		got, err := focusedOutput(raw)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("sway focuses %s, the harness focuses %s", got, want)
		}
		return nil
	})
}

// focusedOutput reads swaymsg -r -t get_outputs: exactly one output must be focused.
func focusedOutput(raw []byte) (string, error) {
	var outs []struct {
		Name    string `json:"name"`
		Focused bool   `json:"focused"`
	}
	if err := json.Unmarshal(raw, &outs); err != nil {
		return "", fmt.Errorf("read sway outputs: %w", err)
	}
	var focused []string
	for _, o := range outs {
		if o.Focused {
			focused = append(focused, o.Name)
		}
	}
	if len(focused) != 1 {
		return "", fmt.Errorf("sway focuses %d outputs %v of %d, want exactly one", len(focused), focused, len(outs))
	}
	return focused[0], nil
}
