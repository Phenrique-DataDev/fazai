//go:build windows

package tools

import (
	"context"
	"strings"
	"testing"
)

// The Win32 helpers must reach an injected Runner and never the real desktop: a test that ran
// them in process would overwrite the user's clipboard or open their browser.
func TestWin32HelpersGoToTheInjectedRunner(t *testing.T) {
	realOpen, realRead, realWrite := shellOpen, readClipboard, writeClipboard
	defer func() { shellOpen, readClipboard, writeClipboard = realOpen, realRead, realWrite }()
	shellOpen = func(string) error { t.Error("ShellExecute ran in process"); return nil }
	readClipboard = func() (string, int64, error) { t.Error("clipboard read in process"); return "", 0, nil }
	writeClipboard = func(string) error { t.Error("clipboard written in process"); return nil }

	c := newConvDeps(t)
	c.cmds.fn = func(_ context.Context, cmd Cmd) (CmdResult, error) {
		if cmd.Argv[0] == helperClipboardGet {
			return CmdResult{Stdout: []byte("pasted")}, nil
		}
		return CmdResult{}, nil
	}
	run := func(tool, args string) string {
		t.Helper()
		res, err := c.prepare(t, tool, args).Run(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return resText(t, res)
	}
	run("launch_app", `{"app":"notepad.exe"}`)
	run("launch_app", `{"app":"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App"}`)
	run("open_url", `{"url":"https://example.com/a?b=1"}`)
	run("clipboard_set", `{"text":"--hello"}`)
	if got := run("clipboard_get", `{}`); !strings.Contains(got, "pasted") || !strings.Contains(got, "untrusted") {
		t.Fatalf("clipboard_get = %q", got)
	}
	calls := c.cmds.Calls()
	want := [][]string{
		{helperOpen, "notepad"},
		{helperOpen, `shell:AppsFolder\Microsoft.WindowsCalculator_8wekyb3d8bbwe!App`},
		{helperOpen, "https://example.com/a?b=1"},
		{helperClipboardSet},
		{helperClipboardGet},
	}
	if len(calls) != len(want) {
		t.Fatalf("%d helper calls, want %d: %+v", len(calls), len(want), calls)
	}
	for i, w := range want {
		wantArgv(t, calls[i], w...)
	}
	if string(calls[3].Stdin) != "--hello" {
		t.Fatalf("clipboard_set stdin %q", calls[3].Stdin)
	}
}

func TestWin32HelperFailureIsAnError(t *testing.T) {
	c := newConvDeps(t)
	c.cmds.res = CmdResult{ExitCode: 2}
	if _, err := c.prepare(t, "open_url", `{"url":"https://example.com"}`).Run(context.Background()); err == nil {
		t.Fatal("a failed helper was reported as opened")
	}
}

func TestWindowsShellLine(t *testing.T) {
	argv := shellArgv(`echo "a b" & ver`)
	if len(argv) != 5 || argv[1] != "/d" || argv[2] != "/s" || argv[3] != "/c" || argv[4] != `echo "a b" & ver` {
		t.Fatalf("argv %q", argv)
	}
	if !isPathKey("Path") || !isPathKey("PATH") || isPathKey("PATHEXT") {
		t.Fatal("PATH matching on Windows is case-insensitive and exact")
	}
}
