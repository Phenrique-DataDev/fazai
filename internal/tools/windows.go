package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func windowsDef() *toolDef {
	return &toolDef{
		name: "windows",
		desc: "List the open windows: id, app, title, output, workspace and whether each is focused. Use the id with focus_window.",
		prepare: func(r *Registry, _ context.Context, _ map[string]any) (Prepared, error) {
			return Prepared{
				Step: core.Step{Tool: "windows", Title: "Listing windows"},
				Run: func(ctx context.Context) (mcp.CallResult, error) {
					if r.deps.Windows == nil {
						return mcp.CallResult{}, errors.New("tools: windows are unavailable")
					}
					ws, err := r.deps.Windows.List(ctx)
					if err != nil {
						return mcp.CallResult{}, fmt.Errorf("tools: list windows: %w", err)
					}
					return textResult(windowList(ws)), nil
				},
			}, nil
		},
	}
}

func windowList(ws []desktop.Window) string {
	if len(ws) == 0 {
		return "No windows.\n"
	}
	var b strings.Builder
	for _, w := range ws {
		fmt.Fprintf(&b, "- %s: %q (%s)", w.ID, w.Title, w.AppID)
		if w.Output != "" {
			fmt.Fprintf(&b, " on %s", w.Output)
		}
		if w.Workspace != "" {
			fmt.Fprintf(&b, " workspace %s", w.Workspace)
		}
		if !w.Bounds.Empty() {
			fmt.Fprintf(&b, ", rect (%g,%g) %gx%g", w.Bounds.X, w.Bounds.Y, w.Bounds.W, w.Bounds.H)
		}
		if w.Focused {
			b.WriteString(", focused")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func focusWindowDef() *toolDef {
	return &toolDef{
		name: "focus_window",
		desc: "Raise and focus a window by its id from the windows list.",
		args: append([]argSpec{
			{name: "id", typ: "string", required: true, desc: "Window id from the windows tool"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			if r.deps.Windows == nil {
				return Prepared{}, errors.New("tools: windows are unavailable")
			}
			id := argStr(args, "id")
			// Grounding: resolve the title for the step and fail early on an unknown id.
			ws, err := r.deps.Windows.List(ctx)
			if err != nil {
				return Prepared{}, fmt.Errorf("tools: list windows: %w", err)
			}
			var title, appID string
			found := false
			for _, w := range ws {
				if w.ID == id {
					title, appID, found = w.Title, w.AppID, true
					break
				}
			}
			if !found {
				return Prepared{}, fmt.Errorf("tools: no window %q; call windows to list them", id)
			}
			label := argStr(args, "label")
			if label == "" {
				label = title
			}
			if label == "" {
				label = appID
			}
			if label == "" {
				label = id
			}
			// The detail must name the actual window even when the model's label says otherwise.
			actual := fmt.Sprintf("focus window %s", id)
			if title != "" || appID != "" {
				actual += fmt.Sprintf(" (%q %q)", title, appID)
			}
			// The app names the window on another day; the title often names a document.
			trace := "focus_window " + traceName(appID)
			if appID == "" {
				trace = "focus_window " + traceName(title)
			}
			gen := r.generation()
			step := core.Step{Tool: "focus_window", Title: fmt.Sprintf("Focusing “%s”", label),
				Detail: stepDetail(actual, args)}
			return Prepared{Step: step, Trace: trace, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.deps.Windows.Focus(ctx, id); err != nil {
					return mcp.CallResult{}, fmt.Errorf("tools: focus window: %w", err)
				}
				name := title
				if name == "" {
					name = appID
				}
				if name == "" {
					name = id
				}
				return textResult(fmt.Sprintf("Focused %q.", name)), nil
			}}, nil
		},
	}
}
