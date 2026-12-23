package main

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

// The accessibility check's texts from internal/health on macOS and the exact lines doctor prints
// for them, title column included.
const (
	a11ySkippedText = "Accessibility isn't checked in this build"
	a11yMissingText = "Accessibility isn't available"
	a11ySkippedLine = "  skip  Accessibility      Accessibility isn't checked in this build\n"
	a11yMissingLine = "  warn  Accessibility      Accessibility isn't available\n"
)

func TestHeadlessNeedsTheDemo(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	if err := preparePlatform(daemonOptions{Headless: true}); !errors.Is(err, errHeadlessMac) {
		t.Errorf("a real daemon without its interface: %v", err)
	}
	for _, opts := range []daemonOptions{{Demo: true, Headless: true}, {Demo: true}} {
		if err := preparePlatform(opts); err != nil || os.Getenv("PATH") != "/usr/bin:/bin" {
			t.Errorf("preparePlatform(%+v) = %v, PATH %q", opts, err, os.Getenv("PATH"))
		}
	}
	if err := preparePlatform(daemonOptions{}); err != nil || !strings.Contains(os.Getenv("PATH"), "/usr/local/bin") {
		t.Errorf("a real daemon: %v, PATH %q", err, os.Getenv("PATH"))
	}
}

// The real backends, with no watcher running in this process: every way to act must refuse before
// it reaches the desktop. The points and ids would be valid ones.
func TestNothingActsWithoutTheWatcher(t *testing.T) {
	if takeover.Ready() == nil {
		t.Fatal("a watcher is healthy inside a unit test")
	}
	b, ctx, p := desktopBackends(), t.Context(), desktop.Point{X: 10, Y: 10}
	for name, act := range map[string]func() error{
		"move":   func() error { return b.Input.Move(ctx, p) },
		"click":  func() error { return b.Input.Click(ctx, p, desktop.ButtonLeft, 1) },
		"drag":   func() error { return b.Input.Drag(ctx, p, p) },
		"scroll": func() error { return b.Input.Scroll(ctx, p, 0, 1) },
		"keys":   func() error { return b.Input.Keys(ctx, []string{"esc"}) },
		"type":   func() error { return b.Input.Type(ctx, "x") },
	} {
		if err := act(); err == nil {
			t.Errorf("%s went through without a takeover watcher", name)
		}
	}
}

func TestTakeoverCantBeTurnedOff(t *testing.T) {
	isolateProfile(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	st, err := config.New(config.Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	s := core.DefaultSettings()
	s.NeedTakeover = false
	if err := st.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	c, err := newCore(t.Context(), core.NopOverlay{}, daemonOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Controller().Settings().NeedTakeover {
		t.Fatal("the settings file turned takeover detection off")
	}
}

// macOS shows its question once, so each click must open the list as well.
func TestAskingOpensTheList(t *testing.T) {
	open, failed := openPrivacyPane, errors.New("no System Settings")
	t.Cleanup(func() { openPrivacyPane = open })
	var did []string
	openPrivacyPane = func(pane string) error { did = append(did, pane); return failed }
	ask := askFor(func() { did = append(did, "asked") }, "Privacy_ListenEvent")
	for range 2 {
		if err := ask(); !errors.Is(err, failed) {
			t.Errorf("the failure is lost: %v", err)
		}
	}
	if want := []string{"asked", "Privacy_ListenEvent", "asked", "Privacy_ListenEvent"}; !slices.Equal(did, want) {
		t.Errorf("%v, want %v", did, want)
	}
}

// The settings window drops a permission that lacks a function, and those after it.
func TestPermissionsAreComplete(t *testing.T) {
	ps := macPermissions()
	if len(ps) != 3 {
		t.Fatalf("%d permissions, want 3", len(ps))
	}
	for _, p := range ps {
		if p.Title == "" || p.Why == "" || p.Granted == nil || p.Request == nil {
			t.Errorf("incomplete permission %+v", p.Title)
		}
	}
}
