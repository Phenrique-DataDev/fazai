package macos

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/ax"
)

const windowIDPrefix = "mac:"

// windowRecord is a window as the window server lists it.
type windowRecord struct {
	id       uint32
	pid      int
	layer    int
	alpha    float64
	onScreen bool
	title    string // "" without the Screen Recording permission
	owner    string
	bounds   desktop.Rect
}

// appKind is an application's activation policy.
type appKind int

const (
	appUnknown    appKind = iota // not an application macOS tracks
	appRegular                   // in the Dock
	appAccessory                 // no Dock icon, may have windows
	appProhibited                // background only
)

type appInfo struct {
	bundle string // bundle identifier
	path   string // executable
	kind   appKind
}

// ownID tells fazai's windows from others', also those of another fazai: the agent must never
// answer an approval or change its own settings.
type ownID struct {
	pid    int
	path   string
	bundle string
}

func (o ownID) is(pid int, a appInfo) bool {
	return pid == o.pid || (a.path != "" && a.path == o.path) || (a.bundle != "" && a.bundle == o.bundle) ||
		strings.EqualFold(filepath.Base(a.path), "fazai")
}

const (
	minWindowSide = 32 // smaller windows are helpers nobody sees
	// Off-screen helpers are common and larger.
	minHiddenSide = 64
)

// switchable is what List shows: ordinary windows of applications, not fazai's own, menus, panels,
// the Dock or the desktop. A window that is not on screen (minimized, hidden, on another Space) has
// to look like one a person would switch to, since applications keep many that nobody ever sees.
func switchable(r windowRecord, a appInfo, own ownID) bool {
	if r.id == 0 || r.pid <= 0 || r.layer != 0 || own.is(r.pid, a) || a.kind == appProhibited {
		return false
	}
	if r.onScreen {
		return r.alpha > 0 && r.bounds.W >= minWindowSide && r.bounds.H >= minWindowSide
	}
	return a.kind == appRegular && strings.TrimSpace(r.title) != "" &&
		r.bounds.W >= minHiddenSide && r.bounds.H >= minHiddenSide
}

// apps remembers applications for the length of one listing.
type apps struct {
	sys  system
	seen map[int]appInfo
}

func (a *apps) get(pid int) appInfo {
	i, ok := a.seen[pid]
	if !ok {
		i = a.sys.app(pid)
		if a.seen == nil {
			a.seen = map[int]appInfo{}
		}
		a.seen[pid] = i
	}
	return i
}

// frontWindow returns the front window of the frontmost application. recs are the windows on
// screen, front to back.
func (d *desk) frontWindow(recs []windowRecord, front int) (windowRecord, bool) {
	if front <= 0 {
		return windowRecord{}, false
	}
	as := apps{sys: d.sys}
	for _, r := range recs {
		if r.pid == front && switchable(r, as.get(r.pid), d.self) {
			return r, true
		}
	}
	return windowRecord{}, false
}

// focuser is ax.Focuser.
type focuser interface {
	Focus(ctx context.Context, w ax.Window, confirm func() (bool, error)) error
	Lists(ctx context.Context, ws []ax.Window) ([]bool, error)
}

// Windows lists and focuses the windows of other applications. IDs are "mac:<window number>". It is
// safe for concurrent use.
type Windows struct {
	d     *desk
	focus focuser
}

var _ desktop.Windows = (*Windows)(nil)

// listing is one consistent look at the windows.
type listing struct {
	records []windowRecord // the switchable ones, in List's order
	windows []desktop.Window
}

func (w *Windows) look(ctx context.Context, hidden bool) (listing, error) {
	outs, front, err := w.d.look(ctx)
	if err != nil {
		return listing{}, err
	}
	recs, err := w.d.sys.windowList(true)
	if err != nil {
		return listing{}, err
	}
	seen := map[uint32]bool{}
	for i := range recs {
		recs[i].onScreen = true
		seen[recs[i].id] = true
	}
	focused, hasFocus := w.d.frontWindow(recs, front)
	if hasFocus {
		var helpers int
		if focused, helpers = w.behindHelpers(ctx, recs, focused); helpers > 0 {
			recs = slices.DeleteFunc(recs, func(r windowRecord) bool {
				if helpers > 0 && r.pid == focused.pid && r.id != focused.id && switchable(r, w.d.sys.app(r.pid), w.d.self) {
					helpers--
					return true
				}
				return false
			})
		}
	}
	if hidden {
		all, err := w.d.sys.windowList(false)
		if err != nil {
			return listing{}, err
		}
		for _, r := range all {
			// One that came on screen between the two calls has no known place in the order: the
			// next listing shows it.
			if !seen[r.id] && !r.onScreen {
				seen[r.id] = true
				recs = append(recs, r)
			}
		}
	}
	var l listing
	as := apps{sys: w.d.sys}
	for _, r := range recs {
		a := as.get(r.pid)
		if !switchable(r, a, w.d.self) {
			continue
		}
		win := desktop.Window{ID: formatWindowID(r.id), AppID: appID(r, a), Title: r.title, PID: r.pid}
		if r.onScreen {
			win.Bounds = r.bounds
			win.Output = outputOf(outs, r.bounds)
			win.Focused = hasFocus && r.id == focused.id
		}
		l.records = append(l.records, r)
		l.windows = append(l.windows, win)
	}
	return l, nil
}

// behindHelpers returns the window that front belongs to, and how many helpers lie before it. A
// sheet or the spelling suggestion under a word is a window of its own to the window server, in
// front of the one the user works in, and it has no title. Accessibility knows it is no window.
// When that can't be told, front stays the answer.
func (w *Windows) behindHelpers(ctx context.Context, recs []windowRecord, front windowRecord) (windowRecord, int) {
	if strings.TrimSpace(front.title) != "" || !w.d.sys.allows(accessibility) {
		return front, 0
	}
	var mine []windowRecord
	var ask []ax.Window
	a := w.d.sys.app(front.pid)
	for _, r := range recs {
		if r.pid == front.pid && switchable(r, a, w.d.self) {
			mine = append(mine, r)
			ask = append(ask, ax.Window{PID: r.pid, Title: r.title, Bounds: r.bounds})
		}
	}
	if len(mine) < 2 {
		return front, 0
	}
	listed, err := w.focus.Lists(ctx, ask)
	if err != nil || len(listed) != len(mine) {
		return front, 0
	}
	for i, r := range mine {
		if listed[i] {
			return r, i
		}
		if strings.TrimSpace(r.title) != "" {
			break // a real window Accessibility doesn't list, such as a background tab
		}
	}
	return front, 0
}

func appID(r windowRecord, a appInfo) string {
	switch {
	case a.bundle != "":
		return a.bundle
	case a.path != "":
		return filepath.Base(a.path)
	}
	return r.owner
}

// List returns the windows on screen, front to back, then the titled ones that are minimized,
// hidden or on another Space, which have no bounds. macOS gives titles only with the Screen
// Recording permission.
func (w *Windows) List(ctx context.Context) ([]desktop.Window, error) {
	l, err := w.look(ctx, true)
	return l.windows, err
}

// Focused returns the front window of the frontmost application, unless that is fazai.
func (w *Windows) Focused(ctx context.Context) (desktop.Window, bool, error) {
	l, err := w.look(ctx, false)
	if err != nil {
		return desktop.Window{}, false, err
	}
	for _, win := range l.windows {
		if win.Focused {
			return win, true, nil
		}
	}
	return desktop.Window{}, false, nil
}

// FocusedOutput returns the display with the focused window, "" when there is none.
func (w *Windows) FocusedOutput(ctx context.Context) (string, error) {
	win, _, err := w.Focused(ctx)
	return win.Output, err
}

// Focus brings a window of the list to the front, un-minimizing it and switching Space as macOS
// does, and checks that it got there: macOS may ignore the request, which is an error.
func (w *Windows) Focus(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	num, err := parseWindowID(id)
	if err != nil {
		return err
	}
	if err := w.d.sys.session().err(); err != nil {
		return fmt.Errorf("macos: %w", err)
	}
	if !w.d.sys.allows(accessibility) {
		return fmt.Errorf("macos: %w", ErrAccessibility)
	}
	l, err := w.look(ctx, true)
	if err != nil {
		return err
	}
	for i, r := range l.records {
		if r.id != num {
			continue
		}
		err := w.focus.Focus(ctx, ax.Window{PID: r.pid, Title: r.title, Bounds: r.bounds, Front: l.windows[i].Focused, Hidden: !r.onScreen},
			func() (bool, error) { return w.inFront(r.id, r.pid) })
		if err != nil {
			return fmt.Errorf("macos: focus %s: %w", id, err)
		}
		return nil
	}
	return fmt.Errorf("macos: window %s is gone or not one fazai can focus", id)
}

// inFront reports whether the window server shows the window in front of the others of its
// application. A sheet or a dialog attached to it lies in front of it and inside it, and a spelling
// suggestion may stick out of it.
func (w *Windows) inFront(id uint32, pid int) (bool, error) {
	recs, err := w.d.sys.windowList(true)
	if err != nil {
		return false, err
	}
	var above []windowRecord
	for _, r := range recs {
		if r.pid != pid || r.layer != 0 || r.alpha <= 0 || r.bounds.W < minWindowSide || r.bounds.H < minWindowSide {
			continue
		}
		if r.id != id {
			above = append(above, r)
			continue
		}
		for _, a := range above {
			helper := a.title == "" && r.title != "" && overlap(a.bounds, r.bounds)
			if !helper && !within(a.bounds, r.bounds) {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

func within(a, b desktop.Rect) bool {
	return a.X >= b.X && a.Y >= b.Y && a.X+a.W <= b.X+b.W && a.Y+a.H <= b.Y+b.H
}

func overlap(a, b desktop.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func formatWindowID(id uint32) string { return windowIDPrefix + strconv.FormatUint(uint64(id), 10) }

// parseWindowID accepts only the IDs formatWindowID makes.
func parseWindowID(id string) (uint32, error) {
	s, ok := strings.CutPrefix(id, windowIDPrefix)
	if !ok {
		return 0, fmt.Errorf("macos: not a macOS window id: %q", id)
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil || v == 0 || formatWindowID(uint32(v)) != id {
		return 0, fmt.Errorf("macos: malformed window id: %q", id)
	}
	return uint32(v), nil
}

var errTooManyWindows = errors.New("macos: too many windows to list")
