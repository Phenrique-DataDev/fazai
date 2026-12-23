package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// appIDRe is the desktop-file ID alphabet (e.g. "firefox", "org.gnome.Nautilus"): it must start
// with an alphanumeric so an ID can never be read as an option, and has no path separator or
// shell metacharacter. The ID is passed as one argv element anyway; this keeps it meaningful.
var appIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)

// parseAppID normalizes a desktop-file ID: surrounding space and a ".desktop" suffix are dropped.
func parseAppID(s string) (string, error) {
	id := strings.TrimSuffix(strings.TrimSpace(s), ".desktop")
	if !appIDRe.MatchString(id) {
		return "", fmt.Errorf("tools: launch_app: %q is not a desktop entry ID (letters, digits, \".\", \"_\", \"+\" and \"-\", e.g. \"firefox\" or \"org.gnome.Nautilus\")", s)
	}
	return id, nil
}

func launchAppDef() *toolDef {
	return &toolDef{
		name: "launch_app",
		desc: "Launch an installed application by its desktop entry ID (the .desktop file name without the suffix, e.g. \"firefox\", \"org.gnome.Nautilus\", \"kitty\"). " +
			"It starts the app; use windows afterwards to find its window. Fails if no such entry is installed.",
		args: append([]argSpec{
			{name: "app", typ: "string", required: true, desc: "Desktop entry ID, e.g. \"firefox\" or \"org.gnome.Nautilus.desktop\""},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			id, err := parseAppID(argStr(args, "app"))
			if err != nil {
				return Prepared{}, err
			}
			label := argStr(args, "label")
			if label == "" {
				label = id
			}
			gen := r.generation()
			step := core.Step{Tool: "launch_app", Title: fmt.Sprintf("Launching “%s”", label),
				Detail: stepDetail("launch desktop entry "+id, args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				err := r.runHelper(ctx, helper{tool: "launch_app", argv: []string{"gtk-launch", id},
					timeout: helperTimeout, hint: "; check that a desktop entry named " + id + " is installed"})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Launched %s.", id)), nil
			}}, nil
		},
	}
}

// openURLWait is how long open_url waits for xdg-open to report a failure. Without a desktop
// environment it knows (niri, sway), xdg-open runs the browser itself and exits only when the
// browser does, so one still running after this has found a browser.
const openURLWait = 3 * time.Second

// openURL runs xdg-open and never kills it: it may be the user's browser by then, with their tabs.
func (r *Registry) openURL(ctx context.Context, url string) (string, error) {
	// url starts with "http", so xdg-open cannot read it as an option.
	c, err := r.newCmd([]string{"xdg-open", url}, nil, 0)
	if err != nil {
		return "", err
	}
	c.Lifetime, c.KeepRunning = Detached, true
	res, waiting, err := r.execute(ctx, c, openURLWait)
	switch {
	case err != nil:
		return "", failure(ctx, "open_url", err)
	case waiting:
		return fmt.Sprintf("Opening %s in the default browser. Take a screenshot to see whether it has loaded.", url), nil
	case res.ExitCode != 0:
		return "", fmt.Errorf("tools: open_url: xdg-open failed (exit %d); check that a default browser is configured", res.ExitCode)
	}
	return fmt.Sprintf("Opened %s in the default browser.", url), nil
}

func openURLDef() *toolDef {
	return &toolDef{
		name: "open_url",
		desc: "Open an http or https URL in the user's default browser. Other schemes are refused.",
		args: append([]argSpec{
			{name: "url", typ: "string", required: true, desc: "The http:// or https:// URL to open"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			s, u, err := validateURL(argStr(args, "url"))
			if err != nil {
				return Prepared{}, err
			}
			gen := r.generation()
			step := core.Step{Tool: "open_url", Title: fmt.Sprintf("Opening %s", u.Hostname()),
				Detail: stepDetail("open "+s, args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				text, err := r.openURL(ctx, s)
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(text), nil
			}}, nil
		},
	}
}
