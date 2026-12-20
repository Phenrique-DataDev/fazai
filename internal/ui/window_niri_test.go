//go:build !windows

package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// TestLiveNiriWindow runs the window scenario of window_live_test.go on the private nested
// niri of internal/ui/testdata/live-niri.sh (window mode): one winit output at its native
// scale, windows and focus read from niri msg --json windows.
func TestLiveNiriWindow(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireNiriOutputs(t)
	runLiveWindow(t, env, winNiri{})
}

// winNiri asks the private niri through NIRI_SOCKET, which live-niri.sh exports.
type winNiri struct{}

type winNiriWindow struct {
	ID         int64   `json:"id"`
	Title      *string `json:"title"`
	AppID      *string `json:"app_id"`
	PID        *int    `json:"pid"`
	IsFocused  bool    `json:"is_focused"`
	IsFloating *bool   `json:"is_floating"`
}

func (winNiri) name() string { return "niri" }

func (winNiri) run(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "niri", append([]string{"msg"}, args...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("niri msg %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func (n winNiri) windows(ctx context.Context) ([]winInfo, []byte, error) {
	out, err := n.run(ctx, "--json", "windows")
	if err != nil {
		return nil, nil, err
	}
	var raw []winNiriWindow
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, out, fmt.Errorf("niri windows: %w in %s", err, out)
	}
	ws := make([]winInfo, 0, len(raw))
	for _, r := range raw {
		if r.IsFloating == nil {
			return nil, out, fmt.Errorf("niri windows carry no is_floating, so floating can't be checked: %s", out)
		}
		i := winInfo{id: r.ID, floating: *r.IsFloating, focused: r.IsFocused}
		if r.Title != nil {
			i.title = *r.Title
		}
		if r.AppID != nil {
			i.appID = *r.AppID
		}
		if r.PID != nil {
			i.pid = *r.PID
		}
		ws = append(ws, i)
	}
	return ws, out, nil
}

func (n winNiri) close(ctx context.Context, id int64) error {
	_, err := n.run(ctx, "action", "close-window", "--id", strconv.FormatInt(id, 10))
	return err
}
