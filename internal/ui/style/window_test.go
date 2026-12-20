//go:build !windows

package style

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// ---- A small CSS reader: rules, declarations, inclusive box sizes ----

type winRule struct {
	sels  []string
	decls map[string]string
}

var commentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)

// windowRules reads css into rules. @define-color lines are dropped first; any other @-line
// would land in a selector head and fail the scope test.
func windowRules(css string) []winRule {
	var kept []string
	for _, line := range strings.Split(commentRe.ReplaceAllString(css, ""), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "@define-color") {
			kept = append(kept, line)
		}
	}
	src := strings.Join(kept, "\n")
	var out []winRule
	for {
		open := strings.Index(src, "{")
		if open < 0 {
			return out
		}
		end := strings.Index(src[open:], "}")
		if end < 0 {
			return out
		}
		r := winRule{decls: map[string]string{}}
		for _, s := range strings.Split(src[:open], ",") {
			r.sels = append(r.sels, strings.Join(strings.Fields(s), " "))
		}
		for _, d := range strings.Split(src[open+1:open+end], ";") {
			if name, val, ok := strings.Cut(d, ":"); ok {
				r.decls[strings.TrimSpace(name)] = strings.TrimSpace(val)
			}
		}
		out = append(out, r)
		src = src[open+end+1:]
	}
}

// decl is the value of prop on the rules whose selector list contains sel exactly; the last
// rule that sets it wins, as in the cascade at equal specificity.
func decl(rules []winRule, sel, prop string) (string, bool) {
	val, found := "", false
	for _, r := range rules {
		if slices.Contains(r.sels, sel) {
			if v, ok := r.decls[prop]; ok {
				val, found = v, true
			}
		}
	}
	return val, found
}

func mustDecl(t *testing.T, rules []winRule, sel, prop string) string {
	t.Helper()
	v, ok := decl(rules, sel, prop)
	if !ok {
		t.Fatalf("no %s on %q", prop, sel)
	}
	return v
}

func parsePx(t *testing.T, v string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(v), "px"))
	if err != nil || !strings.HasSuffix(strings.TrimSpace(v), "px") && strings.TrimSpace(v) != "0" {
		t.Fatalf("not a px length: %q", v)
	}
	return n
}

// boxPadding expands padding shorthand to top, right, bottom, left.
func boxPadding(t *testing.T, v string) [4]int {
	t.Helper()
	f := strings.Fields(v)
	n := make([]int, len(f))
	for i := range f {
		n[i] = parsePx(t, f[i])
	}
	switch len(n) {
	case 1:
		return [4]int{n[0], n[0], n[0], n[0]}
	case 2:
		return [4]int{n[0], n[1], n[0], n[1]}
	case 3:
		return [4]int{n[0], n[1], n[2], n[1]}
	case 4:
		return [4]int{n[0], n[1], n[2], n[3]}
	}
	t.Fatalf("bad padding %q", v)
	return [4]int{}
}

// borderWidth is the width of a "border" declaration: "none" or "Npx style color".
func borderWidth(t *testing.T, v string) int {
	t.Helper()
	if v == "none" {
		return 0
	}
	return parsePx(t, strings.Fields(v)[0])
}

// inclusive is the size of sel's box including its padding and border: GTK min-width and
// min-height are the content box, so this is what the user sees.
func inclusive(t *testing.T, rules []winRule, sel string, vertical bool) int {
	t.Helper()
	min, pad := "min-width", [2]int{3, 1} // left, right
	if vertical {
		min, pad = "min-height", [2]int{0, 2} // top, bottom
	}
	size := parsePx(t, mustDecl(t, rules, sel, min))
	if v, ok := decl(rules, sel, "padding"); ok {
		p := boxPadding(t, v)
		size += p[pad[0]] + p[pad[1]]
	}
	if v, ok := decl(rules, sel, "border"); ok {
		size += 2 * borderWidth(t, v)
	}
	return size
}

// specificity is (class and pseudo-class count, element count) of a selector.
func specificity(sel string) (classes, elements int) {
	for _, comp := range strings.Fields(sel) {
		classes += strings.Count(comp, ".") + strings.Count(comp, ":")
		if comp[0] != '.' && comp[0] != ':' {
			elements++
		}
	}
	return classes, elements
}

// ---- Palette access ----

var themes = []struct {
	name  string
	light bool
}{{"dark", false}, {"light", true}}

// themeCSS is the generated stylesheet of one appearance, parsed once per call.
func themeCSS(light bool) (string, []winRule) {
	css := buildWindowCSS(light)
	return css, windowRules(css)
}

func def(t *testing.T, light bool, name string) RGB {
	t.Helper()
	c, ok := windowDefines(light)["fazai_window_"+name]
	if !ok {
		t.Fatalf("no define fazai_window_%s", name)
	}
	return c
}

// declColor resolves the @fazai_window_* color a declaration uses.
func declColor(t *testing.T, light bool, rules []winRule, sel, prop string) RGB {
	t.Helper()
	v := mustDecl(t, rules, sel, prop)
	m := refRe.FindStringSubmatch(v)
	if m == nil {
		t.Fatalf("%s on %q has no color reference: %q", prop, sel, v)
	}
	c, ok := windowDefines(light)[m[1]]
	if !ok {
		t.Fatalf("%s on %q references undefined @%s", prop, sel, m[1])
	}
	return c
}

func ratio(a, b RGB) float64 { return uitest.ContrastRatio(nrgba(a), nrgba(b)) }

func requireRatio(t *testing.T, what string, fg, bg RGB, min float64) {
	t.Helper()
	if r := ratio(fg, bg); r < min {
		t.Errorf("%s: %s on %s is %.2f:1, want >= %.1f:1", what, fg.Hex(), bg.Hex(), r, min)
	}
}

// The fills a label or a component can sit on in the window.
var surfaceNames = []string{"base", "panel", "card", "hover", "selected", "nav_selected", "button", "button_hover", "entry_fill"}

// ---- Generation: determinism, cache, scope, namespaces ----

func TestWindowCSSIsDeterministicAndCached(t *testing.T) {
	for _, th := range themes {
		if a, b := buildWindowCSS(th.light), buildWindowCSS(th.light); a != b {
			t.Errorf("%s: build is not deterministic", th.name)
		}
		if got, want := WindowCSS(th.light), buildWindowCSS(th.light); got != want {
			t.Errorf("%s: WindowCSS differs from a fresh build", th.name)
		}
	}
	if WindowCSS(false) == WindowCSS(true) {
		t.Error("dark and light stylesheets are identical")
	}
	// Warm: both appearances are cached, so a call recomputes and allocates nothing.
	for _, th := range themes {
		if n := testing.AllocsPerRun(100, func() { _ = WindowCSS(th.light) }); n != 0 {
			t.Errorf("%s: WindowCSS allocates %v per call after warm-up", th.name, n)
		}
	}
}

var windowDefineRe = regexp.MustCompile(`^@define-color (fazai_window_[a-z_]+) (#[0-9a-f]{6});$`)

// Every selector hangs under .fazai-window, every at-rule is a fazai_window_ define, and
// every referenced color is defined.
func TestWindowCSSIsScoped(t *testing.T) {
	for _, th := range themes {
		css, rules := themeCSS(th.light)
		defined := map[string]bool{}
		for _, line := range strings.Split(css, "\n") {
			line = strings.TrimSpace(line)
			if m := windowDefineRe.FindStringSubmatch(line); m != nil {
				defined[m[1]] = true
			} else if strings.HasPrefix(line, "@") {
				t.Errorf("%s: unexpected at-rule %q", th.name, line)
			}
		}
		if len(defined) == 0 {
			t.Fatalf("%s: no fazai_window_ colors defined", th.name)
		}
		if len(rules) == 0 {
			t.Fatalf("%s: no rules", th.name)
		}
		for _, r := range rules {
			for _, s := range r.sels {
				if s != "."+WindowClass && !strings.HasPrefix(s, "."+WindowClass+" ") && !strings.HasPrefix(s, "."+WindowClass+".") && !strings.HasPrefix(s, "."+WindowClass+":") {
					t.Errorf("%s: unscoped selector %q", th.name, s)
				}
			}
		}
		for _, m := range refRe.FindAllStringSubmatch(css, -1) {
			if !strings.HasPrefix(m[1], "fazai_window_") {
				t.Errorf("%s: reference outside the window namespace: @%s", th.name, m[1])
			} else if !defined[m[1]] {
				t.Errorf("%s: undefined color referenced: @%s", th.name, m[1])
			}
		}
		if strings.Contains(css, "@media") || strings.Contains(css, "@import") {
			t.Errorf("%s: window stylesheet must not branch or import", th.name)
		}
	}
}

func TestWindowCSSHasNoLeftoverPlaceholders(t *testing.T) {
	for _, th := range themes {
		if m := regexp.MustCompile(`@fz_[a-z0-9_]+`).FindString(buildWindowCSS(th.light)); m != "" {
			t.Errorf("%s: unsubstituted placeholder: %s", th.name, m)
		}
	}
}

// Named colors are display-global in GTK: the two providers must not share a name or a
// scope, whichever appearance is loaded.
func TestWindowAndHUDNamespacesAreDisjoint(t *testing.T) {
	hud := HUDCSS()
	if strings.Contains(hud, "fazai_window") || strings.Contains(hud, "."+WindowClass) {
		t.Error("HUD stylesheet reaches into the window namespace")
	}
	for _, th := range themes {
		css := buildWindowCSS(th.light)
		if strings.Contains(css, ".fazai-hud") {
			t.Errorf("%s: window stylesheet reaches into the HUD scope", th.name)
		}
		for name := range hudDefines() {
			if _, clash := windowDefines(th.light)[name]; clash {
				t.Errorf("%s: define %s exists in both stylesheets", th.name, name)
			}
		}
	}
}

// Nothing here comes from model text or markup, and nothing animates or shouts.
func TestWindowCSSStaticRules(t *testing.T) {
	for _, th := range themes {
		css, rules := themeCSS(th.light)
		for _, bad := range []string{"!", "@keyframes", "animation", "<", ">", "url("} {
			if strings.Contains(commentRe.ReplaceAllString(css, ""), bad) {
				t.Errorf("%s: stylesheet contains %q", th.name, bad)
			}
		}
		for _, r := range rules {
			if v, ok := r.decls["transition"]; ok && v != "none" {
				t.Errorf("%s: %v has transition %q: hover must be instant", th.name, r.sels, v)
			}
		}
	}
}

// The defines carry the palette values, not copies.
func TestWindowDefinesMatchPalette(t *testing.T) {
	for _, th := range themes {
		p := Dark
		if th.light {
			p = Light
		}
		css := buildWindowCSS(th.light)
		for name, want := range map[string]RGB{
			"base": p.Base, "panel": p.Panel, "hover": p.Hover, "selected": p.Selected,
			"button": p.Button, "hairline": p.Hairline, "text": p.Text, "muted": p.Muted,
			"nav_selected": p.Hover, "primary_fill": p.Text, "primary_text": p.Base,
			"focus": HUDFocus,
		} {
			if !strings.Contains(css, "@define-color fazai_window_"+name+" "+want.Hex()+";") {
				t.Errorf("%s: fazai_window_%s does not carry %s", th.name, name, want.Hex())
			}
		}
	}
}

// Every class the stylesheet styles is a named constant, and every constant is styled.
func TestWindowClassNamesMatchStylesheet(t *testing.T) {
	consts := []string{
		ClassSidebar, ClassNav, ClassPanel, ClassHeader, ClassHeadline, ClassDisplay, ClassBody,
		ClassTitle, ClassStrong, ClassRowTitle, ClassDescription, ClassMeta, ClassMono, ClassMuted,
		ClassTabular, ClassCard, ClassRow, ClassSelected, ClassPrimary, ClassSegment, ClassFocus,
		ClassHairline, ClassSelectable,
	}
	classRe := regexp.MustCompile(`\.(fz-[a-z-]+)`)
	used := map[string]bool{}
	for _, r := range windowRules(buildWindowCSS(false)) {
		for _, s := range r.sels {
			for _, m := range classRe.FindAllStringSubmatch(s, -1) {
				used[m[1]] = true
			}
		}
	}
	for c := range used {
		if !slices.Contains(consts, c) {
			t.Errorf("stylesheet styles .%s, which has no Class constant", c)
		}
	}
	for _, c := range consts {
		if !used[c] {
			t.Errorf("Class constant %q is never styled", c)
		}
	}
	if WindowClass != "fazai-window" {
		t.Errorf("WindowClass = %q", WindowClass)
	}
}

// ---- Metrics: who owns which box, inclusive of padding and border ----

func TestWindowInclusiveMetrics(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		w := func(sel string) int { return inclusive(t, rules, ".fazai-window "+sel, false) }
		h := func(sel string) int { return inclusive(t, rules, ".fazai-window "+sel, true) }
		for _, c := range []struct {
			what      string
			got, want int
		}{
			{"sidebar width", w(".fz-sidebar"), 200},
			{"nav item height", h(".fz-nav"), 32},
			{"header height", h(".fz-header"), 56},
			{"plain row height", h(".fz-row"), 44},
			{"button height", h("button"), 28},
			{"entry height", h("entry"), 28},
		} {
			if c.got != c.want {
				t.Errorf("%s: %s = %d, want %d", th.name, c.what, c.got, c.want)
			}
		}
	}
}

func TestWindowPaddingOwnership(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		pad := func(sel string) [4]int {
			return boxPadding(t, mustDecl(t, rules, ".fazai-window "+sel, "padding"))
		}
		// Header: no vertical padding, Gutter horizontally.
		if p := pad(".fz-header"); p != [4]int{0, 32, 0, 32} {
			t.Errorf("%s: header padding %v, want 0 32 0 32", th.name, p)
		}
		// Row: RowInset horizontally; vertical padding brings a title + description to 60.
		p := pad(".fz-row")
		if p[1] != 16 || p[3] != 16 {
			t.Errorf("%s: row horizontal inset %d/%d, want 16", th.name, p[3], p[1])
		}
		if got := p[0] + p[2] + TypeRowTitle.Line + Space2 + TypeDescription.Line; got != RowHDescribed {
			t.Errorf("%s: a described row is %d tall, want %d", th.name, got, RowHDescribed)
		}
		// Panel and card carry no padding: page code sets the margins.
		for _, sel := range []string{".fz-panel", ".fz-card"} {
			if p := pad(sel); p != [4]int{} {
				t.Errorf("%s: %s has padding %v, want none", th.name, sel, p)
			}
		}
		if got := mustDecl(t, rules, ".fazai-window .fz-sidebar", "padding"); got != "0" {
			t.Errorf("%s: sidebar padding %q, want 0", th.name, got)
		}
	}
}

func TestWindowRadiiAndSwitchGeometry(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		for sel, want := range map[string]string{
			"button": "6px", ".fz-nav": "6px", ".fz-row": "6px", "entry": "6px",
			".fz-panel": "8px", ".fz-card": "8px",
		} {
			if got := mustDecl(t, rules, ".fazai-window "+sel, "border-radius"); got != want {
				t.Errorf("%s: %s radius %s, want %s", th.name, sel, got, want)
			}
		}
		// The knob and its margins fit inside the track's height; no inflated minima.
		track := parsePx(t, mustDecl(t, rules, ".fazai-window switch", "min-height"))
		knob := parsePx(t, mustDecl(t, rules, ".fazai-window switch slider", "min-height"))
		margin := parsePx(t, mustDecl(t, rules, ".fazai-window switch slider", "margin"))
		if knob+2*margin != track {
			t.Errorf("%s: knob %d + 2*%d margin != track %d", th.name, knob, margin, track)
		}
		// Two knobs side by side plus the margins fill the width, and both ends are round.
		if w := parsePx(t, mustDecl(t, rules, ".fazai-window switch", "min-width")); w != 2*knob+2*margin {
			t.Errorf("%s: switch width %d, want 2*%d knob + 2*%d margin", th.name, w, knob, margin)
		}
		if margin != Space2 {
			t.Errorf("%s: knob margin %d, want the tight %d step", th.name, margin, Space2)
		}
		if r := parsePx(t, mustDecl(t, rules, ".fazai-window switch", "border-radius")); r != track/2 {
			t.Errorf("%s: track radius %d, want %d", th.name, r, track/2)
		}
		if r := parsePx(t, mustDecl(t, rules, ".fazai-window switch slider", "border-radius")); r != knob/2 {
			t.Errorf("%s: knob radius %d, want %d", th.name, r, knob/2)
		}
	}
}

// ---- Type ----

func TestWindowTypeRoles(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		for _, c := range []struct {
			class, size, weight, line, color string
		}{
			{"fz-headline", "22px", "600", "1.2727", "text"},
			{"fz-display", "18px", "600", "1.3333", "text"},
			{"fz-body", "14px", "400", "1.5", "text"},
			{"fz-title", "14px", "500", "1.5", "text"},
			{"fz-strong", "13px", "530", "1.5385", "text"},
			{"fz-row-title", "13px", "440", "1.5385", "text"},
			{"fz-description", "12px", "400", "1.5", "muted"},
			{"fz-meta", "11px", "440", "1.0909", "muted"},
			{"fz-mono", "12px", "400", "1.5", "text"},
		} {
			sel := ".fazai-window ." + c.class
			for prop, want := range map[string]string{"font-size": c.size, "font-weight": c.weight, "line-height": c.line} {
				if got := mustDecl(t, rules, sel, prop); got != want {
					t.Errorf("%s: %s %s = %s, want %s", th.name, c.class, prop, got, want)
				}
			}
			if got, want := declColor(t, th.light, rules, sel, "color"), def(t, th.light, c.color); got != want {
				t.Errorf("%s: %s color %s, want %s", th.name, c.class, got.Hex(), want.Hex())
			}
		}
		if got := mustDecl(t, rules, ".fazai-window .fz-headline", "letter-spacing"); got != "-0.3px" {
			t.Errorf("%s: headline tracking %s, want -0.3px", th.name, got)
		}
		if got := mustDecl(t, rules, ".fazai-window .fz-mono", "font-family"); got != "monospace" {
			t.Errorf("%s: mono family %q", th.name, got)
		}
		if got, want := declColor(t, th.light, rules, ".fazai-window .fz-muted", "color"), def(t, th.light, "muted"); got != want {
			t.Errorf("%s: .fz-muted is %s, want the muted token", th.name, got.Hex())
		}
	}
}

// ---- States: hover, press, selected, focus ----

func TestWindowInteractionFills(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		fill := func(sel string) RGB { return declColor(t, th.light, rules, ".fazai-window "+sel, "background-color") }
		for _, c := range []struct{ sel, token string }{
			{".fz-nav:hover", "nav_selected"},
			{".fz-nav:active", "nav_selected"},
			{".fz-nav.fz-selected", "nav_selected"},
			{"button.fz-row:hover", "hover"},
			{".fz-row.fz-focus:hover", "hover"},
			{"button.fz-row:active", "selected"},
			{".fz-row.fz-focus:active", "selected"},
			{".fz-row.fz-selected", "selected"},
			{".fz-row.fz-selected:hover", "selected"},
			{".fz-selected", "selected"},
			{"button", "button"},
			{"button:hover", "button_hover"},
			{"button:active", "button_hover"},
			{"button.fz-primary", "primary_fill"},
			{"button.fz-primary:hover", "primary_hover"},
			{"button.fz-primary:active", "primary_hover"},
			{"entry", "entry_fill"},
			{".fz-card", "card"},
			{".fz-panel", "panel"},
			{".fz-sidebar", "base"},
			{"switch", "switch_off"},
			{"switch:hover", "switch_off_hover"},
			{"switch:checked", "switch_on"},
			{"switch:checked:hover", "switch_on_hover"},
			{"switch slider", "knob"},
		} {
			if got, want := fill(c.sel), def(t, th.light, c.token); got != want {
				t.Errorf("%s: %s fill %s, want %s (%s)", th.name, c.sel, got.Hex(), want.Hex(), c.token)
			}
		}
		// Selection lands on press: the pressed fill is the selected fill.
		for _, sel := range []string{"button.fz-row:active", ".fz-row.fz-focus:active"} {
			if fill(sel) != fill(".fz-row.fz-selected") {
				t.Errorf("%s: %s does not paint as selected", th.name, sel)
			}
		}
		if fill(".fz-nav:active") != fill(".fz-nav.fz-selected") {
			t.Errorf("%s: a pressed nav item does not paint as current", th.name)
		}
		// The current nav item is told apart from a hovered one by weight.
		if got := mustDecl(t, rules, ".fazai-window .fz-nav.fz-selected", "font-weight"); got != "530" {
			t.Errorf("%s: current nav weight %s, want 530", th.name, got)
		}
		if got := mustDecl(t, rules, ".fazai-window .fz-nav", "font-weight"); got == "530" {
			t.Errorf("%s: a plain nav item must not look current", th.name)
		}
		// A plain row is static: no hover or press wash unless it is a button or focusable.
		for _, sel := range []string{".fz-row:hover", ".fz-row:active"} {
			if _, ok := decl(rules, ".fazai-window "+sel, "background-color"); ok {
				t.Errorf("%s: %s washes a row that may not be interactive", th.name, sel)
			}
		}
		// Hover must visibly change the fill of what it hovers.
		if fill("button") == fill("button:hover") {
			t.Errorf("%s: button hover does not change the fill", th.name)
		}
		if fill("switch") == fill("switch:hover") || fill("switch:checked") == fill("switch:checked:hover") {
			t.Errorf("%s: switch hover does not change the track", th.name)
		}
		if fill(".fz-sidebar") == fill(".fz-nav:hover") {
			t.Errorf("%s: nav hover is invisible on the sidebar", th.name)
		}
	}
}

// Instant hover: no gradient from the theme, no fade, on every interactive control.
func TestWindowInteractiveControlsResetTheme(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		for _, sel := range []string{"button", ".fz-nav", ".fz-row", "entry", "switch", "switch slider"} {
			full := ".fazai-window " + sel
			if got := mustDecl(t, rules, full, "transition"); got != "none" {
				t.Errorf("%s: %s transition %q, want none", th.name, sel, got)
			}
			if got := mustDecl(t, rules, full, "background-image"); got != "none" {
				t.Errorf("%s: %s background-image %q, want none", th.name, sel, got)
			}
		}
	}
}

// The interaction rules must outrank the generic button rules, or a nav item that is a
// button would take the secondary-button hover fill.
func TestWindowInteractionSpecificity(t *testing.T) {
	_, rules := themeCSS(false)
	// The selectors compared below are the ones the stylesheet really carries.
	for _, sel := range []string{
		".fazai-window button:hover", ".fazai-window .fz-selected",
		".fazai-window .fz-nav:hover", ".fazai-window .fz-nav:active", ".fazai-window .fz-nav.fz-selected",
		".fazai-window button.fz-row:hover", ".fazai-window button.fz-row:active",
		".fazai-window .fz-row.fz-focus:hover", ".fazai-window .fz-row.fz-focus:active",
		".fazai-window .fz-row.fz-selected", ".fazai-window .fz-row.fz-selected:hover",
		".fazai-window button.fz-primary:hover",
	} {
		if _, ok := decl(rules, sel, "background-color"); !ok {
			t.Errorf("no background-color rule for %q", sel)
		}
	}
	gc, ge := specificity(".fazai-window button:hover")
	for _, sel := range []string{
		".fazai-window .fz-nav:hover", ".fazai-window .fz-nav:active", ".fazai-window .fz-nav.fz-selected",
		".fazai-window button.fz-row:hover", ".fazai-window button.fz-row:active",
		".fazai-window .fz-row.fz-focus:hover", ".fazai-window .fz-row.fz-focus:active",
		".fazai-window .fz-row.fz-selected", ".fazai-window .fz-row.fz-selected:hover",
	} {
		c, e := specificity(sel)
		if c < gc || c == gc && e <= ge {
			t.Errorf("%s (%d,%d) does not outrank .fazai-window button:hover (%d,%d)", sel, c, e, gc, ge)
		}
	}
	pc, pe := specificity(".fazai-window button.fz-primary:hover")
	if pc <= gc || pe < ge {
		t.Error("the primary hover rule does not outrank the generic button hover")
	}
	// The generic selected fill must lose to the specific nav and row selected rules.
	sc, _ := specificity(".fazai-window .fz-selected")
	nc, _ := specificity(".fazai-window .fz-nav.fz-selected")
	if nc <= sc {
		t.Error("nav current fill does not outrank the generic selected fill")
	}
}

// A window token the stylesheet never uses is dead weight; one it uses but the table lacks
// is caught by the leftover-placeholder test.
func TestWindowTokensAreAllUsed(t *testing.T) {
	for tok := range windowTokens() {
		if !regexp.MustCompile(regexp.QuoteMeta(tok) + `\b`).MatchString(windowCSSSource) {
			t.Errorf("window token %s is not used by fazai-window.css", tok)
		}
	}
}

func TestWindowTabularNumbers(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		if got := mustDecl(t, rules, ".fazai-window ."+ClassTabular, "font-feature-settings"); got != `"tnum" 1` {
			t.Errorf("%s: tabular features %q", th.name, got)
		}
		// It adds a feature only: size, weight and color come from the type class it joins.
		for _, prop := range []string{"font-size", "font-weight", "color"} {
			if _, ok := decl(rules, ".fazai-window ."+ClassTabular, prop); ok {
				t.Errorf("%s: .fz-tabular sets %s and would override the type class", th.name, prop)
			}
		}
	}
}

// The ring is inset, so on a primary button it is drawn over the primary fill: that pair,
// and the ring against the surround at the button's rounded corners, must both hold 3:1.
// The primary button must not override the shared inset placement.
func TestWindowPrimaryFocusPlacement(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		ring := ".fazai-window button:focus-visible"
		if got := mustDecl(t, rules, ring, "outline-offset"); got != "-2px" {
			t.Errorf("%s: button ring offset %s, want inset -2px", th.name, got)
		}
		for _, sel := range []string{
			".fazai-window button.fz-primary:focus-visible",
			".fazai-window button.fz-primary:focus",
		} {
			for _, prop := range []string{"outline", "outline-offset", "box-shadow"} {
				if _, ok := decl(rules, sel, prop); ok {
					t.Errorf("%s: %s overrides %s; the primary shares the inset ring", th.name, sel, prop)
				}
			}
		}
		focus := def(t, th.light, "focus")
		for _, fill := range []string{"primary_fill", "primary_hover"} {
			requireRatio(t, th.name+" ring over "+fill, focus, def(t, th.light, fill), uitest.MinComponentContrast)
		}
		for _, s := range []string{"base", "panel", "card", "hover", "selected"} {
			requireRatio(t, th.name+" ring beside "+s, focus, def(t, th.light, s), uitest.MinComponentContrast)
		}
	}
}

func TestWindowFocusRings(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		focus := def(t, th.light, "focus")
		for _, c := range []struct{ sel, offset string }{
			{".fazai-window button:focus-visible", "-2px"},
			{".fazai-window .fz-nav:focus-visible", "-2px"},
			{".fazai-window .fz-focus:focus-visible", "-2px"},
			{".fazai-window entry:focus-within", "-2px"},
			{".fazai-window switch:focus-visible", "2px"},
			// Selectable labels that take focus (Setup's commands and fixes): inset, inside
			// their padding.
			{".fazai-window label.fz-selectable:focus-visible", "-2px"},
		} {
			if got := mustDecl(t, rules, c.sel, "outline"); got != "2px solid @fazai_window_focus" {
				t.Errorf("%s: %s outline %q, want a 2px solid focus ring", th.name, c.sel, got)
			}
			if got := mustDecl(t, rules, c.sel, "outline-offset"); got != c.offset {
				t.Errorf("%s: %s outline-offset %s, want %s", th.name, c.sel, got, c.offset)
			}
			if got := declColor(t, th.light, rules, c.sel, "outline"); got != focus {
				t.Errorf("%s: %s ring is %s, want the focus token", th.name, c.sel, got.Hex())
			}
		}
		// The selectable label's padding holds the 2px ring and a 2px gap on every side, so
		// the ring never reaches the text or its selection.
		if p := boxPadding(t, mustDecl(t, rules, ".fazai-window label.fz-selectable", "padding")); p != [4]int{SelectablePad, SelectablePad, SelectablePad, SelectablePad} {
			t.Errorf("%s: selectable label padding %v, want %d on every side", th.name, p, SelectablePad)
		}
		if SelectablePad < 2+2 {
			t.Errorf("SelectablePad %d leaves no gap between a 2px inset ring and the text", SelectablePad)
		}
		// No ring on every label: only selectable text that takes focus shows one.
		if _, ok := decl(rules, ".fazai-window label:focus-visible", "outline"); ok {
			t.Errorf("%s: a ring on every focused label; scope it to .fz-selectable", th.name)
		}
		if got := mustDecl(t, rules, ".fazai-window entry:focus-within", "border-color"); got != "@fazai_window_focus" {
			t.Errorf("%s: focused entry border %q", th.name, got)
		}
		// A GTK4 entry is never :focus itself; no rule may key on it.
		if regexp.MustCompile(`entry[.\w-]*:focus\b[^-]`).MatchString(buildWindowCSS(th.light)) {
			t.Errorf("%s: a rule keys on entry:focus, which never matches", th.name)
		}
		// Only keyboard focus draws a ring on buttons: no bare :focus rule.
		for _, r := range rules {
			for _, s := range r.sels {
				if strings.HasSuffix(s, ":focus") {
					t.Errorf("%s: %q rings on pointer focus; use :focus-visible", th.name, s)
				}
			}
		}
	}
}

// ---- Contrast, from the generated palettes ----

func TestWindowTextContrast(t *testing.T) {
	for _, th := range themes {
		text := def(t, th.light, "text")
		for _, s := range surfaceNames {
			requireRatio(t, th.name+" text on "+s, text, def(t, th.light, s), uitest.MinTextContrast)
		}
		// Muted words stay on the plain fills; on a hovered, pressed or selected fill they
		// switch to the text color (next test), so those fills need only the text pairing.
		muted := def(t, th.light, "muted")
		for _, s := range []string{"base", "panel", "card", "entry_fill", "button"} {
			requireRatio(t, th.name+" muted on "+s, muted, def(t, th.light, s), uitest.MinTextContrast)
		}
		for _, p := range []string{"primary_fill", "primary_hover"} {
			requireRatio(t, th.name+" primary text on "+p, def(t, th.light, "primary_text"), def(t, th.light, p), uitest.MinTextContrast)
		}
		// Placeholder text is muted on the entry fill.
		requireRatio(t, th.name+" placeholder", muted, def(t, th.light, "entry_fill"), uitest.MinTextContrast)
	}
}

// Every filled state that can hold a muted label must recolor it to the text color.
func TestWindowMutedFallsBackOnFilledStates(t *testing.T) {
	contexts := []string{
		".fz-row.fz-focus:hover", ".fz-row.fz-focus:active", ".fz-nav:hover", ".fz-nav:active",
		"button:hover", "button:active", ".fz-selected",
	}
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		for _, ctx := range contexts {
			for _, cls := range []string{".fz-muted", ".fz-description", ".fz-meta"} {
				sel := ".fazai-window " + ctx + " " + cls
				if got, want := declColor(t, th.light, rules, sel, "color"), def(t, th.light, "text"); got != want {
					t.Errorf("%s: %q is %s, want the text color", th.name, sel, got.Hex())
				}
			}
		}
	}
	// The reason it exists: the light muted gray misses 4.5:1 on its hovered and selected fills.
	hover, selected := Light.Hover, Light.Selected
	if ratio(Light.Muted, hover) >= uitest.MinTextContrast && ratio(Light.Muted, selected) >= uitest.MinTextContrast {
		t.Log("light muted now passes on hover and selected fills; the fallback may be removable")
	}
}

func TestWindowComponentContrast(t *testing.T) {
	surrounds := []string{"base", "panel", "card", "hover", "selected", "nav_selected", "button", "button_hover", "entry_fill"}
	for _, th := range themes {
		c := func(name string) RGB { return def(t, th.light, name) }
		min := uitest.MinComponentContrast

		// Focus ring against every surface it touches, including the primary fills.
		for _, s := range append(slices.Clone(surrounds), "primary_fill", "primary_hover") {
			requireRatio(t, th.name+" focus ring on "+s, c("focus"), c(s), min)
		}
		// The entry edge against the surfaces around and inside it.
		for _, s := range []string{"base", "panel", "card", "hover", "selected", "entry_fill"} {
			requireRatio(t, th.name+" entry border on "+s, c("entry_border"), c(s), min)
		}
		// Switch: each track state against every surround, and the knob against each track.
		for _, track := range []string{"switch_off", "switch_off_hover", "switch_on", "switch_on_hover"} {
			for _, s := range []string{"base", "panel", "card", "hover", "selected"} {
				requireRatio(t, th.name+" "+track+" track on "+s, c(track), c(s), min)
			}
			requireRatio(t, th.name+" knob on "+track, c("knob"), c(track), min)
		}
		// The two states differ from each other, so the track alone tells on from off.
		if c("switch_off") == c("switch_on") || c("switch_off_hover") == c("switch_on_hover") {
			t.Errorf("%s: on and off tracks are the same color", th.name)
		}
	}
}

// The hairline is decoration: nothing meaningful may rest on it. It is not asked for
// contrast, but text color must never be derived from it.
func TestWindowHairlineIsDecorative(t *testing.T) {
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		hair := def(t, th.light, "hairline")
		for _, r := range rules {
			for _, prop := range []string{"color", "outline", "caret-color"} {
				if v, ok := r.decls[prop]; ok && strings.Contains(v, "fazai_window_hairline") {
					t.Errorf("%s: %v uses the hairline for %s", th.name, r.sels, prop)
				}
			}
		}
		if got := declColor(t, th.light, rules, ".fazai-window entry", "border"); got == hair {
			t.Errorf("%s: the entry edge is the hairline", th.name)
		}
	}
}

func TestWindowMixIsBounded(t *testing.T) {
	a, b := RGB{0, 0, 0}, RGB{255, 255, 255}
	for _, c := range []struct {
		t    float64
		want RGB
	}{{0, a}, {1, b}, {0.5, RGB{128, 128, 128}}} {
		if got := mix(a, b, c.t); got != c.want {
			t.Errorf("mix(%v) = %v, want %v", c.t, got, c.want)
		}
	}
}

// The window controls live in the sidebar's brand row, not a titlebar: three of them, their
// gaps and the row's insets must leave the name room within SidebarW, and each stays a
// usable square with the icon at its own size and without the theme's backing circle.
func TestWindowControlsFitTheSidebar(t *testing.T) {
	const (
		sel = ".fazai-window windowcontrols button"
		// The brand row (internal/ui/window): inset to the nav icons' column at the start,
		// Space8 at the end and Space8 between the name and each group of controls.
		rowInsets = Space8 + Space12 + Space8 + 2*Space8
		// Room for the five-letter name at the title size without ellipsizing.
		nameRoom = Space48
	)
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		w, h := inclusive(t, rules, sel, false), inclusive(t, rules, sel, true)
		if w != TitleButton || h != TitleButton {
			t.Errorf("%s: a window control is %dx%d, want %dx%d", th.name, w, h, TitleButton, TitleButton)
		}
		if got := parsePx(t, mustDecl(t, rules, sel+" image", "-gtk-icon-size")); got != IconSize {
			t.Errorf("%s: window control icon is %d, want %d", th.name, got, IconSize)
		}
		if got := parsePx(t, mustDecl(t, rules, sel, "min-width")); got < IconSize {
			t.Errorf("%s: window control content %d is narrower than its %d icon", th.name, got, IconSize)
		}
		gap := parsePx(t, mustDecl(t, rules, ".fazai-window windowcontrols", "border-spacing"))
		if room := SidebarW - rowInsets - (3*w + 2*gap); room < nameRoom {
			t.Errorf("%s: three controls (%d each, %d apart) leave the name %d px of the %d sidebar, want >= %d",
				th.name, w, gap, room, SidebarW, nameRoom)
		}

		// Transparent at rest, the button hover fill on hover and press, nothing behind the icon.
		if got := mustDecl(t, rules, sel, "background-color"); got != "transparent" {
			t.Errorf("%s: window control rest fill %q, want transparent", th.name, got)
		}
		for _, state := range []string{":hover", ":active"} {
			if got, want := declColor(t, th.light, rules, sel+state, "background-color"), def(t, th.light, "button_hover"); got != want {
				t.Errorf("%s: window control %s fill %s, want %s", th.name, state, got.Hex(), want.Hex())
			}
		}
		for prop, want := range map[string]string{
			"padding": "0", "background-image": "none", "background-color": "transparent",
			"box-shadow": "none", "transition": "none",
		} {
			if got := mustDecl(t, rules, sel+" image", prop); got != want {
				t.Errorf("%s: window control icon %s %q, want %q", th.name, prop, got, want)
			}
		}

		// A control the compositor does not offer is disabled: muted, not faded, on both the
		// button and its icon, so the glyph keeps component contrast on the sidebar and still
		// looks unlike an enabled one.
		for _, s := range []string{sel + ":disabled", sel + ":disabled image"} {
			for prop, want := range map[string]string{"opacity": "1", "filter": "none"} {
				if got := mustDecl(t, rules, s, prop); got != want {
					t.Errorf("%s: %s %s %q, want %q", th.name, s, prop, got, want)
				}
			}
			if got, want := declColor(t, th.light, rules, s, "color"), def(t, th.light, "muted"); got != want {
				t.Errorf("%s: %s color %s, want muted %s", th.name, s, got.Hex(), want.Hex())
			}
		}
		if got := mustDecl(t, rules, sel+":disabled image", "-gtk-icon-filter"); got != "none" {
			t.Errorf("%s: disabled window control icon filter %q, want none", th.name, got)
		}
		muted, base := def(t, th.light, "muted"), def(t, th.light, "base")
		requireRatio(t, th.name+" disabled window control on the sidebar", muted, base, uitest.MinComponentContrast)
		if muted == def(t, th.light, "text") {
			t.Errorf("%s: disabled and enabled window controls look the same", th.name)
		}
	}

	// They must outrank the generic button rules they also match.
	for _, c := range []struct{ specific, generic string }{
		{sel, ".fazai-window button"},
		{sel + ":hover", ".fazai-window button:hover"},
		{sel + ":active", ".fazai-window button:active"},
		{sel + ":disabled", ".fazai-window button:disabled"},
	} {
		sc, se := specificity(c.specific)
		gc, ge := specificity(c.generic)
		if sc < gc || sc == gc && se <= ge {
			t.Errorf("%s (%d,%d) does not outrank %s (%d,%d)", c.specific, sc, se, c.generic, gc, ge)
		}
	}
}

// A segment is a button with a tighter side padding and nothing else of its own: height,
// fills, type and focus stay the button's.
func TestWindowSegmentPadding(t *testing.T) {
	const sel = ".fazai-window button." + ClassSegment
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		var own map[string]string
		for _, r := range rules {
			if slices.Contains(r.sels, sel) {
				if own != nil {
					t.Fatalf("%s: more than one rule styles %s", th.name, sel)
				}
				own = r.decls
			}
		}
		if own == nil {
			t.Fatalf("%s: no rule for %s", th.name, sel)
		}
		for _, side := range []string{"padding-left", "padding-right"} {
			if got := parsePx(t, own[side]); got != Space8 {
				t.Errorf("%s: segment %s %d, want %d", th.name, side, got, Space8)
			}
		}
		if len(own) != 2 {
			t.Errorf("%s: segment rule sets %v; want only the side padding", th.name, own)
		}
		// The vertical padding and height it keeps are the button's: 28 high.
		if p := boxPadding(t, mustDecl(t, rules, ".fazai-window button", "padding")); p[0] != 0 || p[2] != 0 {
			t.Errorf("%s: button vertical padding %v, a segment would not be 28 high", th.name, p)
		}
		if h := inclusive(t, rules, ".fazai-window button", true); h != 28 {
			t.Errorf("%s: button (and segment) height %d, want 28", th.name, h)
		}
		sc, se := specificity(sel)
		gc, ge := specificity(".fazai-window button")
		if sc < gc || sc == gc && se <= ge {
			t.Errorf("%s (%d,%d) does not outrank .fazai-window button (%d,%d)", sel, sc, se, gc, ge)
		}
	}
}

// A disabled button is faded as a whole, clearly, yet its label stays readable: composited
// over every surface a button sits on, label on fill keeps 4.5:1 in both appearances, for
// the secondary and the primary button. Window controls keep their own unfaded rule.
func TestWindowDisabledButtonsStayReadable(t *testing.T) {
	const sel = ".fazai-window button:disabled"
	if !(DisabledOpacity > 0 && DisabledOpacity <= 0.7) {
		t.Errorf("DisabledOpacity %v does not fade clearly (want > 0 and <= 0.7)", DisabledOpacity)
	}
	want := strconv.FormatFloat(DisabledOpacity, 'f', -1, 64)
	for _, th := range themes {
		_, rules := themeCSS(th.light)
		if got := mustDecl(t, rules, sel, "opacity"); got != want {
			t.Errorf("%s: disabled button opacity %q, want %q", th.name, got, want)
		}
		if got := mustDecl(t, rules, sel, "filter"); got != "none" {
			t.Errorf("%s: disabled button filter %q, want none", th.name, got)
		}
		for _, surface := range []string{"panel", "base", "card"} {
			under := def(t, th.light, surface)
			for _, b := range []struct{ name, fill, text string }{
				{"secondary", "button", "text"},
				{"primary", "primary_fill", "primary_text"},
			} {
				fill := mix(under, def(t, th.light, b.fill), DisabledOpacity)
				text := mix(under, def(t, th.light, b.text), DisabledOpacity)
				requireRatio(t, th.name+" disabled "+b.name+" button on "+surface, text, fill, uitest.MinTextContrast)
			}
		}
	}
}
