//go:build !windows

package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLaunchApp(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "launch_app", `{"app":"org.mozilla.firefox.desktop"}`)
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("Prepare ran %d commands", n)
	}
	if !p.Mutates || !p.RequiresTakeover || p.MandatoryApproval || p.Consequential {
		t.Fatalf("flags %+v", p)
	}
	if p.Step.Title != "Launching “org.mozilla.firefox”" || !strings.Contains(p.Step.Detail, "org.mozilla.firefox") {
		t.Fatalf("step %+v", p.Step)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	calls := c.cmds.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d calls", len(calls))
	}
	wantArgv(t, calls[0], "gtk-launch", "org.mozilla.firefox")
	if !calls[0].Detached || calls[0].ReapGroup || calls[0].Dir != "/work" {
		t.Fatalf("cmd %+v", calls[0])
	}
	if resText(t, res) != "Launched org.mozilla.firefox." {
		t.Fatalf("result %q", resText(t, res))
	}
}

func TestLaunchAppPlainIDAndLabel(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "launch_app", `{"app":"  kitty ","label":"the terminal"}`)
	if p.Step.Title != "Launching “the terminal”" {
		t.Fatalf("title %q", p.Step.Title)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantArgv(t, c.cmds.Calls()[0], "gtk-launch", "kitty")
}

func TestLaunchAppRejectsBadIDs(t *testing.T) {
	c := newConvDeps(t)
	for _, id := range []string{
		"", "   ", ".desktop", "-evil", "--help", "a b", "a;b", "a&&b", "$(id)", "`id`", "a|b", "a>b",
		"../x", "a/b", "/usr/share/applications/x.desktop", "fire\nfox", "fire\x00fox", `x"y`, "x'y", "ünï",
		strings.Repeat("a", 129),
	} {
		c.prepareErr(t, "launch_app", jsonArgs(t, map[string]any{"app": id}))
	}
	c.prepareErr(t, "launch_app", `{}`)
	c.prepareErr(t, "launch_app", `{"app":5}`)
	c.prepareErr(t, "launch_app", `{"app":"x","argv":["y"]}`)
	// Boundary: the longest allowed ID and the usual shapes.
	for _, id := range []string{strings.Repeat("a", 128), "org.gnome.Nautilus", "gimp-2.10", "a+b_c"} {
		c.prepare(t, "launch_app", jsonArgs(t, map[string]any{"app": id}))
	}
}

func TestLaunchAppNeverUsesAShell(t *testing.T) {
	c := newConvDeps(t)
	c.run(t, "launch_app", `{"app":"firefox"}`)
	argv0 := c.cmds.Calls()[0].Argv[0]
	if strings.HasSuffix(argv0, "sh") || strings.HasSuffix(argv0, "bash") {
		t.Fatalf("launched through a shell: %q", argv0)
	}
}

func TestLaunchAppFailure(t *testing.T) {
	c := newConvDeps(t)
	c.cmds.res = CmdResult{ExitCode: 1}
	p := c.prepare(t, "launch_app", `{"app":"nope"}`)
	_, err := p.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "gtk-launch failed (exit 1)") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err %v", err)
	}
	c.cmds.res, c.cmds.err = CmdResult{}, errors.New("start gtk-launch: not found")
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "tools: launch_app: start gtk-launch") {
		t.Fatalf("err %v", err)
	}
}

func TestHelperTimeoutAndCancel(t *testing.T) {
	c := newConvDeps(t)
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > helperTimeout {
			t.Errorf("helper deadline %v ok=%v", dl, ok)
		}
		return CmdResult{}, context.DeadlineExceeded
	}
	p := c.prepare(t, "launch_app", `{"app":"slow"}`)
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "did not finish within") {
		t.Fatalf("err %v", err)
	}

	started := make(chan struct{})
	c.cmds.fn = func(ctx context.Context, cmd Cmd) (CmdResult, error) {
		close(started)
		<-ctx.Done()
		return CmdResult{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx)
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestOpenURL(t *testing.T) {
	for _, u := range []string{
		"https://example.com/a?b=c&d=e#frag",
		"http://localhost:8080/",
		"HTTPS://Example.com/Path",
		"https://example.com/ünï/%20x",
		"  https://example.com  ",
	} {
		c := newConvDeps(t)
		p := c.prepare(t, "open_url", jsonArgs(t, map[string]any{"url": u}))
		if n := len(c.cmds.Calls()); n != 0 {
			t.Fatalf("Prepare ran %d commands", n)
		}
		if !p.Mutates || !p.RequiresTakeover || p.MandatoryApproval {
			t.Fatalf("%q: flags %+v", u, p)
		}
		want := strings.TrimSpace(u)
		if !strings.Contains(p.Step.Detail, want) {
			t.Fatalf("%q: detail %q", u, p.Step.Detail)
		}
		if _, err := p.Run(context.Background()); err != nil {
			t.Fatalf("%q: %v", u, err)
		}
		calls := c.cmds.Calls()
		if len(calls) != 1 {
			t.Fatalf("%q: %d calls", u, len(calls))
		}
		wantArgv(t, calls[0], "xdg-open", want)
		if !calls[0].Detached || calls[0].ReapGroup {
			t.Fatalf("%q: cmd %+v", u, calls[0])
		}
	}
}

func TestOpenURLRejects(t *testing.T) {
	c := newConvDeps(t)
	for _, u := range []string{
		"", "   ", "file:///etc/passwd", "javascript:alert(1)", "ftp://example.org/x", "mailto:a@b.c",
		"data:text/html,x", "x-scheme://h", "-oops", "--version", "example.com", "//example.com",
		"http://", "https://", "https:///path", "http://user:pw@example.com/", "http://user@example.com/",
		"http://exa mple.com", "http://exa\nmple.com", "http://example.com/\x00", "http://example.com/a\tb",
		"http://example.com/a\u2028b", "http://%zz", "http://[::1",
		"http://" + strings.Repeat("a", maxURLLen) + ".com",
	} {
		c.prepareErr(t, "open_url", jsonArgs(t, map[string]any{"url": u}))
	}
	c.prepareErr(t, "open_url", `{}`)
	c.prepareErr(t, "open_url", `{"url":5}`)
	c.prepareErr(t, "open_url", `{"url":"https://a.b","browser":"x"}`)
}

func TestOpenURLFailure(t *testing.T) {
	c := newConvDeps(t)
	c.cmds.res = CmdResult{ExitCode: 3}
	p := c.prepare(t, "open_url", `{"url":"https://example.com"}`)
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "xdg-open failed (exit 3)") {
		t.Fatalf("err %v", err)
	}
}

func TestOpenURLResetBeforeRun(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "open_url", `{"url":"https://example.com"}`)
	c.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want a reset error")
	}
	if n := len(c.cmds.Calls()); n != 0 {
		t.Fatalf("%d commands ran after a reset", n)
	}
}
