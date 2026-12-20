//go:build windows

package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// shellOpen asks the Windows shell to open file the way the Run dialog would. Tests replace it.
var shellOpen = func(file string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	f, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, f, nil, nil, windows.SW_SHOWNORMAL)
}

// appNameRe accepts a program the shell resolves by name (App Paths or PATH, e.g. "notepad",
// "msedge", "code") or a Store app's AppUserModelID ("Microsoft.WindowsCalculator_8wekyb3d8bbwe!App").
// It starts with an alphanumeric and has no path separator, quote or shell metacharacter.
var appNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}(![A-Za-z0-9._-]{1,64})?$`)

func parseAppID(s string) (string, error) {
	id := strings.TrimSuffix(strings.TrimSpace(s), ".exe")
	if !appNameRe.MatchString(id) {
		return "", fmt.Errorf("tools: launch_app: %q is not an app name (a program such as \"notepad\" or \"msedge\", or an app ID such as \"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\")", s)
	}
	return id, nil
}

// shellTarget is what the shell opens for id: Store apps through the AppsFolder namespace,
// programs by name so App Paths and PATH resolve them.
func shellTarget(id string) string {
	if strings.Contains(id, "!") {
		return `shell:AppsFolder\` + id
	}
	return id
}

func launchAppDef() *toolDef {
	return &toolDef{
		name: "launch_app",
		desc: "Launch an installed application by program name (e.g. \"notepad\", \"msedge\", \"code\") or by Store app ID (e.g. \"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\"). " +
			"It starts the app; use windows afterwards to find its window. Fails if Windows cannot find it.",
		args: append([]argSpec{
			{name: "app", typ: "string", required: true, desc: "Program name or Store app ID, e.g. \"notepad\" or \"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\""},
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
				Detail: stepDetail("launch app "+id, args)}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				if err := ctx.Err(); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
					return mcp.CallResult{}, err
				}
				if err := r.open(ctx, shellTarget(id)); err != nil {
					return mcp.CallResult{}, fmt.Errorf("tools: launch_app: Windows could not start %s: %w", id, err)
				}
				return textResult(fmt.Sprintf("Launched %s.", id)), nil
			}}, nil
		},
	}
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
				// validateURL admits only http(s), so the shell hands it to the default browser.
				if err := r.open(ctx, s); err != nil {
					return mcp.CallResult{}, fmt.Errorf("tools: open_url: %w; check that a default browser is configured", err)
				}
				return textResult(fmt.Sprintf("Opened %s in the default browser.", s)), nil
			}}, nil
		},
	}
}
