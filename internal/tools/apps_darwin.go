package tools

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// openCommand hands apps and pages to Launch Services. What it starts is launchd's child, not
// fazai's: it outlives fazai and doesn't act under the permissions the user gave fazai.
const openCommand = "/usr/bin/open"

const maxAppName = 128

// bundleIDRe is a bundle identifier with at least three parts ("com.apple.Safari"). Names with
// fewer dots are app names: "zoom.us" is one.
var bundleIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*(\.[A-Za-z0-9-]+){2,}$`)

// parseMacApp checks an app name or bundle identifier and returns it with the open option that
// takes it. A name may hold spaces and any letters, but nothing that open would read as a path or
// an option.
func parseMacApp(s string) (option, app string, err error) {
	app = strings.TrimSuffix(strings.TrimSpace(s), ".app")
	bad := func(why string) error {
		return fmt.Errorf("tools: launch_app: %q %s; give an application name (\"Safari\") or bundle identifier (\"com.apple.Safari\")", s, why)
	}
	switch {
	case app == "":
		return "", "", bad("is empty")
	case utf8.RuneCountInString(app) > maxAppName:
		return "", "", bad("is too long")
	case strings.HasPrefix(app, "-") || strings.HasPrefix(app, "."):
		return "", "", bad("can't start with \"-\" or \".\"")
	case strings.ContainsAny(app, `/\:`):
		return "", "", bad("is a path")
	case strings.ContainsAny(app, ";|$`<>\"*?~"):
		// No shell is involved; a command line here is a mistake or an attack, never an app.
		return "", "", bad("has characters no application name has")
	}
	for _, r := range app {
		if r == utf8.RuneError || (!unicode.IsGraphic(r) || unicode.In(r, unicode.Zl, unicode.Zp)) {
			return "", "", bad("has characters no application name has")
		}
	}
	if bundleIDRe.MatchString(app) {
		return "-b", app, nil
	}
	return "-a", app, nil
}

func launchAppDef() *toolDef {
	return &toolDef{
		name: "launch_app",
		desc: "Launch an installed application by name (e.g. \"Safari\", \"Visual Studio Code\") or bundle identifier (e.g. \"com.apple.Safari\"). No paths or arguments. " +
			"It starts the app, or brings it forward if it is running; use windows afterwards to find its window. Fails if no such app is installed.",
		args: append([]argSpec{
			{name: "app", typ: "string", required: true, desc: "Application name or bundle identifier, e.g. \"Safari\" or \"com.apple.Safari\""},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			option, app, err := parseMacApp(argStr(args, "app"))
			if err != nil {
				return Prepared{}, err
			}
			label := argStr(args, "label")
			if label == "" {
				label = app
			}
			step := core.Step{Tool: "launch_app", Title: fmt.Sprintf("Launching “%s”", label), Detail: stepDetail("launch application "+app, args)}
			return r.openPrepared(step, helper{tool: "launch_app", argv: []string{openCommand, option, app},
				hint: "; check that " + app + " is installed"}, fmt.Sprintf("Launched %s.", app)), nil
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
			step := core.Step{Tool: "open_url", Title: fmt.Sprintf("Opening %s", u.Hostname()), Detail: stepDetail("open "+s, args)}
			// s starts with "http", so open cannot read it as an option.
			return r.openPrepared(step, helper{tool: "open_url", argv: []string{openCommand, s},
				hint: "; check that a default browser is configured"}, fmt.Sprintf("Opened %s in the default browser.", s)), nil
		},
	}
}

// openPrepared is the common run path of the two tools: recheck, start open, report done.
func (r *Registry) openPrepared(step core.Step, h helper, done string) Prepared {
	gen := r.generation()
	h.timeout = helperTimeout
	return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
		if err := ctx.Err(); err != nil {
			return mcp.CallResult{}, err
		}
		if err := r.verifyTarget(ctx, ground{gen: gen}); err != nil {
			return mcp.CallResult{}, err
		}
		if err := r.runHelper(ctx, h); err != nil {
			return mcp.CallResult{}, err
		}
		return textResult(done), nil
	}}
}
