//go:build !windows

// Package pagetest is the shared harness for the live tests of the window pages
// (conversations, settings, setup). It shows one page inside a simulated window on the
// private headless sway of internal/ui/testdata/live-outputs.sh, turns the GTK main loop
// with bounded waits, swaps page CSS and captures settled, full-size frames.
//
// A page's TestLive* calls New before any GTK use, builds the page on the same goroutine
// with w.Post as its main-loop dispatch, then hands its root to Show:
//
//	w := pagetest.New(t, style.WindowClass)
//	p := setup.New(ctrl, w.Post)
//	w.Show(p.Root(), style.WindowCSS(false), style.ClassPanel)
//	w.Until("health shown", func() bool { ... })
//	c := w.Capture("setup-healthy")
//
// GTK runs only on the test's locked OS thread; screen captures, output queries and PNG
// writes run on goroutines with bounded contexts while the main loop turns. It never opens
// a window outside the private compositor and injects no input.
package pagetest

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/gtkcss"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	waitBudget = 10 * time.Second // one wait on the main loop, captures included
	offBudget  = 8 * time.Second  // one off-thread output query, capture or PNG write
	wakeMS     = 20               // a blocking iteration needs a source sure to fire
	settled    = 2                // painted frames after a change before it counts as drawn
	liveScale  = 2                // pages are reviewed at 2x
)

var className = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// Window is one page shown in a simulated fazai window. Its methods run on the test's
// goroutine (the GTK thread), except Post.
type Window struct {
	t       *testing.T
	env     uitest.OutputEnv
	out     desktop.Output // the focused output the window fills
	class   string         // the window's root class
	display *gdk.Display
	app     *gtk.Application
	screen  *wayland.Screen
	gate    *gate

	win    *gtk.Window
	side   *gtk.Box
	marker *gtk.CSSProvider
	page   *gtk.CSSProvider
}

// New opts in to the live run, requires the private live-outputs.sh session with a
// scale-2 focused output whose layout the compositor confirms, then starts GTK on the
// test's goroutine, locked to its OS thread until cleanup. rootClass goes on the window
// (style.WindowClass). Everything New and Show create is torn down by t.Cleanup.
func New(t *testing.T, rootClass string) *Window {
	t.Helper()
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	out := env.Layout[env.Focus]
	if out.Scale != liveScale {
		t.Fatalf("focused output %s is @%v, pages are reviewed @%d", env.Focus, out.Scale, liveScale)
	}
	if !className.MatchString(rootClass) {
		t.Fatalf("root class %q is not a plain CSS class name", rootClass)
	}
	screen := &wayland.Screen{}
	// GTK is not up yet, so this thread may block on the compositor, within a bound.
	ctx, cancel := context.WithTimeout(t.Context(), offBudget)
	outs, err := screen.Outputs(ctx)
	cancel()
	if err != nil {
		t.Fatalf("list the private compositor's outputs: %v", err)
	}
	if err := env.CheckOutputs(outs, env.Names()); err != nil {
		t.Fatalf("compositor layout: %v", err)
	}

	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread) // cleanups run last-in first-out: after close
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	cssCanary(t)
	w := &Window{
		t: t, env: env, out: out, class: rootClass, display: gdk.DisplayGetDefault(), screen: screen,
		gate: &gate{idle: func(fn func()) { coreglib.IdleAdd(fn) }},
	}
	t.Cleanup(w.close)
	w.app = gtk.NewApplication("dev.fazai.PageLiveTest", gio.ApplicationNonUnique)
	ctx, cancel = context.WithTimeout(t.Context(), offBudget)
	defer cancel()
	if err := w.app.Register(ctx); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	return w
}

// cssCanary is a standing regression for the parsing-error double free that gtkcss.Load
// avoids (gotk4 freeing a GError GTK only lends): every page live test loads a broken
// stylesheet first, which must come back as gtkcss.ErrParse instead of aborting the test
// binary, and a valid one, which must load clean. Neither provider is installed.
func cssCanary(t *testing.T) {
	t.Helper()
	if _, err := gtkcss.Load(".pagetest-canary { background: not-a-color; }"); !errors.Is(err, gtkcss.ErrParse) {
		t.Fatalf("broken canary CSS: got %v, want gtkcss.ErrParse", err)
	}
	if _, err := gtkcss.Load(".pagetest-canary { background: rgb(1, 2, 3); }"); err != nil {
		t.Fatalf("valid canary CSS: %v", err)
	}
}

// Post is the page's main-loop dispatch: safe from any goroutine, fn runs later on the
// GTK thread. After cleanup it returns false and fn never runs, also when it was queued
// before.
func (w *Window) Post(fn func()) bool { return w.gate.post(fn) }

// Show places root in the window: a sidebar spacer style.SidebarW wide filled with the
// test marker, then a panel carrying panelClass (style.ClassPanel) that expands over the
// rest, root inside it. It loads css as the page CSS before the first frame, maps the
// window and waits until sway has tiled it over the whole output sway reports focused (the
// harness's), on a scale-2 monitor, with the sidebar at its width, and drawn. It does not
// require the window to be active. Show is called once.
func (w *Window) Show(root gtk.Widgetter, css, panelClass string) {
	w.t.Helper()
	if w.win != nil {
		w.t.Fatal("Show called twice")
	}
	if root == nil {
		w.t.Fatal("Show of a nil root")
	}
	if !className.MatchString(panelClass) {
		w.t.Fatalf("panel class %q is not a plain CSS class name", panelClass)
	}
	m, err := gtkcss.Load(fmt.Sprintf(".%s .pagetest-sidebar { background: rgb(%d, %d, %d); }",
		w.class, marker.R, marker.G, marker.B))
	if err != nil {
		w.t.Fatalf("sidebar marker CSS: %v", err)
	}
	// Above the page CSS: only this harness's own class is styled, so nothing else moves.
	gtk.StyleContextAddProviderForDisplay(w.display, m, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION+1)
	w.marker = m
	w.Style(css)

	w.side = gtk.NewBox(gtk.OrientationVertical, 0)
	w.side.AddCSSClass("pagetest-sidebar")
	w.side.SetSizeRequest(style.SidebarW, -1)
	w.side.SetVExpand(true)
	panel := gtk.NewBox(gtk.OrientationVertical, 0)
	panel.AddCSSClass(panelClass)
	panel.SetHExpand(true)
	panel.SetVExpand(true)
	panel.Append(root)
	row := gtk.NewBox(gtk.OrientationHorizontal, 0)
	row.Append(w.side)
	row.Append(panel)

	w.win = gtk.NewWindow()
	w.win.SetApplication(w.app)
	// Undecorated: no client-side titlebar or shadow; the page brings its own header.
	w.win.SetDecorated(false)
	w.win.AddCSSClass(w.class)
	w.win.SetChild(row)
	w.win.Present()

	var state string
	w.until("the window tiled over "+w.out.Name, func() bool {
		state = w.placement()
		return state == ""
	}, func() string { return state })
	w.checkFocusedOutput()
	w.Settle()
}

// placement reports what keeps the window from being in place, or "" once it is. Window
// activation is not checked here: keyboard focus belongs to the window's own tests, and
// the focused output is asked of sway (checkFocusedOutput).
func (w *Window) placement() string {
	if !w.win.Mapped() {
		return "not mapped"
	}
	n := w.win.Widget.Native()
	if n == nil {
		return "no native surface"
	}
	mon := w.display.MonitorAtSurface(n.Surface())
	if mon == nil {
		return "on no monitor"
	}
	g := mon.Geometry()
	l := w.out.Logical
	if mon.Connector() != w.out.Name || mon.ScaleFactor() != liveScale ||
		float64(g.X()) != l.X || float64(g.Y()) != l.Y || float64(g.Width()) != l.W || float64(g.Height()) != l.H {
		return fmt.Sprintf("on %s %d,%d %dx%d @%d, want %s %+v @%d", mon.Connector(), g.X(), g.Y(), g.Width(),
			g.Height(), mon.ScaleFactor(), w.out.Name, l, liveScale)
	}
	if float64(w.win.Width()) != l.W || float64(w.win.Height()) != l.H {
		return fmt.Sprintf("window is %dx%d, want %gx%g", w.win.Width(), w.win.Height(), l.W, l.H)
	}
	if w.side.Width() != style.SidebarW || float64(w.side.Height()) != l.H {
		return fmt.Sprintf("sidebar is %dx%d, want %dx%g", w.side.Width(), w.side.Height(), style.SidebarW, l.H)
	}
	return ""
}

// Style replaces the page CSS (a theme switch) and, once shown, waits until it is drawn.
// A CSS parse error fails the test and keeps the previous CSS.
func (w *Window) Style(css string) {
	w.t.Helper()
	if err := w.style(css); err != nil {
		w.t.Fatalf("page CSS: %v", err)
	}
}

func (w *Window) style(css string) error {
	p, err := gtkcss.Load(css)
	if err != nil {
		return err
	}
	gtk.StyleContextAddProviderForDisplay(w.display, p, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	if w.page != nil {
		gtk.StyleContextRemoveProviderForDisplay(w.display, w.page)
	}
	w.page = p
	if w.win != nil {
		w.Settle()
	}
	return nil
}

// Until turns the main loop until done reports true, failing the test after the wait
// budget. done runs on the GTK thread between iterations.
func (w *Window) Until(what string, done func() bool) {
	w.t.Helper()
	w.until(what, done, nil)
}

// until is Until with diag's report added to a timeout.
func (w *Window) until(what string, done func() bool, diag func() string) {
	w.t.Helper()
	wake := coreglib.TimeoutAdd(wakeMS, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(waitBudget)
	for !done() {
		if time.Now().After(deadline) {
			if diag != nil {
				w.t.Fatalf("%s: not within %v; %s", what, waitBudget, diag())
			}
			w.t.Fatalf("%s: not within %v", what, waitBudget)
		}
		ctx.Iteration(true)
	}
}

// Settle is a frame barrier: it asks for a redraw and waits until the window has painted
// twice since, so every change made before the call is laid out and drawn.
func (w *Window) Settle() {
	w.t.Helper()
	if w.win == nil || !w.win.Mapped() {
		w.t.Fatal("Settle before the window is shown")
	}
	fc := gdk.BaseFrameClock(w.win.FrameClock())
	painted := 0
	h := fc.ConnectAfterPaint(func() {
		painted++
		if painted < settled && w.win != nil {
			w.win.QueueDraw()
		}
	})
	defer fc.HandlerDisconnect(h)
	w.win.QueueDraw()
	w.until("the window to paint", func() bool { return painted >= settled }, func() string {
		return fmt.Sprintf("%d of %d frames painted", painted, settled)
	})
}

// off runs fn on a goroutine with a bounded context while the main loop turns.
func (w *Window) off(what string, fn func(ctx context.Context) error) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), offBudget)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	var err error
	w.Until(what, func() bool {
		select {
		case err = <-done:
			return true
		default:
			return false
		}
	})
	if err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
}

// close tears down everything New and Show made. It runs on the GTK thread as a cleanup.
func (w *Window) close() {
	w.gate.close()
	if w.win != nil {
		w.win.Destroy()
		w.win = nil
	}
	for _, p := range []*gtk.CSSProvider{w.page, w.marker} {
		if p != nil {
			gtk.StyleContextRemoveProviderForDisplay(w.display, p)
		}
	}
	w.page, w.marker = nil, nil
}
