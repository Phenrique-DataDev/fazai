package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestLaunchAppByNameAndBundleID(t *testing.T) {
	for _, tc := range []struct{ app, option, want string }{
		{"Safari", "-a", "Safari"},
		{"  Visual Studio Code ", "-a", "Visual Studio Code"},
		{"Calculator.app", "-a", "Calculator"},
		{"zoom.us", "-a", "zoom.us"},
		{"Pré-Visualização", "-a", "Pré-Visualização"},
		{"com.apple.Safari", "-b", "com.apple.Safari"},
	} {
		c := newConvDeps(t)
		p := c.prepare(t, "launch_app", jsonArgs(t, map[string]any{"app": tc.app}))
		if n := len(c.cmds.Calls()); n != 0 {
			t.Fatalf("%q: Prepare ran %d commands", tc.app, n)
		}
		if !p.Mutates || !p.RequiresTakeover || p.MandatoryApproval || p.Consequential {
			t.Fatalf("%q: flags %+v", tc.app, p)
		}
		if p.Step.Title != "Launching “"+tc.want+"”" || !strings.Contains(p.Step.Detail, tc.want) {
			t.Fatalf("%q: step %+v", tc.app, p.Step)
		}
		res, err := p.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		calls := c.cmds.Calls()
		if len(calls) != 1 {
			t.Fatalf("%q: %d commands", tc.app, len(calls))
		}
		wantArgv(t, calls[0], "/usr/bin/open", tc.option, tc.want)
		if calls[0].Lifetime != Detached || calls[0].Dir != "/work" {
			t.Fatalf("%q: cmd %+v", tc.app, calls[0])
		}
		if got := resText(t, res); got != "Launched "+tc.want+"." {
			t.Fatalf("result %q", got)
		}
	}
}

func TestLaunchAppRejectsWhatIsNotAnApp(t *testing.T) {
	c := newConvDeps(t)
	for _, app := range []string{
		"", "   ", ".app", "-evil", "--args", ".hidden", "../x", "/Applications/Safari.app", "a/b", `a\b`, "a:b",
		"x; rm -rf ~", "$(id)", "`id`", "a|b", "a>b", `x"y`, "fire\nfox", "fire\x00fox", "a\u2028b", "a\u202eb",
		strings.Repeat("a", maxAppName+1),
	} {
		c.prepareErr(t, "launch_app", jsonArgs(t, map[string]any{"app": app}))
	}
	c.prepareErr(t, "launch_app", `{}`)
	c.prepareErr(t, "launch_app", `{"app":"x","argv":["y"]}`)
	c.prepare(t, "launch_app", jsonArgs(t, map[string]any{"app": strings.Repeat("é", maxAppName)}))
}

func TestOpenURL(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "open_url", `{"url":" HTTPS://example.com/a?b=1#c "}`)
	if !p.Mutates || !p.RequiresTakeover || p.Step.Title != "Opening example.com" {
		t.Fatalf("prepared %+v", p)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantArgv(t, c.cmds.Calls()[0], "/usr/bin/open", "HTTPS://example.com/a?b=1#c")
	if !strings.Contains(resText(t, res), "default browser") {
		t.Fatalf("result %q", resText(t, res))
	}
	c = newConvDeps(t) // prepareErr wants no command at all
	for _, u := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "-a Calculator", "x-apple.systempreferences:x", "https://", "https://u:p@example.com"} {
		c.prepareErr(t, "open_url", jsonArgs(t, map[string]any{"url": u}))
	}
}

func TestOpenFailureAndReset(t *testing.T) {
	c := newConvDeps(t)
	c.cmds.res = CmdResult{ExitCode: 1}
	_, err := c.prepare(t, "launch_app", `{"app":"Nope"}`).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "check that Nope is installed") {
		t.Fatalf("err %v", err)
	}
	c.cmds.res, c.cmds.err = CmdResult{}, errors.New("start open: not found")
	if _, err := c.prepare(t, "open_url", `{"url":"https://example.com"}`).Run(context.Background()); err == nil {
		t.Fatal("a failed start must be an error")
	}
	c.cmds.err = nil
	p, before := c.prepare(t, "launch_app", `{"app":"Safari"}`), len(c.cmds.Calls())
	c.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil || len(c.cmds.Calls()) != before {
		t.Fatalf("a reset must stop the launch: err %v", err)
	}
}
