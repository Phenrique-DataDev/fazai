//go:build !windows

package hud

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// commandBudget bounds one compositor command or capture. It is below settleBudget, so a
// stuck command fails with its own context error rather than the main loop's wait.
const commandBudget = 4 * time.Second

// checkRaiseAcrossOutputs adds a second output to the private sway and checks that the
// capsule follows the compositor's choice of output, not the monitor it was last on:
//
//   - shown fresh on the newly focused output and raised at once, as the overlay does when a
//     capture restore maps canvases with it, the capsule stays on that output;
//   - raised again once settled, with focus back on home, it stays where it is;
//   - hidden while its output is unplugged, it shows on the remaining output and is raised
//     there, never pinned to the invalidated monitor.
//
// home is the monitor the capsule was on so far. The capsule is hidden on entry and on exit,
// and the second output is gone again on exit.
func (l *liveHUD) checkRaiseAcrossOutputs(home *gdk.Monitor) {
	l.t.Helper()
	h := l.h
	entry := layout.Present(hudmodel.View{Visible: true, EntryOpen: true})
	homeName := home.Connector()

	l.sway("create_output")
	other := l.otherMonitor(home)
	name := other.Connector()
	l.sway("focus", "output", name)

	// Fresh on the focused output, raised before the compositor has placed it.
	h.apply(entry)
	l.iterate("fresh map on "+name, h.w.win.Visible)
	if !h.Raise() {
		l.t.Fatalf("outputs: Raise declined the capsule freshly mapped on %s", name)
	}
	l.settle(nil)
	l.wantOn("raise right after a fresh map on "+name, name, homeName)
	if monitorID(h.placed.Monitor) != monitorID(other) {
		l.t.Errorf("outputs: after a fresh map on %s the capsule reports monitor %s, want %s",
			name, connector(h.placed.Monitor), name)
	} else {
		g := other.Geometry()
		on := h.placed.On(g.Width(), g.Height())
		if d := g.Width() - (2*on.X + on.W); on.Y != style.HUDMarginTop || d < -1 || d > 1 {
			l.t.Errorf("outputs: capsule placed at %+v on %s (%d×%d), want centred %d from the top",
				on, name, g.Width(), g.Height(), style.HUDMarginTop)
		}
	}

	// Settled, focus back home: a raise keeps the capsule on its output.
	l.sway("focus", "output", homeName)
	if !h.Raise() {
		l.t.Fatalf("outputs: Raise declined the settled capsule on %s", name)
	}
	l.settle(nil)
	l.wantOn("settled raise with focus on "+homeName, name, homeName)

	// Hidden, its output unplugged: the next show and raise use the remaining output.
	h.apply(layout.Scene{Shape: layout.Hidden})
	l.iterate("fade out on "+name, func() bool { return !h.w.win.Visible() })
	l.sway("output", name, "unplug")
	l.iterate("monitor "+name+" invalidated", func() bool { return !other.IsValid() })
	h.apply(entry)
	l.iterate("fresh map after the unplug", h.w.win.Visible)
	if h.mon != nil && !h.mon.IsValid() {
		// Raise would pin the gone output; layer-shell cannot place a surface there.
		l.t.Fatalf("outputs: the capsule mapped after %s was unplugged still holds it as its monitor", name)
	}
	if !h.Raise() {
		l.t.Fatal("outputs: Raise declined the capsule mapped after the unplug")
	}
	l.settle(nil)
	l.wantOn("raise after "+name+" was unplugged", homeName, "")
	if monitorID(h.placed.Monitor) != monitorID(home) {
		l.t.Errorf("outputs: after the unplug the capsule reports monitor %s, want %s",
			connector(h.placed.Monitor), homeName)
	}

	h.apply(layout.Scene{Shape: layout.Hidden})
	l.iterate("final fade out", func() bool { return !h.w.win.Visible() })
}

// wantOn checks with grim that the capsule is drawn on output on and, unless off is "",
// not on output off.
func (l *liveHUD) wantOn(what, on, off string) {
	l.t.Helper()
	if !l.drawnOn(on) {
		l.t.Errorf("outputs: %s: the capsule is not drawn on %s", what, on)
	}
	if off != "" && l.drawnOn(off) {
		l.t.Errorf("outputs: %s: the capsule is drawn on %s", what, off)
	}
}

// drawnOn captures output with grim and reports whether any pixel is off the background
// (see scanCapture).
func (l *liveHUD) drawnOn(output string) bool {
	l.t.Helper()
	return !l.grab("outputs", output, 0, false).drawn.Empty()
}

// otherMonitor waits for GDK to list a valid monitor besides home, with its geometry.
func (l *liveHUD) otherMonitor(home *gdk.Monitor) *gdk.Monitor {
	l.t.Helper()
	var found *gdk.Monitor
	list := l.h.display.Monitors()
	l.iterate("a second monitor", func() bool {
		for i := uint(0); i < list.NItems(); i++ {
			obj := list.Item(i)
			if obj == nil || obj.Native() == monitorID(home) {
				continue
			}
			m := &gdk.Monitor{Object: obj}
			if g := m.Geometry(); m.IsValid() && g != nil && g.Width() > 0 && m.Connector() != "" {
				found = m
				return true
			}
		}
		return false
	})
	return found
}

// sway runs swaymsg against the private sway.
func (l *liveHUD) sway(args ...string) {
	l.t.Helper()
	l.run("swaymsg "+strings.Join(args, " "), "swaymsg", append([]string{"-s", l.swaySock()}, args...)...)
}

// run runs a command off the GTK thread, bounded by commandBudget, while the main loop keeps
// iterating, so the compositor's events reach GTK meanwhile.
func (l *liveHUD) run(what, name string, args ...string) {
	l.t.Helper()
	l.offThread("outputs: "+what, func() error {
		ctx, cancel := context.WithTimeout(l.t.Context(), commandBudget)
		defer cancel()
		if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
			return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
}

// offThread runs fn on its own goroutine while the main loop keeps iterating, so the
// compositor's events reach GTK meanwhile, and fails the test with fn's error. fn must not
// touch GTK or fail the test itself.
func (l *liveHUD) offThread(what string, fn func() error) {
	l.t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	var err error
	finished := false
	l.iterate(what, func() bool {
		select {
		case err = <-done:
			finished = true
		default:
		}
		return finished
	})
	if err != nil {
		l.t.Fatalf("%s: %v", what, err)
	}
}

// swaySock is the private sway's IPC socket: a real socket owned by this user directly inside
// the private runtime dir that RequirePrivateWayland vetted.
func (l *liveHUD) swaySock() string {
	l.t.Helper()
	sock, xdg := os.Getenv("SWAYSOCK"), os.Getenv("XDG_RUNTIME_DIR")
	if sock == "" || filepath.Clean(sock) != sock || filepath.Dir(sock) != xdg {
		l.t.Fatalf("outputs: SWAYSOCK %q is not directly inside the private runtime %q", sock, xdg)
	}
	fi, err := os.Lstat(sock)
	if err != nil {
		l.t.Fatalf("outputs: SWAYSOCK: %v", err)
	}
	if fi.Mode().Type() != os.ModeSocket {
		l.t.Fatalf("outputs: SWAYSOCK %q is %v, want a real socket", sock, fi.Mode().Type())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Getuid()) {
		l.t.Fatalf("outputs: SWAYSOCK %q is not owned by this user", sock)
	}
	return sock
}

func connector(m *gdk.Monitor) string {
	if m == nil {
		return "none"
	}
	return m.Connector()
}
