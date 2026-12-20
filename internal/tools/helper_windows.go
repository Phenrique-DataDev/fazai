//go:build windows

package tools

import (
	"context"
	"fmt"
)

// Pseudo commands for the in-process Win32 helpers. With the production runner they never reach a
// process: the helper runs in fazai itself. With an injected Runner (tests, Exec.Runner) they are
// handed to it instead, so a test sees exactly what would happen and nothing reaches the user's
// real clipboard, browser or Start menu, as on Linux where those helpers are commands.
const (
	helperOpen         = "fazai-win32:open"
	helperClipboardGet = "fazai-win32:clipboard-get"
	helperClipboardSet = "fazai-win32:clipboard-set"
)

// helperInjected reports whether an injected Runner must receive the helper.
func (r *Registry) helperInjected() bool { return r.deps.Exec.Runner != nil }

// runInjected hands a helper to the injected Runner and turns a non-zero exit into an error.
func (r *Registry) runInjected(ctx context.Context, c Cmd) (CmdResult, error) {
	res, err := r.deps.Exec.Runner.Run(ctx, c)
	if err != nil {
		return res, err
	}
	if res.ExitCode != 0 {
		return res, fmt.Errorf("%s exited with status %d", c.Argv[0], res.ExitCode)
	}
	return res, nil
}

// open runs ShellExecute on target, or hands it to the injected Runner.
func (r *Registry) open(ctx context.Context, target string) error {
	if r.helperInjected() {
		_, err := r.runInjected(ctx, Cmd{Argv: []string{helperOpen, target}, Detached: true})
		return err
	}
	return shellOpen(target)
}

func (r *Registry) clipboardRead(ctx context.Context) (string, int64, error) {
	if r.helperInjected() {
		res, err := r.runInjected(ctx, Cmd{Argv: []string{helperClipboardGet}, MaxOutput: maxClipboardBytes})
		return string(res.Stdout), res.StdoutDropped, err
	}
	return readClipboard()
}

func (r *Registry) clipboardWrite(ctx context.Context, text string) error {
	if r.helperInjected() {
		_, err := r.runInjected(ctx, Cmd{Argv: []string{helperClipboardSet}, Stdin: []byte(text), Detached: true})
		return err
	}
	return writeClipboard(text)
}
