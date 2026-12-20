//go:build !windows

package window

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	liveAppID  = "dev.fazai.ShellLiveTest"
	liveBudget = 10 * time.Second // one wait on the main loop
	offBudget  = 8 * time.Second  // one off-thread query or capture
	liveTol    = 2                // software renderer rounding on a solid fill
)

// livePage is a fake page: a headline and one focusable button on a transparent box, so
// the panel's own fill shows around them. It counts every call.
type livePage struct {
	root                  *gtk.Box
	button                *gtk.Button
	builds, opens, closes int
	applied               []string
}

func newLivePage(name string) *livePage {
	p := &livePage{root: gtk.NewBox(gtk.OrientationVertical, style.Space8)}
	head := gtk.NewLabel(name)
	head.AddCSSClass(style.ClassHeadline)
	head.SetXAlign(0)
	head.SetMarginTop(style.Space16)
	head.SetMarginStart(style.Gutter)
	p.button = gtk.NewButtonWithLabel(name)
	p.button.SetHAlign(gtk.AlignStart)
	p.button.SetMarginStart(style.Gutter)
	p.root.Append(head)
	p.root.Append(p.button)
	return p
}

func (p *livePage) Root() gtk.Widgetter { return p.root }
func (p *livePage) Open()               { p.opens++ }
func (p *livePage) Close()              { p.closes++ }
func (p *livePage) Apply(ev core.Event) { p.applied = append(p.applied, ev.Text) }

// liveShell drives one Window on the private sway of live-outputs.sh. Everything runs on
// the test's locked OS thread except off's work.
type liveShell struct {
	t        *testing.T
	env      uitest.OutputEnv
	settings *coreglib.Object
	coord    *capture.Coordinator
	w        *Window
	pages    [pageCount]*livePage
}

// TestLiveShell builds the real window with fake pages on the private headless sway and
// checks, against GTK, sway's tree and full-size captures: hidden until presented, lazy
// pages, floating at the fitted size, the 200 sidebar with its window controls (glyphs at
// 3:1 on the sidebar, enabled or disabled), both
// appearances in pixels, selection on press that survives the release, keyboard focus and
// activation, capture hiding (a Present during a capture waits for it), close and reopen
// staying floating at the user's size, narrow fit, and Close releasing every callback.
//
// Run on Boat only, in the private sway of internal/ui/testdata/live-outputs.sh:
// scripts/ci.sh env FAZAI_LIVE_UI=1 internal/ui/testdata/live-outputs.sh shell. It never
// opens a window on the user's session and injects no input. The window is found in sway's
// tree by this process's pid and its exact title.
func TestLiveShell(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	s := &liveShell{t: t, env: env, settings: coreglib.BaseObject(gtk.SettingsGetForDisplay(display))}
	// The widest common layout: three controls must still fit the 200 sidebar.
	s.settings.SetObjectProperty("gtk-decoration-layout", ":minimize,maximize,close")
	s.requireNeutralAppearance()
	s.setDark(true)

	app := gtk.NewApplication(liveAppID, gio.ApplicationNonUnique)
	ctx, cancel := context.WithTimeout(t.Context(), offBudget)
	defer cancel()
	if err := app.Register(ctx); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()
	s.coord = coord

	names := [pageCount]string{"Conversations", "Settings", "Setup"}
	factory := func(id PageID) Factory {
		return func() Page {
			if s.pages[id] != nil {
				t.Errorf("the %v page was built twice", id)
			}
			p := newLivePage(names[id])
			p.builds++
			s.pages[id] = p
			return p
		}
	}
	w, err := New(app, coord, Factories{
		Conversations: factory(PageConversations),
		Settings:      factory(PageSettings),
		Setup:         factory(PageSetup),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.w = w
	defer w.Close()

	s.hiddenUntilPresented()
	s.firstPresent()
	s.appearances()
	s.pressThenRelease()
	s.keyboard()
	s.captureHides()
	s.closeAndReopen()
	s.narrowAndResized()
	s.closeReleases()
}

// hiddenUntilPresented: New builds no page, maps nothing and applies no event.
func (s *liveShell) hiddenUntilPresented() {
	s.t.Helper()
	s.iterate(200 * time.Millisecond)
	if s.w.win.Visible() || s.w.win.Mapped() {
		s.t.Fatal("the window is visible before Present")
	}
	s.w.Apply(core.Event{Kind: core.EvNotice, Text: "before"})
	for id, p := range s.pages {
		if p != nil {
			s.t.Fatalf("the %v page was built before Present", PageID(id))
		}
	}
	if n := s.sway(); n.found {
		s.t.Fatalf("sway shows the window before Present: %+v", n)
	}
}

// firstPresent: Conversations alone is built and opened, the window floats at the fitted
// size with focus on its page button, the sidebar is exactly 200 with visible controls.
func (s *liveShell) firstPresent() {
	s.t.Helper()
	s.w.Present()
	n := s.waitFloating("first present")
	want := monitorSize{}
	want.w, want.h = fitSize(monitorSize{}, displayMonitors(s.w.win.Widget.Display()))
	if n.w != want.w || n.h != want.h {
		s.t.Errorf("first map is %dx%d in sway, want the fitted %dx%d; %s", n.w, n.h, want.w, want.h, s.diag(n))
	}
	s.until("the fixed size released", func() bool { return s.w.win.Resizable() && s.w.tick == 0 })

	c := s.pages[PageConversations]
	if c == nil || c.builds != 1 || c.opens != 1 {
		s.t.Fatalf("conversations after Present: %+v, want built and opened once", c)
	}
	if s.pages[PageSettings] != nil || s.pages[PageSetup] != nil {
		s.t.Fatal("a page other than conversations was built on Present")
	}
	s.w.Apply(core.Event{Kind: core.EvNotice, Text: "one"})
	if strings.Join(c.applied, ",") != "one" {
		s.t.Fatalf("conversations got %q, want only the event after it was built", c.applied)
	}
	s.requireFocus("the conversations button", s.w.shell.nav[PageConversations])
	s.requireSelected(PageConversations)

	// Evidence first: whatever the checks below find, the frame they judge is on file.
	if !s.checkBrandRow("first present", n) {
		// Evidence of what the checks found; a passing run exports no duplicate frame.
		s.captureStable("shell-first", func(desktop.Capture) error { return nil })
	}
}

// checkBrandRow reports, without stopping the test, a sidebar that is not SidebarW wide, a
// brand name that is ellipsized, and any window control that is missing, unmapped, smaller
// than a TitleButton square or outside the sidebar. The decoration layout asks for three.
// It returns whether everything was right.
func (s *liveShell) checkBrandRow(when string, n swayNode) bool {
	s.t.Helper()
	ok := true
	errorf := func(format string, args ...any) {
		s.t.Helper()
		ok = false
		s.t.Errorf(format, args...)
	}
	side := s.sidebar()
	if side.Width() != style.SidebarW {
		errorf("%s: sidebar is %d wide, want %d; %s", when, side.Width(), style.SidebarW, s.diag(n))
	}
	names := 0
	buttons := 0
	for _, wd := range descendants(side) {
		switch v := wd.(type) {
		case *gtk.Label:
			if v.Label() != copybook.Text(copybook.WindowTitle) {
				continue
			}
			names++
			if b, found := s.tryBounds(v); !found || !v.Mapped() || v.Layout().IsEllipsized() {
				errorf("%s: brand name mapped %v, ellipsized %v, box %+v; want it whole", when,
					v.Mapped(), v.Layout().IsEllipsized(), b)
			}
		case *gtk.Button:
			if !underControls(v) {
				continue
			}
			buttons++
			b, found := s.tryBounds(v)
			if !found || !v.Mapped() || b.w < style.TitleButton || b.h < style.TitleButton || b.x < 0 || b.x+b.w > style.SidebarW {
				errorf("%s: window control %v: mapped %v, box %+v; want a mapped %d square inside the %d sidebar",
					when, v.CSSClasses(), v.Mapped(), b, style.TitleButton, style.SidebarW)
			}
		}
	}
	if names != 1 {
		errorf("%s: %d brand names in the sidebar, want 1", when, names)
	}
	if buttons != 3 {
		errorf("%s: %d window control buttons in the sidebar, want 3 (minimize, maximize, close)", when, buttons)
	}
	return ok
}

// liveControl is one window control button: its classes (which control it is), whether it
// is enabled, and its box in root coordinates.
type liveControl struct {
	classes []string
	enabled bool
	box     rect
}

// controls lists the mapped window control buttons in the sidebar.
func (s *liveShell) controls() []liveControl {
	var out []liveControl
	for _, wd := range descendants(s.sidebar()) {
		b, ok := wd.(*gtk.Button)
		if !ok || !underControls(b) || !b.Mapped() {
			continue
		}
		if r, ok := s.tryBounds(b); ok {
			out = append(out, liveControl{classes: b.CSSClasses(), enabled: b.Sensitive(), box: r})
		}
	}
	return out
}

// glyphContrast measures a control's glyph: the pixel of its icon square farthest in
// contrast from the sidebar fill must reach the 3:1 component minimum, enabled or not.
// It returns a description of the failure, or "".
func glyphContrast(c desktop.Capture, n swayNode, ctl liveControl, base style.RGB) string {
	pad := float64(style.TitleButton-style.IconSize) / 2
	r := uitest.CaptureRect(c, desktop.Rect{
		X: float64(n.x) + ctl.box.x + pad, Y: float64(n.y) + ctl.box.y + pad,
		W: ctl.box.w - 2*pad, H: ctl.box.h - 2*pad,
	})
	if r.Empty() {
		return fmt.Sprintf("window control %v has no pixels in the capture", ctl.classes)
	}
	bg := color.NRGBA{base.R, base.G, base.B, 255}
	best, at := 0.0, r.Min
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			p := c.Image.RGBAAt(x, y)
			if cr := uitest.ContrastRatio(color.NRGBA{p.R, p.G, p.B, 255}, bg); cr > best {
				best, at = cr, image.Pt(x, y)
			}
		}
	}
	if best < uitest.MinComponentContrast {
		p := c.Image.RGBAAt(at.X, at.Y)
		return fmt.Sprintf("window control %v (enabled %v) glyph peaks at %.2f:1 (%v at pixel %v) on %s, want >= %.1f:1",
			ctl.classes, ctl.enabled, best, p, at, base.Hex(), uitest.MinComponentContrast)
	}
	return ""
}

// appearances: the window follows the settings both ways, in pixels.
func (s *liveShell) appearances() {
	s.t.Helper()
	if s.w.theme.light {
		s.t.Fatalf("the desktop is dark and the window is light; appearance input %+v", s.w.theme.read())
	}
	s.checkPixels("shell-dark", style.Dark.Base, style.Dark.Panel, style.Dark.Hover)
	s.setDark(false)
	s.until("the light appearance", func() bool { return s.w.theme.light })
	s.checkPixels("shell-light", style.Light.Base, style.Light.Panel, style.Light.Hover)
}

// checkPixels captures the settled window and probes the sidebar, the panel, the panel's
// edges and the selected and unselected page buttons.
func (s *liveShell) checkPixels(scene string, base, panel, navSelected style.RGB) {
	s.t.Helper()
	n := s.sway()
	if !n.found {
		s.t.Fatal("the window is not in sway's tree")
	}
	root := s.w.shell.root
	h := float64(root.Height())
	panelX := float64(style.SidebarW)
	panelW := float64(root.Width()) - panelX - style.Space8
	sel := s.bounds(s.w.shell.nav[s.w.router.current])
	other := s.bounds(s.w.shell.nav[(s.w.router.current+1)%pageCount])
	probes := []struct {
		what string
		x, y float64
		want style.RGB
	}{
		{"sidebar below the pages", panelX / 2, h - style.Space16, base},
		{"last sidebar column", panelX - 1, h / 2, base},
		{"first panel column", panelX + 1, h / 2, panel},
		{"panel middle", panelX + panelW/2, h * 3 / 4, panel},
		{"gap above the panel", panelX + panelW/2, style.Space8 / 2, base},
		{"gap right of the panel", float64(root.Width()) - style.Space8/2, h / 2, base},
		{"selected page button", sel.x + 4, sel.y + sel.h/2, navSelected},
		{"other page button", other.x + 4, other.y + other.h/2, base},
	}
	controls := s.controls()
	check := func(c desktop.Capture) error {
		var bad []string
		for _, ctl := range controls {
			if msg := glyphContrast(c, n, ctl, base); msg != "" {
				bad = append(bad, msg)
			}
		}
		for _, p := range probes {
			at := desktop.Point{X: float64(n.x) + p.x, Y: float64(n.y) + p.y}
			px, err := uitest.CapturePixel(c, at)
			if err != nil {
				bad = append(bad, err.Error())
				continue
			}
			got := c.Image.RGBAAt(px.X, px.Y)
			want := color.RGBA{p.want.R, p.want.G, p.want.B, 255}
			if !uitest.Near(got, want, liveTol) {
				bad = append(bad, fmt.Sprintf("%s at %v is %v, want %v", p.what, at, got, want))
			}
		}
		if len(bad) > 0 {
			return errors.New(strings.Join(bad, "; "))
		}
		return nil
	}
	s.captureStable(scene, check)
}

// pressThenRelease: a press selects at once; the release that follows (and a click on the
// current page, and GTK turning it off) never leaves the current page unselected.
func (s *liveShell) pressThenRelease() {
	s.t.Helper()
	b := s.w.shell.nav[PageSettings]
	click := pressGesture(s.t, b)
	coreglib.BaseObject(click).Emit("pressed", int32(1), float64(8), float64(8))
	if s.w.router.current != PageSettings || !b.Active() {
		s.t.Fatalf("after press: current %v, settings active %v; want settings selected on press", s.w.router.current, b.Active())
	}
	s.requireSelected(PageSettings)
	coreglib.BaseObject(b).Emit("clicked") // the release
	s.iterate(100 * time.Millisecond)
	s.requireSelected(PageSettings)
	coreglib.BaseObject(b).Emit("clicked") // a whole click on the current page
	s.iterate(100 * time.Millisecond)
	s.requireSelected(PageSettings)
	b.SetActive(false)
	s.until("the current page button turned back on", b.Active)
	s.requireSelected(PageSettings)
	if p := s.pages[PageSettings]; p.builds != 1 || p.opens != 1 {
		s.t.Fatalf("settings after press and release: %+v, want built and opened once", p)
	}
}

// keyboard: arrows move focus between page buttons, Tab enters the page, and activating a
// different button from the keyboard selects it once, with the previous one off for good.
func (s *liveShell) keyboard() {
	s.t.Helper()
	nav := s.w.shell.nav
	nav[PageConversations].GrabFocus()
	s.w.win.ChildFocus(gtk.DirDown)
	s.requireFocus("settings after Down", nav[PageSettings])
	s.w.win.ChildFocus(gtk.DirDown)
	s.requireFocus("setup after Down", nav[PageSetup])

	// Space and Enter activate a button; GTK shows the press briefly, then clicks.
	if !nav[PageSetup].Activate() {
		s.t.Fatal("the setup button did not activate")
	}
	s.until("setup selected from the keyboard", func() bool { return s.w.router.current == PageSetup })
	s.iterate(150 * time.Millisecond) // any deferred reassert has run
	s.requireSelected(PageSetup)
	if p := s.pages[PageSetup]; p == nil || p.builds != 1 || p.opens != 1 {
		s.t.Fatalf("setup after keyboard activation: %+v, want built and opened once", p)
	}
	if p := s.pages[PageSettings]; p.opens != 1 {
		s.t.Fatalf("settings opened %d times, want 1: the selection bounced back", p.opens)
	}

	s.w.win.ChildFocus(gtk.DirTabForward)
	s.requireFocus("the setup page's button after Tab", s.pages[PageSetup].button)
	s.checkPixels("shell-setup", style.Light.Base, style.Light.Panel, style.Light.Hover)
}

// captureHides: a capture unmaps the window; a Present during the capture waits for its end;
// afterwards the window maps floating at the size it had, with no page reopened.
func (s *liveShell) captureHides() {
	s.t.Helper()
	before := s.sway()
	opens := s.pages[PageSetup].opens
	hidden := make(chan struct{})
	presented := make(chan struct{})
	var during swayNode
	done := s.offAsync(func(ctx context.Context) error {
		return s.coord.HideForCapture(ctx, func() error {
			close(hidden)
			select {
			case <-presented:
			case <-ctx.Done():
				return ctx.Err()
			}
			var err error
			during, err = querySway(ctx, s.env.SwaySock)
			return err
		})
	})
	s.until("the capture hid the window", func() bool {
		select {
		case <-hidden:
			return true
		default:
			return false
		}
	})
	if s.w.win.Visible() {
		s.t.Fatal("the window is visible inside a capture")
	}
	s.w.Present()
	s.iterate(150 * time.Millisecond)
	if s.w.win.Visible() {
		s.t.Fatal("Present mapped the window inside a capture")
	}
	close(presented)
	s.until("the capture finished", func() bool {
		select {
		case err := <-done:
			if err != nil {
				s.t.Fatalf("HideForCapture: %v", err)
			}
			return true
		default:
			return false
		}
	})
	if during.found {
		s.t.Fatalf("sway showed the window during the capture: %+v", during)
	}
	after := s.waitFloating("after a capture")
	if after.w != before.w || after.h != before.h {
		s.t.Errorf("after a capture the window is %dx%d, was %dx%d; %s", after.w, after.h, before.w, before.h, s.diag(after))
	}
	if got := s.pages[PageSetup].opens; got != opens {
		s.t.Fatalf("a capture reopened the page: %d opens, want %d", got, opens)
	}
}

// closeAndReopen: closing from the compositor's side hides; Present maps it floating again
// at the same size, on the same page, reopened once; Present while shown only raises.
func (s *liveShell) closeAndReopen() {
	s.t.Helper()
	before := s.sway()
	opens := s.pages[PageSetup].opens
	s.w.win.Close()
	s.until("the window hidden by close", func() bool { return !s.w.win.Visible() })
	s.untilSway("sway to drop the window", func(n swayNode) bool { return !n.found })
	s.iterate(150 * time.Millisecond)
	if s.w.win.Visible() {
		s.t.Fatal("the closed window came back on its own")
	}

	s.w.Present()
	after := s.waitFloating("reopened")
	if after.w != before.w || after.h != before.h {
		s.t.Errorf("reopened at %dx%d, was %dx%d; %s", after.w, after.h, before.w, before.h, s.diag(after))
	}
	if got := s.pages[PageSetup].opens; got != opens+1 {
		s.t.Fatalf("setup opened %d times after reopen, want %d", got, opens+1)
	}
	s.w.Present()
	s.w.Present()
	s.iterate(150 * time.Millisecond)
	if got := s.pages[PageSetup].opens; got != opens+1 {
		s.t.Fatalf("Present while shown reopened the page: %d opens", got)
	}
	s.waitFloating("raised")
}

// narrowAndResized: the user resizes the floating window small; the shell fits it with the
// sidebar intact, and the size survives a close and OpenSetup from another page.
func (s *liveShell) narrowAndResized() {
	s.t.Helper()
	const nw, nh = 520, 360
	s.swaymsg(fmt.Sprintf("[con_id=%d] resize set %d %d", s.sway().id, nw, nh))
	n := s.untilSway("the user resize", func(n swayNode) bool { return n.w == nw && n.h == nh })
	root := s.w.shell.root
	s.until("GTK at the resized size", func() bool { return root.Width() == nw && root.Height() == nh })
	if !s.checkBrandRow(fmt.Sprintf("at %dx%d", nw, nh), n) {
		s.captureStable("shell-resized", func(desktop.Capture) error { return nil })
	}
	panel := s.sidebar().NextSibling()
	if b := s.bounds(panel); b.w != nw-style.SidebarW-style.Space8 {
		s.t.Errorf("at %d wide the panel is %v, want %d; %s", nw, b.w, nw-style.SidebarW-style.Space8, s.diag(n))
	}

	coreglib.BaseObject(pressGesture(s.t, s.w.shell.nav[PageConversations])).Emit("pressed", int32(1), float64(8), float64(8))
	s.requireSelected(PageConversations)
	s.w.win.Close()
	s.until("hidden", func() bool { return !s.w.win.Visible() })
	opens := s.pages[PageSetup].opens
	s.w.OpenSetup()
	n = s.waitFloating("OpenSetup")
	if n.w != nw || n.h != nh {
		s.t.Errorf("OpenSetup mapped at %dx%d, want the user's %dx%d; %s", n.w, n.h, nw, nh, s.diag(n))
	}
	s.requireSelected(PageSetup)
	s.requireFocus("the setup button after OpenSetup", s.w.shell.nav[PageSetup])
	if got := s.pages[PageSetup].opens; got != opens+1 {
		s.t.Fatalf("OpenSetup opened setup %d times, want once", got-opens)
	}
	s.checkPixels("shell-narrow", style.Light.Base, style.Light.Panel, style.Light.Hover)
}

// closeReleases: Close closes every page once, unmaps for good and ignores everything after.
func (s *liveShell) closeReleases() {
	s.t.Helper()
	w := s.w
	w.Close()
	s.untilSway("sway to drop the closed window", func(n swayNode) bool { return !n.found })
	for id, p := range s.pages {
		if p.closes != 1 {
			s.t.Fatalf("the %v page closed %d times, want 1", PageID(id), p.closes)
		}
	}
	opens := [pageCount]int{}
	for id, p := range s.pages {
		opens[id] = p.opens
	}
	applied := len(s.pages[PageConversations].applied)
	w.Present()
	w.OpenSetup()
	w.Apply(core.Event{Kind: core.EvNotice, Text: "late"})
	w.Close()
	light := w.theme.light
	s.setDark(light) // a dark switch if it was light, a light one if it was dark
	done := s.offAsync(func(ctx context.Context) error { return s.coord.HideForCapture(ctx, nil) })
	s.until("a capture after Close", func() bool {
		select {
		case err := <-done:
			if err != nil {
				s.t.Fatalf("HideForCapture after Close: %v", err)
			}
			return true
		default:
			return false
		}
	})
	s.iterate(150 * time.Millisecond)
	if w.theme.light != light {
		s.t.Fatal("a settings change after Close still swapped the stylesheet")
	}
	for id, p := range s.pages {
		if p.opens != opens[id] || p.closes != 1 {
			s.t.Fatalf("the %v page was called after Close: %+v", PageID(id), p)
		}
	}
	if got := len(s.pages[PageConversations].applied); got != applied {
		s.t.Fatal("Apply after Close reached a page")
	}
	if n := s.sway(); n.found {
		s.t.Fatalf("sway shows the window after Close: %+v", n)
	}
}

// ---- GTK helpers ----

func (s *liveShell) sidebar() *gtk.Widget { return gtk.BaseWidget(s.w.shell.root.FirstChild()) }

type rect struct{ x, y, w, h float64 }

// bounds is a widget's box in the root's coordinates, which are the window geometry's.
func (s *liveShell) bounds(wd gtk.Widgetter) rect {
	s.t.Helper()
	r, ok := s.tryBounds(wd)
	if !ok {
		s.t.Fatalf("bounds of an unrealized %T", wd)
	}
	return r
}

// tryBounds is bounds for checks that report and go on.
func (s *liveShell) tryBounds(wd gtk.Widgetter) (rect, bool) {
	r, ok := gtk.BaseWidget(wd).ComputeBounds(s.w.shell.root)
	if !ok {
		return rect{}, false
	}
	return rect{float64(r.X()), float64(r.Y()), float64(r.Width()), float64(r.Height())}, true
}

// underControls reports whether w sits inside a GtkWindowControls.
func underControls(w gtk.Widgetter) bool {
	for p := gtk.BaseWidget(w).Parent(); p != nil; p = gtk.BaseWidget(p).Parent() {
		if _, ok := p.(*gtk.WindowControls); ok {
			return true
		}
	}
	return false
}

// descendants lists every widget under root, depth first.
func descendants(root gtk.Widgetter) []gtk.Widgetter {
	var out []gtk.Widgetter
	for c := gtk.BaseWidget(root).FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
		out = append(out, c)
		out = append(out, descendants(c)...)
	}
	return out
}

// pressGesture finds the shell's own press gesture on a page button by its name and
// phase. GtkButton carries a capture-phase click gesture of its own; emitting on that one
// would test GTK, not the shell.
func pressGesture(t *testing.T, b *gtk.ToggleButton) *gtk.GestureClick {
	t.Helper()
	var found []*gtk.GestureClick
	list := b.ObserveControllers()
	for i := uint(0); i < list.NItems(); i++ {
		obj := list.Item(i)
		if obj == nil {
			continue
		}
		if g, ok := obj.Cast().(*gtk.GestureClick); ok && g.Name() == navPressName && g.PropagationPhase() == gtk.PhaseCapture {
			found = append(found, g)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d capture-phase click gestures named %q on the page button, want 1", len(found), navPressName)
	}
	return found[0]
}

func (s *liveShell) requireSelected(id PageID) {
	s.t.Helper()
	if s.w.router.current != id {
		s.t.Fatalf("current page %v, want %v", s.w.router.current, id)
	}
	for i, b := range s.w.shell.nav {
		on := PageID(i) == id
		if b.Active() != on || b.HasCSSClass(style.ClassSelected) != on {
			s.t.Fatalf("%v button: active %v, selected class %v; want both %v (current %v)",
				PageID(i), b.Active(), b.HasCSSClass(style.ClassSelected), on, id)
		}
	}
}

func (s *liveShell) requireFocus(what string, want gtk.Widgetter) {
	s.t.Helper()
	got := s.w.win.Focus()
	if got == nil || coreglib.BaseObject(got).Native() != coreglib.BaseObject(want).Native() {
		s.t.Fatalf("focus is on %T, want %s", got, what)
	}
}

// ---- main loop ----

// until turns the main loop until done, failing past the budget.
func (s *liveShell) until(what string, done func() bool) {
	s.t.Helper()
	wake := coreglib.TimeoutAdd(20, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(liveBudget)
	for !done() {
		if time.Now().After(deadline) {
			s.t.Fatalf("%s: not within %v", what, liveBudget)
		}
		ctx.Iteration(true)
	}
}

// iterate turns the main loop for d, so queued idles and frames run.
func (s *liveShell) iterate(d time.Duration) {
	s.t.Helper()
	end := time.Now().Add(d)
	s.until("iterate", func() bool { return time.Now().After(end) })
}

// settle waits until the window painted twice after a redraw request.
func (s *liveShell) settle() {
	s.t.Helper()
	fc := gdk.BaseFrameClock(s.w.win.FrameClock())
	painted := 0
	h := fc.ConnectAfterPaint(func() {
		painted++
		if painted < 2 {
			s.w.win.QueueDraw()
		}
	})
	defer fc.HandlerDisconnect(h)
	s.w.win.QueueDraw()
	s.until("the window to paint", func() bool { return painted >= 2 })
}

// offAsync runs fn on a goroutine with a bounded context; the result arrives on the channel.
func (s *liveShell) offAsync(fn func(ctx context.Context) error) <-chan error {
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(s.t.Context(), offBudget)
	go func() {
		defer cancel()
		done <- fn(ctx)
	}()
	return done
}

// off runs fn off the GTK thread while the main loop turns.
func (s *liveShell) off(what string, fn func(ctx context.Context) error) {
	s.t.Helper()
	done := s.offAsync(fn)
	var err error
	s.until(what, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	})
	if err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

// captureStable grabs the focused output until two settled frames match and pass check,
// writes that frame as <scene>.<output>.png and fails past the budget.
func (s *liveShell) captureStable(scene string, check func(desktop.Capture) error) {
	s.t.Helper()
	deadline := time.Now().Add(liveBudget)
	var prev desktop.Capture
	for {
		s.settle()
		var c desktop.Capture
		s.off("capture "+scene, func(ctx context.Context) error {
			var err error
			c, err = (&wayland.Screen{}).Capture(ctx, s.env.Focus)
			return err
		})
		err := uitest.CheckFullSize(c)
		if err == nil {
			err = check(c)
		}
		if err == nil && prev.Image != nil {
			var n int
			if n, err = uitest.DiffPixels(prev.Image, c.Image, c.Image.Bounds(), 0); err == nil && n > 0 {
				err = fmt.Errorf("%d pixels still changing", n)
			}
		} else if err == nil {
			err = errors.New("waiting for a second matching frame")
		}
		if err == nil || time.Now().After(deadline) {
			dir := s.env.Dir
			s.off("write "+scene, func(context.Context) error { return uitest.WriteCapture(dir, scene, c) })
			if err != nil {
				s.t.Fatalf("scene %s: %v", scene, err)
			}
			return
		}
		prev = c
		if check(c) != nil || uitest.CheckFullSize(c) != nil {
			prev = desktop.Capture{}
		}
	}
}

// ---- appearance ----

// requireNeutralAppearance checks that this private session carries no explicit color
// scheme and no dark preference, so the theme name alone decides the appearance and the
// switches below exercise the window's real settings notifications.
func (s *liveShell) requireNeutralAppearance() {
	s.t.Helper()
	in := (&appearance{settings: s.settings}).read()
	explicit := in.hasScheme && (in.scheme == gtk.InterfaceColorSchemeDark || in.scheme == gtk.InterfaceColorSchemeLight)
	if explicit || in.preferDark {
		s.t.Fatalf("the private session is not theme-neutral: appearance input %+v (scheme %v); "+
			"want the color scheme default, unsupported or absent and no dark preference", in, in.scheme)
	}
}

// setDark switches the desktop theme between Adwaita-dark and Adwaita, which the window
// reads through gtk-theme-name while no color scheme is set (requireNeutralAppearance).
func (s *liveShell) setDark(dark bool) {
	s.t.Helper()
	name := "Adwaita"
	if dark {
		name += "-dark"
	}
	s.settings.SetObjectProperty(propThemeName, name)
	if got, _ := s.settings.ObjectProperty(propThemeName).(string); got != name {
		s.t.Fatalf("set %s to %q, reads back %q", propThemeName, name, got)
	}
}

// diag describes the window as GTK and sway see it, for a failure message.
func (s *liveShell) diag(n swayNode) string {
	dw, dh := s.w.win.DefaultSize()
	root := s.w.shell.root
	return fmt.Sprintf("sway %+v; gtk root %dx%d, default %dx%d, resizable %v, tick %d, last %+v, monitors %+v",
		n, root.Width(), root.Height(), dw, dh, s.w.win.Resizable(), s.w.tick, s.w.last,
		displayMonitors(s.w.win.Widget.Display()))
}

// ---- sway ----

// swayNode is the test window in sway's tree: whether it is there, its container id,
// whether it floats, and its content box in layout coordinates. others lists a bounded
// sample of the other windows, for a failure message when it is not found.
type swayNode struct {
	found, floating bool
	id              int
	x, y, w, h      int
	others          string
}

func (s *liveShell) sway() swayNode {
	s.t.Helper()
	var n swayNode
	s.off("sway's tree", func(ctx context.Context) error {
		var err error
		n, err = querySway(ctx, s.env.SwaySock)
		return err
	})
	return n
}

func (s *liveShell) untilSway(what string, ok func(swayNode) bool) swayNode {
	s.t.Helper()
	deadline := time.Now().Add(liveBudget)
	for {
		n := s.sway()
		if ok(n) {
			return n
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("%s: not within %v; last %+v; %s", what, liveBudget, n, s.diag(n))
		}
		s.iterate(50 * time.Millisecond)
	}
}

// waitFloating waits until GTK has the window mapped and sway shows it floating.
func (s *liveShell) waitFloating(what string) swayNode {
	s.t.Helper()
	s.until(what+": mapped", s.w.win.Mapped)
	n := s.untilSway(what+": floating in sway", func(n swayNode) bool { return n.found && n.w > 0 })
	if !n.floating {
		s.t.Fatalf("%s: sway tiles the window; %s", what, s.diag(n))
	}
	return n
}

func (s *liveShell) swaymsg(cmd string) {
	s.t.Helper()
	s.off("swaymsg "+cmd, func(ctx context.Context) error {
		_, err := runSwaymsg(ctx, s.env.SwaySock, cmd)
		return err
	})
}

func runSwaymsg(ctx context.Context, sock string, args ...string) ([]byte, error) {
	if sock == "" {
		return nil, errors.New("no SWAYSOCK of the private sway")
	}
	cmd := exec.CommandContext(ctx, "swaymsg", append([]string{"-s", sock}, args...)...)
	cmd.Env = append(os.Environ(), "SWAYSOCK="+sock)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("swaymsg %v: %w: %s", args, err, stderr.String())
	}
	return out, nil
}

type swayTreeNode struct {
	ID         int            `json:"id"`
	Type       string         `json:"type"`
	Name       string         `json:"name"`
	PID        int            `json:"pid"`
	AppID      string         `json:"app_id"`
	Rect       swayRect       `json:"rect"`
	WindowRect swayRect       `json:"window_rect"`
	Nodes      []swayTreeNode `json:"nodes"`
	Floating   []swayTreeNode `json:"floating_nodes"`
}

type swayRect struct{ X, Y, Width, Height int }

// maxOthers bounds the windows a not-found diagnostic lists.
const maxOthers = 8

// querySway finds this process's window in sway's tree by pid and exact title.
func querySway(ctx context.Context, sock string) (swayNode, error) {
	raw, err := runSwaymsg(ctx, sock, "-r", "-t", "get_tree")
	if err != nil {
		return swayNode{}, err
	}
	var root swayTreeNode
	if err := json.Unmarshal(raw, &root); err != nil {
		return swayNode{}, fmt.Errorf("read sway's tree: %w", err)
	}
	pid, title := os.Getpid(), copybook.Text(copybook.WindowTitle)
	var found []swayTreeNode
	var others []string
	views := 0
	var walk func(n swayTreeNode)
	walk = func(n swayTreeNode) {
		if n.PID == pid && n.Name == title {
			found = append(found, n)
		} else if n.PID > 0 {
			views++
			if len(others) < maxOthers {
				others = append(others, fmt.Sprintf("{id %d pid %d app_id %q name %q type %s}", n.ID, n.PID, n.AppID, n.Name, n.Type))
			}
		}
		for _, c := range n.Nodes {
			walk(c)
		}
		for _, c := range n.Floating {
			walk(c)
		}
	}
	walk(root)
	switch len(found) {
	case 0:
		return swayNode{others: fmt.Sprintf("no window of pid %d titled %q; %d other windows %v", pid, title, views, others)}, nil
	case 1:
	default:
		return swayNode{}, fmt.Errorf("sway has %d windows of pid %d titled %q, want one", len(found), pid, title)
	}
	n := found[0]
	return swayNode{
		found:    true,
		id:       n.ID,
		floating: n.Type == "floating_con",
		x:        n.Rect.X + n.WindowRect.X,
		y:        n.Rect.Y + n.WindowRect.Y,
		w:        n.WindowRect.Width,
		h:        n.WindowRect.Height,
	}, nil
}
