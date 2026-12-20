//go:build windows

package uia

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

func sandboxOnly(t *testing.T) {
	t.Helper()
	if os.Getenv("FAZAI_LIVE_WIN32_INPUT") == "" {
		t.Skip("set FAZAI_LIVE_WIN32_INPUT=1 inside Windows Sandbox (scripts/windows-sandbox)")
	}
	if !winsys.InWindowsSandbox() {
		t.Skip("acts on windows: runs only inside Windows Sandbox")
	}
}

func find(t *testing.T, s desktop.A11ySnapshot, role, name string) desktop.A11yNode {
	t.Helper()
	for _, n := range s.Nodes {
		if n.Role == role && (name == "" || n.Name == name) {
			return n
		}
	}
	t.Fatalf("no %s %q in the snapshot: %+v", role, name, s.Nodes)
	return desktop.A11yNode{}
}

// TestSandboxActions reads fazai's own test window through UI Automation and acts on standard
// Win32 controls: invoke a button, set an edit's text, toggle a check box, focus, and refuse a
// stale snapshot.
func TestSandboxActions(t *testing.T) {
	sandboxOnly(t)
	_ = win32.EnableDPIAwareness()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	w, err := wintest.Open("fazai uia test", 150, 150, 600, 400,
		wintest.Child{Class: "BUTTON", Text: "Press me", ID: 101, Style: wintest.BSPushButton, X: 20, Y: 20, W: 140, H: 32},
		wintest.Child{Class: "EDIT", Text: "", ID: 102, Style: wintest.ESAutoHScroll | 0x00800000, X: 20, Y: 70, W: 300, H: 28},
		wintest.Child{Class: "BUTTON", Text: "Wrap lines", ID: 103, Style: wintest.BSAutoCheckBox, X: 20, Y: 120, W: 200, H: 28},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	time.Sleep(300 * time.Millisecond)

	b := New(Config{Windows: win32.NewWindows(nil)})
	snap, err := b.Snapshot(ctx, desktop.A11yQuery{PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		t.Logf("%d<-%d %s %q %v %v %+v", n.Ref, n.Parent, n.Role, n.Name, n.States, n.Actions, n.Bounds)
	}
	if snap.Window != "fazai uia test" {
		t.Errorf("window %q", snap.Window)
	}
	btn := find(t, snap, "push button", "Press me")
	edit := find(t, snap, "entry", "")
	box := find(t, snap, "check box", "Wrap lines")

	// Bounds are screen pixels inside the window.
	bx, by, _, _ := wintest.Rect(w.Children[101])
	if int(btn.Bounds.X) != bx || int(btn.Bounds.Y) != by {
		t.Errorf("button bounds %+v, the control is at (%d,%d)", btn.Bounds, bx, by)
	}

	w.Drain()
	if err := b.Do(ctx, snap.ID, btn.Ref, "click"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Wait(3*time.Second, func(e wintest.Event) bool {
		return e.Msg == wintest.WMCommand && e.WParam&0xffff == 101 && e.WParam>>16 == 0 // BN_CLICKED
	}); err != nil {
		t.Errorf("button click: %v", err)
	}

	if err := b.SetText(ctx, snap.ID, edit.Ref, "olá mundo"); err != nil {
		t.Fatal(err)
	}
	if got := wintest.Text(w.Children[102]); got != "olá mundo" {
		t.Errorf("edit text %q", got)
	}

	if err := b.Do(ctx, snap.ID, box.Ref, "toggle"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if !wintest.Checked(w.Children[103]) {
		t.Error("check box is not checked after toggle")
	}

	if err := b.Do(ctx, snap.ID, edit.Ref, "focus"); err != nil {
		t.Fatal(err)
	}
	if err := b.Do(ctx, snap.ID, btn.Ref, "expand"); err == nil {
		t.Error("an action the button does not advertise was accepted")
	}

	again, err := b.Snapshot(ctx, desktop.A11yQuery{PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if n := find(t, again, "entry", ""); !hasState(n.States, "focused") || n.Value != "olá mundo" {
		t.Errorf("entry after focus: %v %q", n.States, n.Value)
	}
	if n := find(t, again, "check box", "Wrap lines"); !hasState(n.States, "checked") {
		t.Errorf("check box states %v", n.States)
	}
	if err := b.Do(ctx, snap.ID, btn.Ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("old snapshot: %v, want ErrStaleSnapshot", err)
	}
}

func hasState(states []string, s string) bool {
	for _, x := range states {
		if x == s {
			return true
		}
	}
	return false
}
