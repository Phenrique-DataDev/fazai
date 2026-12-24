package tools

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// a11ySnap is the retained metadata of the latest accessibility snapshot in the current
// conversation generation: enough to validate snapshot IDs, refs, actions, editability and
// logical bounds without re-querying AT-SPI, and to detect resets or newer snapshots.
type a11ySnap struct {
	id     string
	app    string
	window string
	pid    int
	nodes  map[int]desktop.A11yNode
	rev    uint64
	// effects is the registry's effect count when the snapshot was recorded: once any mutating
	// tool has run since, the snapshot may no longer match the screen.
	effects uint64
}

// a11yGround is a prepared accessibility action's grounding: which snapshot revision, generation
// and element ref it was prepared against.
type a11yGround struct {
	id  string
	rev uint64
	gen uint64
	ref int
}

// beginA11yCapture checks the conversation generation and assigns a capture sequence number so
// a late-returning older snapshot cannot overwrite a newer one.
func (r *Registry) beginA11yCapture(gen uint64) (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen != r.gen {
		return 0, errors.New("tools: conversation reset since this call was prepared; prepare again")
	}
	r.snapSeq++
	return r.snapSeq, nil
}

// buildA11yNodes validates a snapshot's metadata and nodes and clones slice fields so later
// caller mutations cannot corrupt cached snapshot state.
func buildA11yNodes(snap desktop.A11ySnapshot) (map[int]desktop.A11yNode, error) {
	if strings.TrimSpace(snap.ID) == "" {
		return nil, errors.New("tools: elements: snapshot has empty id")
	}
	nodes := make(map[int]desktop.A11yNode, len(snap.Nodes))
	for _, n := range snap.Nodes {
		if n.Ref < 0 {
			return nil, fmt.Errorf("tools: elements: negative element ref %d in snapshot %q", n.Ref, snap.ID)
		}
		if n.Parent < -1 {
			return nil, fmt.Errorf("tools: elements: invalid parent ref %d on element %d in snapshot %q", n.Parent, n.Ref, snap.ID)
		}
		if n.Depth < 0 {
			return nil, fmt.Errorf("tools: elements: negative depth %d on element %d in snapshot %q", n.Depth, n.Ref, snap.ID)
		}
		if _, dup := nodes[n.Ref]; dup {
			return nil, fmt.Errorf("tools: elements: duplicate element ref %d in snapshot %q", n.Ref, snap.ID)
		}
		cp := n
		cp.States = append([]string(nil), n.States...)
		cp.Actions = append([]string(nil), n.Actions...)
		nodes[n.Ref] = cp
	}
	return nodes, nil
}

// recordA11ySnap commits a validated accessibility snapshot as the final step of elements after
// the response text has been built. Canceled contexts, reset generations and any capture whose
// sequence is no longer the latest begun capture (whether a newer capture finished or is still
// in flight) are rejected without modifying the stored snapshot.
func (r *Registry) recordA11ySnap(ctx context.Context, gen, seq uint64, snap desktop.A11ySnapshot, nodes map[int]desktop.A11yNode) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if gen != r.gen {
		return errors.New("tools: conversation reset during accessibility snapshot")
	}
	if seq != r.snapSeq {
		return errors.New("tools: accessibility snapshot superseded by a newer capture")
	}
	r.snapRev++
	r.snap = &a11ySnap{
		id:      snap.ID,
		app:     snap.App,
		window:  snap.Window,
		pid:     snap.PID,
		nodes:   nodes,
		rev:     r.snapRev,
		effects: r.effects,
	}
	return nil
}

// groundA11y resolves (snapshot, ref) against the latest stored accessibility snapshot of the
// current generation.
func (r *Registry) groundA11y(tool, snapshotID string, ref int) (*a11ySnap, desktop.A11yNode, a11yGround, error) {
	if strings.TrimSpace(snapshotID) == "" {
		return nil, desktop.A11yNode{}, a11yGround{}, fmt.Errorf("tools: %s: \"snapshot\" must not be empty", tool)
	}
	r.mu.Lock()
	snap := r.snap
	gen := r.gen
	r.mu.Unlock()
	if snap == nil {
		return nil, desktop.A11yNode{}, a11yGround{}, errors.New("tools: no accessibility snapshot yet; call elements first")
	}
	if snap.id != snapshotID {
		return nil, desktop.A11yNode{}, a11yGround{}, fmt.Errorf("tools: %w (got %q, latest is %q)", desktop.ErrStaleSnapshot, snapshotID, snap.id)
	}
	node, ok := snap.nodes[ref]
	if !ok {
		return nil, desktop.A11yNode{}, a11yGround{}, fmt.Errorf("tools: no element ref %d in snapshot %q; call elements again", ref, snapshotID)
	}
	return snap, node, a11yGround{id: snap.id, rev: snap.rev, gen: gen, ref: ref}, nil
}

// verifyA11y confirms that a prepared accessibility call's generation, snapshot revision and
// element ref are still current at effect time.
func (r *Registry) verifyA11y(g a11yGround) error {
	r.mu.Lock()
	reset := g.gen != r.gen
	snap := r.snap
	r.mu.Unlock()
	if reset {
		return errors.New("tools: conversation reset since this call was prepared; prepare again")
	}
	if snap == nil || snap.rev != g.rev || snap.id != g.id {
		return fmt.Errorf("tools: %w (snapshot %q was superseded; call elements again)", desktop.ErrStaleSnapshot, g.id)
	}
	if _, ok := snap.nodes[g.ref]; !ok {
		return fmt.Errorf("tools: no element ref %d in snapshot %q; call elements again", g.ref, g.id)
	}
	return nil
}

// actA11y is the common effect path of accessibility action tools: verify the grounding before
// AND after the cancelable pre-input pulse/delay, then invoke the AT-SPI operation directly
// without touching virtual pointer/keyboard input.
func (r *Registry) actA11y(ctx context.Context, g a11yGround, target *desktop.Point, kind core.PulseKind, do func(ctx context.Context) error) error {
	if r.deps.A11y == nil {
		return errors.New("tools: accessibility is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.verifyA11y(g); err != nil {
		return err
	}
	if err := r.beforeInput(ctx, target, kind); err != nil {
		return err
	}
	if err := r.verifyA11y(g); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return do(ctx)
}

// elementHintAt returns a suggestion for the result of a left click at p, computed just before
// the click is sent: when p lies inside an actionable element of the latest accessibility
// snapshot, the model can use click_element next time, which acts on the element itself and is
// steadier than a pixel. The hint is advisory, so it is dropped whenever the snapshot may not
// describe what is under p:
//   - no snapshot is held (none taken, or a Reset dropped it);
//   - any mutating tool ran since the snapshot was recorded (the screen may have changed);
//   - the focused window is not the snapshot's process, or does not contain p (the snapshot can
//     name another app via elements pid, and its bounds ignore windows stacked above it).
//
// Bounds and p share one space on both backends: desktop logical on Linux (AT-SPI window extents
// plus the compositor's window origin), physical screen pixels on Windows (UIA under per-monitor
// DPI awareness, the win32 desktop layout). When elements overlap, the smallest covering one wins,
// since that is the innermost control. Role and name come from the screen and are untrusted: they
// are cut to one short line and Go-quoted so they cannot read as part of the hint.
func (r *Registry) elementHintAt(ctx context.Context, p desktop.Point) string {
	r.mu.Lock()
	snap, effects := r.snap, r.effects
	r.mu.Unlock()
	if snap == nil || snap.effects != effects || snap.pid <= 0 || r.deps.Windows == nil {
		return ""
	}
	var best desktop.A11yNode
	var bestArea float64
	found := false
	for _, n := range snap.nodes { // nodes are never mutated after recordA11ySnap
		if len(n.Actions) == 0 || !validBounds(n.Bounds) || !n.Bounds.Contains(p) {
			continue
		}
		if area := n.Bounds.W * n.Bounds.H; !found || area < bestArea || (area == bestArea && n.Ref > best.Ref) {
			best, bestArea, found = n, area, true
		}
	}
	if !found {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, hintFocusTimeout)
	defer cancel()
	w, ok, err := r.deps.Windows.Focused(ctx)
	if err != nil || !ok || w.PID != snap.pid || (!w.Bounds.Empty() && !w.Bounds.Contains(p)) {
		return ""
	}
	desc := "role " + hintQuote(best.Role, 32)
	if best.Name != "" {
		desc += ", name " + hintQuote(best.Name, 48)
	}
	return fmt.Sprintf(" Before this click, that point was inside ref %d (%s) of elements snapshot %q; "+
		"next time use click_element with that snapshot and ref instead of a coordinate. "+
		"This click was already sent: do not repeat it.", best.Ref, desc, snap.id)
}

// hintFocusTimeout bounds the focused-window lookup of the click hint, which delays the click.
const hintFocusTimeout = 500 * time.Millisecond

// hintQuote renders untrusted screen text on one line, cut to max runes and Go-quoted, so quotes,
// line breaks and control characters in it cannot end the quote or start a new line.
func hintQuote(s string, max int) string {
	r := []rune(oneLine(s))
	if len(r) > max {
		r = append(r[:max-1], '…')
	}
	return strconv.Quote(string(r))
}

func elementsDef() *toolDef {
	return &toolDef{
		name: "elements",
		desc: "Inspect the accessibility tree of an application window (buttons, text fields, links, " +
			"etc.). Returns a snapshot id and numbered element refs with roles, names, values, " +
			"states, actions, hierarchy and desktop logical bounds (not screenshot image pixels). " +
			"Use the snapshot id and ref with click_element or set_text.",
		args: []argSpec{
			{name: "pid", typ: "integer", nonNegative: true, desc: "Application process id; omit or 0 for the focused window's application"},
			{name: "max_nodes", typ: "integer", nonNegative: true, desc: "Maximum number of elements to return; omit or 0 for the default"},
			{name: "filter", typ: "string", desc: "Optional case-insensitive substring filter on element name, role or value"},
		},
		prepare: prepareElements,
	}
}

func prepareElements(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
	if r.deps.A11y == nil {
		return Prepared{}, errors.New("tools: accessibility is unavailable")
	}
	q := desktop.A11yQuery{
		PID:      argInt(args, "pid"),
		MaxNodes: argInt(args, "max_nodes"),
		Filter:   argStr(args, "filter"),
	}
	title := "Inspecting UI elements"
	if q.Filter != "" {
		title = "Inspecting UI elements matching " + quoted(q.Filter, 32)
	}
	gen := r.generation()
	return Prepared{
		Step: core.Step{Tool: "elements", Title: title},
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			if r.deps.A11y == nil {
				return mcp.CallResult{}, errors.New("tools: accessibility is unavailable")
			}
			if err := ctx.Err(); err != nil {
				return mcp.CallResult{}, err
			}
			seq, err := r.beginA11yCapture(gen)
			if err != nil {
				return mcp.CallResult{}, err
			}
			snap, err := r.deps.A11y.Snapshot(ctx, q)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: elements: %w", err)
			}
			nodes, err := buildA11yNodes(snap)
			if err != nil {
				return mcp.CallResult{}, err
			}
			// Build the response before the final ctx/gen/seq commit, mirroring screenshot.
			text := formatA11ySnapshot(snap)
			if err := r.recordA11ySnap(ctx, gen, seq, snap, nodes); err != nil {
				return mcp.CallResult{}, err
			}
			return textResult(text), nil
		},
	}, nil
}

func truncatedNote(snap desktop.A11ySnapshot) string {
	if !snap.Truncated {
		return ""
	}
	return "The list may be incomplete: narrow it with filter, or ask for more with max_nodes (at most 1000).\n"
}

func formatA11ySnapshot(snap desktop.A11ySnapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Snapshot: %s\n", snap.ID)
	if snap.App != "" {
		fmt.Fprintf(&b, "App: %s\n", snap.App)
	}
	if snap.Window != "" {
		fmt.Fprintf(&b, "Window: %q\n", snap.Window)
	}
	if snap.PID > 0 {
		fmt.Fprintf(&b, "PID: %d\n", snap.PID)
	}
	if len(snap.Nodes) == 0 {
		b.WriteString("Elements: none.\n" + truncatedNote(snap))
		return b.String()
	}
	b.WriteString("Elements (bounds are desktop logical coordinates, not screenshot image pixels):\n")
	for _, n := range snap.Nodes {
		fmt.Fprintf(&b, "- ref=%d parent=%d depth=%d role=%q", n.Ref, n.Parent, n.Depth, n.Role)
		if n.Name != "" {
			fmt.Fprintf(&b, " name=%q", n.Name)
		}
		if n.Value != "" {
			fmt.Fprintf(&b, " value=%q", n.Value)
		}
		if len(n.States) > 0 {
			fmt.Fprintf(&b, " states=[%s]", strings.Join(n.States, ", "))
		}
		if len(n.Actions) > 0 {
			fmt.Fprintf(&b, " actions=[%s]", strings.Join(n.Actions, ", "))
		}
		if validBounds(n.Bounds) {
			fmt.Fprintf(&b, " bounds=(%g,%g %gx%g)", n.Bounds.X, n.Bounds.Y, n.Bounds.W, n.Bounds.H)
		}
		b.WriteByte('\n')
	}
	b.WriteString(truncatedNote(snap))
	fmt.Fprintf(&b, "Use snapshot %q and an element ref with click_element or set_text. Do not pass logical bounds as screenshot pixels to pointer tools.\n", snap.ID)
	return b.String()
}

func clickElementDef() *toolDef {
	return &toolDef{
		name: "click_element",
		desc: "Perform an accessibility action on an element from the latest elements snapshot " +
			"(uses snapshot id and ref, not screenshot pixels). If action is omitted, picks the " +
			"element's default action only when one of click/press/activate/jump/toggle is " +
			"available; otherwise specify action explicitly.",
		args: append([]argSpec{
			{name: "snapshot", typ: "string", required: true, desc: "Snapshot id from the latest elements call"},
			{name: "ref", typ: "integer", required: true, nonNegative: true, desc: "Element ref from that snapshot"},
			{name: "action", typ: "string", desc: "Action name from the element's actions list; omit only for click/press/activate/jump/toggle"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			if r.deps.A11y == nil {
				return Prepared{}, errors.New("tools: accessibility is unavailable")
			}
			snap, node, g, err := r.groundA11y("click_element", argStr(args, "snapshot"), argInt(args, "ref"))
			if err != nil {
				return Prepared{}, err
			}
			if hasState(node.States, "disabled") {
				return Prepared{}, fmt.Errorf("tools: click_element: ref %d (%s) is disabled", node.Ref, nodeSummary(node))
			}
			action, err := resolveA11yAction(node, args)
			if err != nil {
				return Prepared{}, err
			}
			target := r.resolveNodeTarget(ctx, node)
			display := elementDisplay(node, argStr(args, "label"))
			actual := fmt.Sprintf("action %q on %s", action, elementDesc(snap, node))
			if target != nil {
				actual += fmt.Sprintf(" at logical (%g, %g)", target.X, target.Y)
			}
			step := core.Step{
				Tool:   "click_element",
				Title:  actionTitle(action, display),
				Detail: stepDetail(actual, args),
				Target: copyPoint(target),
			}
			return Prepared{Step: step, Trace: "click_element " + traceName(action) + " on " + traceElement(snap, node), Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.actA11y(ctx, g, target, core.PulseClick, func(ctx context.Context) error {
					if err := r.deps.A11y.Do(ctx, g.id, g.ref, action); err != nil {
						return fmt.Errorf("tools: click_element: %w", err)
					}
					return nil
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Performed %q on ref %d (%s).", action, node.Ref, nodeSummary(node))), nil
			}}, nil
		},
	}
}

func setTextDef() *toolDef {
	return &toolDef{
		name: "set_text",
		desc: "Replace the text of an editable element from the latest elements snapshot " +
			"(uses snapshot id and ref, not screenshot pixels).",
		args: append([]argSpec{
			{name: "snapshot", typ: "string", required: true, desc: "Snapshot id from the latest elements call"},
			{name: "ref", typ: "integer", required: true, nonNegative: true, desc: "Editable element ref from that snapshot"},
			{name: "text", typ: "string", required: true, desc: "Exact replacement text to set on the element"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			if r.deps.A11y == nil {
				return Prepared{}, errors.New("tools: accessibility is unavailable")
			}
			snap, node, g, err := r.groundA11y("set_text", argStr(args, "snapshot"), argInt(args, "ref"))
			if err != nil {
				return Prepared{}, err
			}
			if hasState(node.States, "disabled") {
				return Prepared{}, fmt.Errorf("tools: set_text: ref %d (%s) is disabled", node.Ref, nodeSummary(node))
			}
			if !hasState(node.States, "editable") {
				return Prepared{}, fmt.Errorf("tools: set_text: ref %d (%s) is not editable", node.Ref, nodeSummary(node))
			}
			// Some toolkits mark a locked field editable and read-only at once: refuse it before
			// any pulse or approval, as the backend would only fail after both.
			if hasState(node.States, "read-only") {
				return Prepared{}, fmt.Errorf("tools: set_text: ref %d (%s) is read-only", node.Ref, nodeSummary(node))
			}
			text := argStr(args, "text")
			if err := checkSetText(text); err != nil {
				return Prepared{}, err
			}
			target := r.resolveNodeTarget(ctx, node)
			display := elementDisplay(node, argStr(args, "label"))
			actual := fmt.Sprintf("set text %q on %s", text, elementDesc(snap, node))
			if target != nil {
				actual += fmt.Sprintf(" at logical (%g, %g)", target.X, target.Y)
			}
			step := core.Step{
				Tool:   "set_text",
				Title:  "Setting text in " + quoted(display, 40),
				Detail: stepDetail(actual, args),
				Target: copyPoint(target),
			}
			return Prepared{Step: step, Trace: "set_text on " + traceElement(snap, node) + " (the text isn't kept)", Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.actA11y(ctx, g, target, core.PulseType, func(ctx context.Context) error {
					if err := r.deps.A11y.SetText(ctx, g.id, g.ref, text); err != nil {
						return fmt.Errorf("tools: set_text: %w", err)
					}
					return nil
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Set text (%d characters) on ref %d (%s).", len([]rune(text)), node.Ref, nodeSummary(node))), nil
			}}, nil
		},
	}
}

// maxSetTextLen is the most text both accessibility backends accept for one element.
const maxSetTextLen = 64 << 10

// checkSetText refuses text no backend would set, before the user is asked to approve it.
func checkSetText(text string) error {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("tools: set_text: \"text\" must be valid UTF-8 without NUL characters")
	}
	if len(text) > maxSetTextLen {
		return fmt.Errorf("tools: set_text: \"text\" is %d bytes; the limit is %d", len(text), maxSetTextLen)
	}
	return nil
}

var defaultA11yActions = []string{"click", "press", "activate", "jump", "toggle"}

func resolveA11yAction(node desktop.A11yNode, args map[string]any) (string, error) {
	avail := make([]string, 0, len(node.Actions))
	for _, a := range node.Actions {
		if a != "" {
			avail = append(avail, a)
		}
	}
	if raw, ok := args["action"]; ok {
		act, _ := raw.(string)
		if strings.TrimSpace(act) == "" {
			return "", errors.New("tools: click_element: \"action\" must not be empty")
		}
		for _, a := range avail {
			if a == act {
				return act, nil
			}
		}
		if act == "focus" && hasState(node.States, "focusable") {
			return act, nil
		}
		if len(avail) == 0 {
			return "", fmt.Errorf("tools: click_element: ref %d has no available actions", node.Ref)
		}
		return "", fmt.Errorf("tools: click_element: action %q is not available on ref %d (available: %s)",
			act, node.Ref, strings.Join(avail, ", "))
	}
	if len(avail) == 0 {
		return "", fmt.Errorf("tools: click_element: ref %d has no available actions", node.Ref)
	}
	for _, pref := range defaultA11yActions {
		for _, a := range avail {
			if a == pref {
				return a, nil
			}
		}
	}
	return "", fmt.Errorf("tools: click_element: ref %d has no default action (available: %s); specify \"action\" explicitly",
		node.Ref, strings.Join(avail, ", "))
}

func validBounds(r desktop.Rect) bool {
	return finiteAll(r.X, r.Y, r.W, r.H) && r.W > 0 && r.H > 0 && r.Center().Finite()
}

func nodeTarget(n desktop.A11yNode) *desktop.Point {
	if !validBounds(n.Bounds) {
		return nil
	}
	c := n.Bounds.Center()
	return &c
}

// resolveNodeTarget computes a node's desktop logical center for overlay pulsing. When Screen is
// available, it omits the target if the center falls outside every known output (or if outputs
// cannot be queried) so ambiguous/offscreen AT-SPI extents never produce a bogus pulse.
func (r *Registry) resolveNodeTarget(ctx context.Context, n desktop.A11yNode) *desktop.Point {
	p := nodeTarget(n)
	if p == nil {
		return nil
	}
	if r.deps.Screen != nil {
		outs, err := r.deps.Screen.Outputs(ctx)
		if err != nil || len(outs) == 0 {
			return nil
		}
		if _, ok := desktop.OutputAt(outs, *p); !ok {
			return nil
		}
	}
	return p
}

func copyPoint(p *desktop.Point) *desktop.Point {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func hasState(states []string, want string) bool {
	for _, s := range states {
		if s == want {
			return true
		}
	}
	return false
}

func elementDisplay(n desktop.A11yNode, label string) string {
	if label != "" {
		return label
	}
	if n.Name != "" {
		return n.Name
	}
	if n.Role != "" {
		return n.Role
	}
	return fmt.Sprintf("element %d", n.Ref)
}

func nodeSummary(n desktop.A11yNode) string {
	switch {
	case n.Role != "" && n.Name != "":
		return fmt.Sprintf("%s %q", n.Role, n.Name)
	case n.Role != "":
		return n.Role
	case n.Name != "":
		return fmt.Sprintf("%q", n.Name)
	default:
		return fmt.Sprintf("ref %d", n.Ref)
	}
}

func elementDesc(snap *a11ySnap, n desktop.A11yNode) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ref %d", n.Ref)
	if n.Role != "" || n.Name != "" {
		fmt.Fprintf(&b, " (%s)", nodeSummary(n))
	}
	if snap.app != "" || snap.window != "" || snap.pid > 0 {
		b.WriteString(" in ")
		switch {
		case snap.window != "" && snap.app != "" && snap.pid > 0:
			fmt.Fprintf(&b, "%q (%s pid %d)", snap.window, snap.app, snap.pid)
		case snap.window != "" && snap.app != "":
			fmt.Fprintf(&b, "%q (%s)", snap.window, snap.app)
		case snap.window != "" && snap.pid > 0:
			fmt.Fprintf(&b, "%q (pid %d)", snap.window, snap.pid)
		case snap.window != "":
			fmt.Fprintf(&b, "%q", snap.window)
		case snap.app != "" && snap.pid > 0:
			fmt.Fprintf(&b, "%s (pid %d)", snap.app, snap.pid)
		case snap.app != "":
			b.WriteString(snap.app)
		default:
			fmt.Fprintf(&b, "pid %d", snap.pid)
		}
	}
	fmt.Fprintf(&b, " [snapshot %s]", snap.id)
	return b.String()
}

func actionTitle(action, display string) string {
	q := quoted(display, 40)
	switch action {
	case "click":
		return "Clicking " + q
	case "press":
		return "Pressing " + q
	case "activate":
		return "Activating " + q
	case "toggle":
		return "Toggling " + q
	default:
		return fmt.Sprintf("Running %s on %s", action, q)
	}
}
