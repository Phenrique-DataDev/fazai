package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// clipboardEmpty are the wl-paste messages for "nothing to paste"; they are an answer, not a failure.
var clipboardEmpty = []string{"nothing is copied", "no selection", "no suitable type"}

func clipboardGetDef() *toolDef {
	return &toolDef{
		name: "clipboard_get",
		desc: clipboardGetDesc,
		prepare: func(r *Registry, _ context.Context, _ map[string]any) (Prepared, error) {
			step := core.Step{Tool: "clipboard_get", Title: "Reading the clipboard"}
			gen := r.generation()
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				// "--type text" picks a plain-text flavour; --no-newline keeps the bytes as copied.
				c, err := r.newCmd([]string{"wl-paste", "--no-newline", "--type", "text"}, nil, maxClipboardBytes)
				if err != nil {
					return mcp.CallResult{}, err
				}
				c.Lifetime = ReapGroup // wl-paste only reads: nothing it starts may outlive it
				res, timedOut, err := r.execute(ctx, c, clipboardTimeout)
				switch {
				case err != nil:
					return mcp.CallResult{}, failure(ctx, "clipboard_get", err)
				case timedOut:
					return mcp.CallResult{}, fmt.Errorf("tools: clipboard_get: wl-paste did not finish within %s", clipboardTimeout)
				case res.ExitCode != 0:
					low := strings.ToLower(string(res.Stderr))
					for _, m := range clipboardEmpty {
						if strings.Contains(low, m) {
							return textResult(clipboardEmptyText), nil
						}
					}
					return mcp.CallResult{}, fmt.Errorf("tools: clipboard_get: wl-paste failed (exit %d): %s", res.ExitCode, snippet(res.Stderr))
				}
				if res.OutputIncomplete {
					return mcp.CallResult{}, errors.New("tools: clipboard_get: the clipboard read may be incomplete (a process outside wl-paste's group kept its output open)")
				}
				return clipboardGetResult(res.Stdout, res.StdoutDropped), nil
			}}, nil
		},
	}
}

func clipboardSetDef() *toolDef {
	return &toolDef{
		name: "clipboard_set",
		desc: clipboardSetDesc,
		args: append([]argSpec{
			{name: "text", typ: "string", required: true, desc: "The text to put on the clipboard"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			text := argStr(args, "text")
			if err := checkClipboardText(text); err != nil {
				return Prepared{}, err
			}
			gen := r.generation()
			step := core.Step{Tool: "clipboard_set", Title: "Copying to the clipboard", Detail: stepDetail(clipboardSetDetail(text), args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				// The text goes over stdin, never argv: it can be long and may start with "-".
				// Detached: wl-copy forks a child that keeps serving the selection; it must outlive
				// this call and must not be handed a pipe of ours.
				err := r.runHelper(ctx, helper{tool: "clipboard_set",
					argv:    []string{"wl-copy", "--type", "text/plain;charset=utf-8"},
					stdin:   []byte(text),
					timeout: clipboardTimeout,
					hint:    "; check that a Wayland session with wl-clipboard is available"})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return clipboardSetResult(text), nil
			}}, nil
		},
	}
}
