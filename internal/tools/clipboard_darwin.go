package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	pasteCommand = "/usr/bin/pbpaste"
	copyCommand  = "/usr/bin/pbcopy"

	// clipboardLocale makes both commands use UTF-8. They take their encoding from the locale,
	// which an app opened from the Finder doesn't have; without one, accents are lost.
	clipboardLocale = "LC_ALL=en_US.UTF-8"
)

// clipboardFormats are the headers that make pbcopy store its input as a document of that type
// instead of as text.
var clipboardFormats = []string{`{\rtf`, "%!PS"}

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
				c, err := r.newCmd([]string{pasteCommand, "-Prefer", "txt"}, nil, maxClipboardBytes)
				if err != nil {
					return mcp.CallResult{}, err
				}
				c.Env = append(c.Env, clipboardLocale)
				c.Lifetime = ReapGroup // pbpaste only reads: nothing it starts may outlive it
				res, timedOut, err := r.execute(ctx, c, clipboardTimeout)
				switch {
				case err != nil:
					return mcp.CallResult{}, failure(ctx, "clipboard_get", err)
				case timedOut:
					return mcp.CallResult{}, fmt.Errorf("tools: clipboard_get: pbpaste did not finish within %s; macOS may be asking the user to allow it", clipboardTimeout)
				case res.ExitCode != 0:
					return mcp.CallResult{}, fmt.Errorf("tools: clipboard_get: pbpaste failed (exit %d): %s", res.ExitCode, snippet(res.Stderr))
				case res.OutputIncomplete:
					return mcp.CallResult{}, errors.New("tools: clipboard_get: the clipboard read may be incomplete (a process outside pbpaste's group kept its output open)")
				}
				// No text is an empty answer: pbpaste prints nothing for images and files.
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
			for _, f := range clipboardFormats {
				if strings.HasPrefix(text, f) {
					return Prepared{}, fmt.Errorf("tools: clipboard_set: text that starts with %q would be stored as a document, not as text", f)
				}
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
				err := r.runHelper(ctx, helper{tool: "clipboard_set", argv: []string{copyCommand}, env: []string{clipboardLocale},
					stdin: []byte(text), timeout: clipboardTimeout, hint: "; try again"})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return clipboardSetResult(text), nil
			}}, nil
		},
	}
}
