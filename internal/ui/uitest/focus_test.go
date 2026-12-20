//go:build !windows

package uitest

// Focus proof for the HUD's keyboard-on-demand surfaces (the entry and the approval
// banner) on real compositors. The live test runs only from
// internal/ui/testdata/live-focus.sh on Boat, inside a private headless sway or a
// nested niri, with `wev` as the focus fixture: it sees every keyboard enter, leave
// and key the compositor delivers to a plain window, so it shows where focus went.
//
// Input comes from the foundation virtual keyboard and pointer. Before it sends
// anything, checkFocusEnv proves that the only Wayland socket in reach is the one
// the script created in its private runtime dir.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// --- wev log ------------------------------------------------------------------

// wevEvent is one wl_keyboard event wev printed.
type wevEvent struct {
	Kind    string // enter, leave, key, modifiers, keymap, repeat_info
	Pressed bool   // key events only
	Sym     string // key events only, when wev printed it
}

var (
	wevHeader = regexp.MustCompile(`^\[\s*\d+:\s+wl_keyboard\]\s+(\w+)`)
	wevState  = regexp.MustCompile(`\bstate:\s*1\b`)
	wevSym    = regexp.MustCompile(`^\s+sym:\s+(\S+)`)
)

// parseWev reads wev's text output. A key event's symbol is on the line after the
// header, so a sym line belongs to the event before it.
func parseWev(s string) []wevEvent {
	var out []wevEvent
	for _, line := range strings.Split(s, "\n") {
		if m := wevHeader.FindStringSubmatch(line); m != nil {
			ev := wevEvent{Kind: m[1]}
			if ev.Kind == "key" {
				ev.Pressed = wevState.MatchString(line) || strings.Contains(line, "(pressed)")
			}
			out = append(out, ev)
		} else if m := wevSym.FindStringSubmatch(line); m != nil && len(out) > 0 && out[len(out)-1].Kind == "key" {
			out[len(out)-1].Sym = m[1]
		}
	}
	return out
}

// hasFocus reports whether the last enter/leave leaves the fixture focused.
func hasFocus(evs []wevEvent) bool {
	focused := false
	for _, ev := range evs {
		switch ev.Kind {
		case "enter":
			focused = true
		case "leave":
			focused = false
		}
	}
	return focused
}

// pressedKeys returns every key press the fixture saw. The proof types only while
// a HUD surface holds the keyboard, so a press in the fixture's log at any point of
// a step, including after an unexpected re-entry, means a key reached the wrong
// window.
func pressedKeys(evs []wevEvent) []wevEvent {
	var out []wevEvent
	for _, ev := range evs {
		if ev.Kind == "key" && ev.Pressed {
			out = append(out, ev)
		}
	}
	return out
}

// awayAfter reports whether the fixture has lost the keyboard since mark. The caller
// guarantees it held the keyboard at mark (begin does), so the state starts focused.
func awayAfter(evs []wevEvent, mark int) bool {
	focused := true
	for _, ev := range evs[min(mark, len(evs)):] {
		switch ev.Kind {
		case "enter":
			focused = true
		case "leave":
			focused = false
		}
	}
	return !focused
}

// flipsAfter counts the enter and leave events since mark.
func flipsAfter(evs []wevEvent, mark int) int {
	n := 0
	for _, ev := range evs[min(mark, len(evs)):] {
		if ev.Kind == "enter" || ev.Kind == "leave" {
			n++
		}
	}
	return n
}

// awaySettle is how long the fixture must stay unfocused before any key is sent. A
// compositor can hand focus to a new surface and take it straight back (sway did, 70ms
// after the entry mapped: leave then enter), and keys sent in that window land in the
// fixture.
const awaySettle = 250 * time.Millisecond

// waitStableAway polls read until the fixture has been away since mark with no further
// enter or leave for settle, or budget runs out. A transient leave resets the timer.
func waitStableAway(read func() []wevEvent, mark int, settle, budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	var since time.Time
	flips := -1
	for {
		evs := read()
		if awayAfter(evs, mark) {
			if n := flipsAfter(evs, mark); since.IsZero() || n != flips {
				since, flips = time.Now(), n
			}
			if time.Since(since) >= settle {
				return true
			}
		} else {
			since = time.Time{}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// summarize renders events compactly for step diagnostics: "leave enter key(Return down)".
func summarize(evs []wevEvent) string {
	if len(evs) == 0 {
		return "(none)"
	}
	parts := make([]string, 0, len(evs))
	for _, ev := range evs {
		switch {
		case ev.Kind == "key" && ev.Pressed:
			parts = append(parts, "key("+ev.Sym+" down)")
		case ev.Kind == "key":
			parts = append(parts, "key("+ev.Sym+" up)")
		default:
			parts = append(parts, ev.Kind)
		}
	}
	return strings.Join(parts, " ")
}

const wevSample = `[14:     wl_keyboard] keymap: format: 1
[14:     wl_keyboard] enter: serial: 5; surface: wl_surface@27
                      keys:
[14:     wl_keyboard] leave: serial: 6; surface: wl_surface@27
[14:     wl_keyboard] key: serial: 7; time: 1000; key: 28; state: 1 (pressed)
                      sym: Return       (65293), utf8: '
'
[14:     wl_keyboard] key: serial: 8; time: 1010; key: 28; state: 0 (released)
                      sym: Return       (65293), utf8: ''
[14:     wl_keyboard] modifiers: serial: 9; group: 0
[14:     wl_keyboard] enter: serial: 10; surface: wl_surface@27
`

func TestParseWev(t *testing.T) {
	evs := parseWev(wevSample)
	kinds := make([]string, len(evs))
	for i, ev := range evs {
		kinds[i] = ev.Kind
	}
	if got, want := strings.Join(kinds, ","), "keymap,enter,leave,key,key,modifiers,enter"; got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
	if !evs[3].Pressed || evs[3].Sym != "Return" || evs[4].Pressed {
		t.Fatalf("key events = %+v %+v", evs[3], evs[4])
	}
	if !hasFocus(evs) || hasFocus(evs[:3]) || hasFocus(nil) {
		t.Fatal("hasFocus does not follow enter and leave")
	}
	if got := pressedKeys(evs); len(got) != 1 || got[0].Sym != "Return" {
		t.Fatalf("pressedKeys = %+v, want the one Return press", got)
	}
	// A press after the fixture got focus back counts too (unexpected re-entry).
	if got := pressedKeys(parseWev(wevSample + "[14:     wl_keyboard] key: serial: 11; time: 1020; key: 1; state: 1 (pressed)\n")); len(got) != 2 {
		t.Fatalf("pressedKeys after re-entry = %+v, want 2", got)
	}
	if got := pressedKeys(evs[:2]); len(got) != 0 {
		t.Fatalf("pressedKeys with no keys = %+v", got)
	}
}

func TestWaitStableAway(t *testing.T) {
	enter := wevEvent{Kind: "enter"}
	leave := wevEvent{Kind: "leave"}
	const settle = 60 * time.Millisecond

	// The sway case: leave, then enter again 20ms later, then a real leave at 80ms. Keys
	// must wait for the real one plus the settle time, never fire on the transient.
	start := time.Now()
	staged := func() []wevEvent {
		switch d := time.Since(start); {
		case d < 20*time.Millisecond:
			return []wevEvent{enter, leave}
		case d < 80*time.Millisecond:
			return []wevEvent{enter, leave, enter}
		default:
			return []wevEvent{enter, leave, enter, leave}
		}
	}
	if !waitStableAway(staged, 1, settle, 2*time.Second) {
		t.Fatal("never settled although the fixture ended up away")
	}
	if got := time.Since(start); got < 80*time.Millisecond+settle-5*time.Millisecond {
		t.Fatalf("returned after %v: it trusted the transient leave", got)
	}

	// The same flicker faster than the poll interval: the log goes from one leave to
	// leave, enter, leave with no poll in between that sees the fixture focused. Only
	// the count of enter/leave events shows the first leave was undone, so the settle
	// time must restart from the new leave.
	start = time.Now()
	skipped := func() []wevEvent {
		if time.Since(start) < 30*time.Millisecond {
			return []wevEvent{enter, leave}
		}
		return []wevEvent{enter, leave, enter, leave}
	}
	if !waitStableAway(skipped, 1, settle, 2*time.Second) {
		t.Fatal("never settled after an unobserved flicker")
	}
	if got := time.Since(start); got < 30*time.Millisecond+settle-5*time.Millisecond {
		t.Fatalf("returned after %v: the unobserved transient leave counted as settled", got)
	}

	// A leave followed by a re-entry that sticks is not a focus move at all.
	refocused := func() []wevEvent { return []wevEvent{enter, leave, enter} }
	if waitStableAway(refocused, 1, settle, 150*time.Millisecond) {
		t.Fatal("accepted a leave that the fixture undid")
	}
	// Never left: nothing to settle.
	if waitStableAway(func() []wevEvent { return []wevEvent{enter} }, 1, settle, 100*time.Millisecond) {
		t.Fatal("accepted a fixture that never lost focus")
	}
	// Events before the mark do not count (the fixture left and came back earlier).
	if awayAfter([]wevEvent{enter, leave, enter}, 3) || flipsAfter([]wevEvent{enter, leave, enter}, 3) != 0 {
		t.Fatal("events before the mark were counted")
	}
	if got := summarize(parseWev(wevSample)[2:5]); got != "leave key(Return down) key(Return up)" {
		t.Fatalf("summarize = %q", got)
	}
}

// --- private environment guard ---------------------------------------------------

// focusEnv is the verified private session the live test may touch.
type focusEnv struct {
	Work, Compositor, Runtime, Display, WevLog string
}

// within reports whether p is a clean absolute path strictly inside dir: a prefix
// match alone would accept dir/../elsewhere.
func within(dir, p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && strings.HasPrefix(p, dir+string(filepath.Separator))
}

// checkFocusEnv accepts only the environment live-focus.sh builds: a token it wrote
// into a private fazai-focus.* dir, and a compositor socket inside that dir's
// runtime. Anything inherited from a real session (another runtime dir, an absolute
// or foreign WAYLAND_DISPLAY, a foreign IPC socket) fails before any input is sent.
func checkFocusEnv(get func(string) string) (focusEnv, error) {
	var e focusEnv
	token := get("FAZAI_FOCUS_TOKEN")
	if len(token) < 16 {
		return e, errors.New("FAZAI_FOCUS_TOKEN missing: run this through internal/ui/testdata/live-focus.sh")
	}
	if get("WAYLAND_SOCKET") != "" {
		return e, errors.New("WAYLAND_SOCKET is set: an inherited connection could bypass the private socket")
	}
	work := get("FAZAI_FOCUS_WORK")
	if !filepath.IsAbs(work) || filepath.Clean(work) != work || !strings.HasPrefix(filepath.Base(work), "fazai-focus.") {
		return e, fmt.Errorf("FAZAI_FOCUS_WORK %q is not a private fazai-focus.* dir", work)
	}
	if fi, err := os.Lstat(work); err != nil || !fi.IsDir() {
		return e, fmt.Errorf("FAZAI_FOCUS_WORK %q is not a real directory", work)
	}
	marker, err := os.ReadFile(filepath.Join(work, "marker"))
	if err != nil || strings.TrimSpace(string(marker)) != token {
		return e, errors.New("private marker does not match FAZAI_FOCUS_TOKEN")
	}
	e.Work = work
	e.Runtime = filepath.Join(work, "xdg")
	if got := get("XDG_RUNTIME_DIR"); got != e.Runtime {
		return e, fmt.Errorf("XDG_RUNTIME_DIR %q is not the private runtime %q", got, e.Runtime)
	}
	if fi, err := os.Lstat(e.Runtime); err != nil || !fi.IsDir() {
		return e, fmt.Errorf("private runtime %q is not a real directory (symlink?)", e.Runtime)
	}
	e.Display = get("WAYLAND_DISPLAY")
	if e.Display == "" || e.Display != filepath.Base(e.Display) || e.Display == "." || e.Display == ".." {
		return e, fmt.Errorf("WAYLAND_DISPLAY %q must be a bare socket name inside the private runtime", e.Display)
	}
	if fi, err := os.Lstat(filepath.Join(e.Runtime, e.Display)); err != nil || fi.Mode()&os.ModeSocket == 0 {
		return e, fmt.Errorf("no Wayland socket %q in the private runtime", e.Display)
	}
	if s := get("FAZAI_SOCKET"); !within(work, s) {
		return e, fmt.Errorf("FAZAI_SOCKET %q is not a clean path inside the private dir", s)
	}
	e.Compositor = get("FAZAI_FOCUS_COMPOSITOR")
	var ipcVar string
	switch e.Compositor {
	case "sway":
		ipcVar = "SWAYSOCK"
	case "niri":
		ipcVar = "NIRI_SOCKET"
	default:
		return e, fmt.Errorf("FAZAI_FOCUS_COMPOSITOR %q is not sway or niri", e.Compositor)
	}
	if s := get(ipcVar); !within(e.Runtime, s) {
		return e, fmt.Errorf("%s %q is not a clean path inside the private runtime", ipcVar, s)
	}
	e.WevLog = filepath.Join(work, "wev.log")
	return e, nil
}

const testToken = "0123456789abcdef0123"

// fixtureOpts bends exactly one property of the private layout; the zero value is the
// layout live-focus.sh builds and checkFocusEnv must accept.
type fixtureOpts struct {
	symlinkRuntime bool   // the runtime dir is a link to a real directory elsewhere
	linkWork       bool   // every path goes through a symlink to the private dir
	token          string // token and marker content; default testToken
	workName       string // private dir name; default fazai-focus.t
}

// focusEnvFixture lays out a private dir like live-focus.sh does and returns the
// environment for it. A listener that cannot be created fails the test: a skip
// would let CI pass with the guard unproven.
func focusEnvFixture(t *testing.T, o fixtureOpts) map[string]string {
	t.Helper()
	if o.token == "" {
		o.token = testToken
	}
	if o.workName == "" {
		o.workName = "fazai-focus.t"
	}
	root := t.TempDir()
	work := filepath.Join(root, o.workName)
	runtime := filepath.Join(work, "xdg")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	target := runtime
	if o.symlinkRuntime {
		target = filepath.Join(t.TempDir(), "real")
		if err := os.Symlink(target, runtime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(target, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "marker"), []byte(o.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A regular file and a nested socket let single cases prove the socket-type and
	// bare-name checks without tripping any other check first.
	if err := os.WriteFile(filepath.Join(target, "wayland-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"wayland-1", "sub/wayland-2"} {
		ln, err := net.Listen("unix", filepath.Join(target, name))
		if err != nil {
			t.Fatalf("listen on a unix socket (needed to prove the guard): %v", err)
		}
		t.Cleanup(func() { ln.Close() })
	}
	env := map[string]string{
		"FAZAI_FOCUS_TOKEN": o.token, "FAZAI_FOCUS_WORK": work, "FAZAI_FOCUS_COMPOSITOR": "sway",
		"XDG_RUNTIME_DIR": runtime, "WAYLAND_DISPLAY": "wayland-1",
		"FAZAI_SOCKET": filepath.Join(work, "fazai.sock"), "SWAYSOCK": filepath.Join(runtime, "sway-ipc.sock"),
		"NIRI_SOCKET": filepath.Join(runtime, "niri.sock"),
	}
	if o.linkWork {
		link := filepath.Join(root, "fazai-focus.link")
		if err := os.Symlink(work, link); err != nil {
			t.Fatal(err)
		}
		for k, v := range env {
			if strings.HasPrefix(v, work) {
				env[k] = link + strings.TrimPrefix(v, work)
			}
		}
	}
	return env
}

func TestCheckFocusEnv(t *testing.T) {
	good := focusEnvFixture(t, fixtureOpts{})
	work, runtime := good["FAZAI_FOCUS_WORK"], good["XDG_RUNTIME_DIR"]
	// with returns the base environment with kv pairs replaced; an empty value unsets.
	with := func(base map[string]string, kv ...string) func(string) string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			if kv[i+1] == "" {
				delete(m, kv[i])
			} else {
				m[kv[i]] = kv[i+1]
			}
		}
		return func(k string) string { return m[k] }
	}
	for _, c := range []string{"sway", "niri"} {
		env, err := checkFocusEnv(with(good, "FAZAI_FOCUS_COMPOSITOR", c))
		if err != nil || env.Compositor != c || env.WevLog != filepath.Join(work, "wev.log") {
			t.Fatalf("good %s env = %+v, %v", c, env, err)
		}
	}
	// Every case below breaks exactly one rule (the fixtures keep the rest valid), so
	// removing any single check in checkFocusEnv or within makes a case pass.
	for name, get := range map[string]func(string) string{
		"no token":                          with(good, "FAZAI_FOCUS_TOKEN", ""),
		"short token":                       with(focusEnvFixture(t, fixtureOpts{token: "short"})),
		"wrong token":                       with(good, "FAZAI_FOCUS_TOKEN", "ffffffffffffffffffff"),
		"work not named private":            with(focusEnvFixture(t, fixtureOpts{workName: "other.t"})),
		"work through a symlink":            with(focusEnvFixture(t, fixtureOpts{linkWork: true})),
		"inherited runtime":                 with(good, "XDG_RUNTIME_DIR", "/run/user/1000"),
		"foreign runtime, same socket name": with(good, "XDG_RUNTIME_DIR", focusEnvFixture(t, fixtureOpts{})["XDG_RUNTIME_DIR"]),
		"absolute display":                  with(good, "WAYLAND_DISPLAY", "/run/user/1000/wayland-0"),
		"nested display":                    with(good, "WAYLAND_DISPLAY", "sub/wayland-2"),
		"dotdot display":                    with(good, "WAYLAND_DISPLAY", ".."),
		"missing socket":                    with(good, "WAYLAND_DISPLAY", "wayland-9"),
		"display is a file":                 with(good, "WAYLAND_DISPLAY", "wayland-file"),
		"inherited wayland fd":              with(good, "WAYLAND_SOCKET", "3"),
		"daemon socket out":                 with(good, "FAZAI_SOCKET", "/run/user/1000/fazai/fazai.sock"),
		"daemon socket dotdot":              with(good, "FAZAI_SOCKET", work+"/../fazai.sock"),
		"daemon socket relative":            with(good, "FAZAI_SOCKET", "fazai.sock"),
		"unknown compositor":                with(good, "FAZAI_FOCUS_COMPOSITOR", "mutter"),
		"foreign sway socket":               with(good, "SWAYSOCK", "/run/user/1000/sway-ipc.sock"),
		"sway socket dotdot":                with(good, "SWAYSOCK", runtime+"/../sway-ipc.sock"),
		"niri without socket":               with(good, "FAZAI_FOCUS_COMPOSITOR", "niri", "NIRI_SOCKET", ""),
		"foreign niri socket":               with(good, "FAZAI_FOCUS_COMPOSITOR", "niri", "NIRI_SOCKET", "/run/user/1000/niri.sock"),
		"niri socket dotdot":                with(good, "FAZAI_FOCUS_COMPOSITOR", "niri", "NIRI_SOCKET", runtime+"/../niri.sock"),
		"runtime symlink":                   with(focusEnvFixture(t, fixtureOpts{symlinkRuntime: true})),
		"runtime is the work dir":           with(good, "XDG_RUNTIME_DIR", work),
	} {
		if _, err := checkFocusEnv(get); err == nil {
			t.Errorf("%s: accepted an unsafe environment", name)
		}
	}
}

// --- live proof ---------------------------------------------------------------

type focusHarness struct {
	t     *testing.T
	env   focusEnv
	in    *wayland.Input
	out   desktop.Output
	ctx   context.Context
	click map[string]desktop.Point
}

func (h *focusHarness) events() []wevEvent {
	b, err := os.ReadFile(h.env.WevLog)
	if err != nil {
		h.t.Fatalf("read wev log: %v", err)
	}
	return parseWev(string(b))
}

func (h *focusHarness) waitFor(d time.Duration, what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after %v waiting for %s", d, what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

type ctlStatus struct {
	State   string          `json:"state"`
	Turns   int             `json:"turns"`
	Pending json.RawMessage `json:"pending"`
}

func (s ctlStatus) pending() bool { return len(s.Pending) > 0 && string(s.Pending) != "null" }

func (h *focusHarness) call(method string, params, out any) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.ctx, 5*time.Second)
	defer cancel()
	c, err := ipc.Dial(ctx, "")
	if err != nil {
		h.t.Fatalf("dial daemon: %v", err)
	}
	defer c.Close()
	if err := c.Call(ctx, method, params, out); err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
}

func (h *focusHarness) status() ctlStatus {
	var st ctlStatus
	h.call("ctl.status", nil, &st)
	return st
}

func (h *focusHarness) waitStatus(d time.Duration, what string, cond func(ctlStatus) bool) ctlStatus {
	h.t.Helper()
	var st ctlStatus
	h.waitFor(d, what, func() bool { st = h.status(); return cond(st) })
	return st
}

func (h *focusHarness) keys(keys ...string) {
	h.t.Helper()
	if err := h.in.Keys(h.ctx, keys); err != nil {
		h.t.Fatalf("keys %v: %v", keys, err)
	}
}

// begin parks the pointer away from the HUD (so a stale pointer position cannot
// move focus) and requires the fixture to hold the keyboard, as it does when the
// user is working in another window. It returns the log position to measure from.
func (h *focusHarness) begin() int {
	h.t.Helper()
	l := h.out.Logical
	if err := h.in.Move(h.ctx, desktop.Point{X: l.X + l.W - 8, Y: l.Y + l.H - 8}); err != nil {
		h.t.Fatalf("park pointer: %v", err)
	}
	h.waitFor(5*time.Second, "the fixture to hold keyboard focus", func() bool { return hasFocus(h.events()) })
	return len(h.events())
}

// takeFocus waits for the HUD surface to pull the keyboard from the fixture on its
// own, and returns only once the fixture has stayed unfocused for awaySettle: a leave
// the compositor undoes at once is no focus at all, and keys sent then would reach the
// fixture. Only when no stable move happens does it click the surface, and it records
// which happened: the answer is the finding. Every branch logs the events seen. A frame
// is grabbed before the click but printed only if the click does not help, so passing
// runs leave no large blocks in the log.
func (h *focusHarness) takeFocus(surface string, mark int) {
	h.t.Helper()
	since := func() string {
		evs := h.events()
		return summarize(evs[min(mark, len(evs)):])
	}
	clicked := false
	if !waitStableAway(h.events, mark, awaySettle, 2*time.Second) {
		h.t.Logf("%s/%s: no stable focus move without a click; events: %s", h.env.Compositor, surface, since())
		before := h.grab()
		clicked = true
		at := h.click[surface]
		if err := h.in.Click(h.ctx, at, desktop.ButtonLeft, 1); err != nil {
			h.t.Fatalf("click %s: %v", surface, err)
		}
		h.t.Logf("%s/%s: clicked at (%.0f, %.0f)", h.env.Compositor, surface, at.X, at.Y)
		if !waitStableAway(h.events, mark, awaySettle, 2*time.Second) {
			h.t.Logf("%s/%s: after the click events: %s", h.env.Compositor, surface, since())
			h.emit(surface+"-preclick", before)
			h.emit(surface+"-failed", h.grab())
			h.t.Fatalf("%s never took keyboard focus on %s, even after a click", surface, h.env.Compositor)
		}
		h.t.Logf("%s/%s: after the click events: %s", h.env.Compositor, surface, since())
	} else {
		h.t.Logf("%s/%s: focus moved without a click; events: %s", h.env.Compositor, surface, since())
	}
	h.t.Logf("FOCUS-RESULT compositor=%s surface=%s click_required=%v", h.env.Compositor, surface, clicked)
}

// grab returns one grim frame of the private output as PNG bytes, or nil (with a log
// line) when grim is missing or fails. It only ever talks to the verified private
// compositor.
func (h *focusHarness) grab() []byte {
	grim, err := exec.LookPath("grim")
	if err != nil {
		h.t.Logf("grim isn't installed: no frame")
		return nil
	}
	ctx, cancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancel()
	png, err := exec.CommandContext(ctx, grim, "-o", h.out.Name, "-").Output()
	if err != nil || len(png) == 0 {
		h.t.Logf("grim failed: %v", err)
		return nil
	}
	return png
}

// emit prints a frame in the live-capture.sh transfer format, so uitest's extractor can
// decode it from the Boat log. A nil frame prints nothing.
func (h *focusHarness) emit(scene string, png []byte) {
	if len(png) == 0 {
		return
	}
	clean := regexp.MustCompile(`[^a-zA-Z0-9_-]`)
	fmt.Printf("%sscene=%s output=%s scale=%d\n%s\n%s\n", BeginMarker,
		clean.ReplaceAllString("focus-"+h.env.Compositor+"-"+scene, "_"), clean.ReplaceAllString(h.out.Name, "_"),
		max(1, int(math.Round(h.out.Scale))), base64.StdEncoding.EncodeToString(png), EndMarker)
}

// returnFocus waits for the fixture to get the keyboard back, lets the compositor
// settle, then checks that no key press reached the fixture anywhere since mark
// (including a stray re-entry) and that it still holds focus.
func (h *focusHarness) returnFocus(what string, mark int) {
	h.t.Helper()
	h.waitFor(5*time.Second, "keyboard focus to return to the fixture after "+what, func() bool {
		evs := h.events()
		return hasFocus(evs) && len(evs) > mark
	})
	time.Sleep(300 * time.Millisecond)
	evs := h.events()
	if keys := pressedKeys(evs[mark:]); len(keys) > 0 {
		h.t.Fatalf("keys reached the fixture instead of the HUD (%s): %+v", what, keys)
	}
	if !hasFocus(evs) {
		h.t.Fatalf("the fixture lost keyboard focus again after %s", what)
	}
}

// TestLiveKeyboardFixture is started by live-focus.sh on sway only, before wev.
// Headless sway has no input devices, so its seat advertises no keyboard and no
// client gets a wl_keyboard. A virtual keyboard adds the capability for as long as
// its connection stays open, so this process creates one with a single inert Shift
// tap, tells the script, and holds the connection until it is killed. Same guard as
// the proof: it never touches a socket that is not the private one.
func TestLiveKeyboardFixture(t *testing.T) {
	Live(t)
	if os.Getenv("FAZAI_FOCUS_HOLD") != "1" {
		t.Skip("started by live-focus.sh only")
	}
	env, err := checkFocusEnv(os.Getenv)
	if err != nil {
		t.Fatalf("refusing to send input: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	in := wayland.NewInput()
	if err := in.Keys(ctx, []string{"shift"}); err != nil {
		t.Fatalf("virtual keyboard: %v", err)
	}
	if err := os.WriteFile(filepath.Join(env.Work, "keyboard.ready"), []byte("ready\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The script kills this process during cleanup; the bound only stops a leak if
	// the script itself is gone.
	time.Sleep(15 * time.Minute)
}

func TestLiveFocus(t *testing.T) {
	Live(t)
	env, err := checkFocusEnv(os.Getenv)
	if err != nil {
		t.Fatalf("refusing to send input: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()
	outs, err := (&wayland.Screen{}).Outputs(ctx)
	if err != nil || len(outs) == 0 {
		t.Fatalf("outputs in the private compositor: %v (%d)", err, len(outs))
	}
	l := outs[0].Logical
	cx := l.X + l.W/2
	// The entry and the approval both open the HUD's 390 wide panel (layout.PanelW),
	// top-centred, its hairline inside the 12 margin. Its header is 36 high; rows follow.
	panelLeft := cx - layout.PanelW/2
	panelTop := l.Y + style.HUDMarginTop + layout.Border
	headerH := float64(layout.HeaderHeight(layout.Panel))
	h := &focusHarness{t: t, env: env, in: wayland.NewInput(), out: outs[0], ctx: ctx, click: map[string]desktop.Point{
		// The entry is the first row under the header, inset 16 from both sides: its
		// middle sits half a row inside it. The approval click lands on the header's
		// left rail (lead mark and state label), clear of Allow/Deny and the close box.
		"entry":    {X: cx, Y: panelTop + headerH + style.RowInset},
		"approval": {X: panelLeft + 2*style.RowInset, Y: panelTop + headerH/2},
	}}
	t.Cleanup(func() {
		// Bounded: release any modifier or button fazai could still hold.
		rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rcancel()
		_ = h.in.ReleaseAll(rctx)
	})

	t.Logf("compositor=%s output=%s logical=%+v", env.Compositor, outs[0].Name, l)
	h.waitFor(10*time.Second, "the wev fixture to take focus", func() bool { return hasFocus(h.events()) })
	if st := h.status(); st.State != "idle" {
		t.Fatalf("demo daemon starts in state %q, want idle", st.State)
	}

	// Steps run in sequence on t itself: a failed step stops the proof, because later
	// steps depend on the state it leaves behind.
	t.Log("STEP entry opens, Esc dismisses")
	mark := h.begin()
	h.call("ctl.show", map[string]string{"What": "hud"}, nil)
	h.takeFocus("entry", mark)
	h.keys("esc")
	h.returnFocus("Esc on the entry", mark)
	if st := h.status(); st.State != "idle" || st.Turns != 0 {
		t.Fatalf("Esc submitted something: %+v", st)
	}

	// submit types text into the entry, submits it with Return and waits for the
	// focus to come back. It returns the turn count of the pending approval and the
	// log position taken before the approval can ask for the keyboard.
	submit := func(text string) (turns, mark int) {
		entryMark := h.begin()
		before := h.status().Turns
		h.call("ctl.show", map[string]string{"What": "hud"}, nil)
		h.takeFocus("entry", entryMark)
		if err := h.in.Type(ctx, text); err != nil {
			t.Fatalf("type: %v", err)
		}
		h.keys("return")
		h.waitStatus(5*time.Second, "the typed text to start a turn", func(s ctlStatus) bool { return s.Turns > before })
		h.returnFocus("Return on the entry", entryMark)

		// The demo asks for approval a few seconds into the turn, so the mark is
		// still ahead of the approval's own focus change.
		mark = len(h.events())
		pend := h.waitStatus(20*time.Second, "the approval request", func(s ctlStatus) bool { return s.pending() })
		return pend.Turns, mark
	}

	t.Log("STEP entry Return submits, approval Esc denies")
	turns, mark := submit("focus proof one")
	h.takeFocus("approval", mark)
	h.keys("esc")
	// A denial adds no step and no reply to the conversation; an allow adds both.
	st := h.waitStatus(10*time.Second, "the denial to finish the turn", func(s ctlStatus) bool { return s.State == "done" })
	if st.Turns != turns || st.pending() {
		t.Fatalf("Esc did not deny: turns %d -> %d, pending=%v", turns, st.Turns, st.pending())
	}
	h.returnFocus("Esc on the approval", mark)

	t.Log("STEP entry Return submits, approval Return allows")
	turns, mark = submit("focus proof two")
	h.takeFocus("approval", mark)
	h.keys("return")
	st = h.waitStatus(20*time.Second, "the approved turn to finish", func(s ctlStatus) bool { return s.State == "done" })
	if st.Turns != turns+2 || st.pending() {
		t.Fatalf("Return did not allow: turns %d -> %d (want +2), pending=%v", turns, st.Turns, st.pending())
	}
	h.returnFocus("Return on the approval", mark)
}
