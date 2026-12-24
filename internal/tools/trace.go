package tools

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// maxTraceName bounds a name read from an app or page, in characters.
const maxTraceName = 80

// traceFor describes a changing step in terms that still mean something on another day: what was
// acted on, never where. Screenshot pixels, refs, window and tab ids are left out because they
// are gone by then. So are typed text, clipboard text and commands, which can hold a secret and
// belong to the request, not to the way. click_element, set_text and focus_window describe
// themselves, from the element or window they resolved.
func traceFor(name string, args map[string]any) string {
	switch name {
	case "type_text", "clipboard_set":
		return name + " (the text isn't kept)"
	case "run_command":
		return name + " (the command isn't kept)"
	case "launch_app":
		return name + " " + traceName(argStr(args, "app"))
	case "open_url", "browser_open", "browser_navigate":
		return name + " " + traceURL(argStr(args, "url"))
	case "press_keys":
		keys := argStrs(args, "keys")
		if typesText(keys) {
			return name + " (the text isn't kept)"
		}
		return name + " " + strings.Join(keys, "+")
	case "browser_press":
		return name + " " + argStr(args, "key") + traceLabel(args)
	case "browser_scroll":
		return name + " " + argStr(args, "direction") + traceLabel(args)
	}
	return name + traceLabel(args)
}

// traceLabel is the target as the model named it, the only lasting description of a point on a
// screenshot or of an element in a browser snapshot.
func traceLabel(args map[string]any) string {
	if l := argStr(args, "label"); l != "" {
		return " on " + traceName(l)
	}
	return ""
}

func traceElement(snap *a11ySnap, n desktop.A11yNode) string {
	s := n.Role
	if s == "" {
		s = "element"
	}
	if n.Name != "" {
		s += " " + traceName(n.Name)
	}
	if snap.app != "" {
		s += " in " + traceName(snap.app)
	}
	return s
}

// traceName quotes a name from outside fazai: one line, bounded, control characters escaped.
func traceName(s string) string {
	if r := []rune(s); len(r) > maxTraceName {
		s = string(r[:maxTraceName-1]) + "…"
	}
	return fmt.Sprintf("%q", s)
}

// traceURL drops the query and fragment, where sites put tokens and what was searched for.
func traceURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "(the address isn't kept)"
	}
	short := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	s := short.String()
	if len(s) > 200 {
		short.Path = ""
		return fmt.Sprintf("%q (the rest of the address isn't kept)", short.String())
	}
	s = fmt.Sprintf("%q", s) // some addresses hold characters that can't be shown
	if u.RawQuery != "" || u.Fragment != "" {
		s += " (the rest of the address isn't kept)"
	}
	return s
}

// typesText reports a chord that only writes characters: it is typing, one key at a time.
func typesText(keys []string) bool {
	for _, k := range keys {
		if len(k) > 1 && k != "shift" && k != "space" {
			return false
		}
	}
	return true
}
