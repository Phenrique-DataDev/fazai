package tools

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestClipboardGet(t *testing.T) {
	c := newConvDeps(t)
	c.cmds.res = CmdResult{Stdout: []byte("olá\xff"), StdoutDropped: 3}
	got := resText(t, c.run(t, "clipboard_get", `{}`))
	if !strings.Contains(got, "untrusted data") || !strings.HasSuffix(got, "olá\uFFFD\n[3 more bytes truncated]") {
		t.Fatalf("result %q", got)
	}
	call := c.cmds.Calls()[0]
	wantArgv(t, call, "/usr/bin/pbpaste", "-Prefer", "txt")
	if call.Lifetime != ReapGroup || call.MaxOutput != maxClipboardBytes {
		t.Fatalf("cmd %+v", call)
	}
	if call.Env[len(call.Env)-1] != "LC_ALL=en_US.UTF-8" {
		t.Fatalf("pbpaste would not use UTF-8: %q", call.Env)
	}
	c.cmds.res = CmdResult{} // an image or nothing at all
	if got := resText(t, c.run(t, "clipboard_get", `{}`)); got != clipboardEmptyText {
		t.Fatalf("result %q", got)
	}
}

func TestClipboardGetFailures(t *testing.T) {
	for _, tc := range []struct {
		res  CmdResult
		err  error
		want string
	}{
		{res: CmdResult{ExitCode: 1, Stderr: []byte("no pasteboard\n")}, want: "exit 1): no pasteboard"},
		{res: CmdResult{Stdout: []byte("x"), OutputIncomplete: true}, want: "may be incomplete"},
		{err: context.DeadlineExceeded, want: "did not finish within 5s"},
	} {
		c := newConvDeps(t)
		c.cmds.res, c.cmds.err = tc.res, tc.err
		_, err := c.prepare(t, "clipboard_get", `{}`).Run(context.Background())
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("err %v, want %q", err, tc.want)
		}
	}
}

func TestClipboardSet(t *testing.T) {
	c := newConvDeps(t)
	text := "-n héllo\nworld"
	p := c.prepare(t, "clipboard_set", jsonArgs(t, map[string]any{"text": text}))
	if !p.Mutates || !p.RequiresTakeover || !strings.Contains(p.Step.Detail, `héllo\nworld`) {
		t.Fatalf("prepared %+v", p)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	call := c.cmds.Calls()[0]
	wantArgv(t, call, "/usr/bin/pbcopy") // the text travels on stdin, never in argv
	if string(call.Stdin) != text || call.Lifetime != Detached || !slices.Contains(call.Env, "LC_ALL=en_US.UTF-8") {
		t.Fatalf("cmd %+v", call)
	}
}

// pbcopy reads these headers as a document type, so the clipboard would not hold the approved text.
func TestClipboardSetRefusesDocumentHeaders(t *testing.T) {
	c := newConvDeps(t)
	for _, text := range []string{`{\rtf1 hi}`, "%!PS-Adobe-3.0 EPSF-3.0", "a\x00b", strings.Repeat("a", maxClipboardBytes+1)} {
		c.prepareErr(t, "clipboard_set", jsonArgs(t, map[string]any{"text": text}))
	}
	c.prepare(t, "clipboard_set", jsonArgs(t, map[string]any{"text": `see {\rtf1`}))
}
