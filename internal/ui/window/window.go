//go:build linux

// Package window is fazai's main window: a normal GTK toplevel with a sidebar of pages
// (conversations, settings, setup) beside a raised content panel. It builds pages lazily
// from factories the host supplies and never imports them. The window follows the
// desktop's light or dark appearance and takes part in capture hiding like every other
// fazai surface.
package window

import (
	"errors"
	"fmt"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/capture/pointergtk"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// releaseFrames is how many frames the window keeps its fixed size after a map: the frame
// that commits the first buffer, then one more, so the compositor has made its floating
// decision against min = max size before the constraint goes.
const releaseFrames = 2

// Window is the main window. Every method runs on the GTK main thread. It is created
// hidden; Present shows it. Closing it from the compositor only hides it; Close destroys
// it for good.
type Window struct {
	win     *gtk.Window
	shell   *shell
	router  *router
	theme   *appearance
	surface *capture.Surface
	pointer *pointergtk.Participant

	raise  bool        // the next map was asked for by the user: present and raise
	last   monitorSize // the size at the last unmap; zero before the first map
	tick   uint        // the tick callback that releases the fixed size, or 0
	closed bool
}

// New builds the window, hidden, with its stylesheet installed and its capture
// registration in place before it can ever map. No page is built until shown.
func New(app *gtk.Application, coord *capture.Coordinator, pages Factories) (*Window, error) {
	if app == nil {
		return nil, errors.New("window: GTK application is required")
	}
	if coord == nil {
		return nil, errors.New("window: capture coordinator is required")
	}
	w := &Window{}
	r, err := newRouter(pages, w.attach, w.selected)
	if err != nil {
		return nil, err
	}
	w.router = r
	w.shell = newShell(w.navigate)

	w.win = gtk.NewWindow()
	w.win.SetApplication(app)
	w.win.SetTitle(copybook.Text(copybook.WindowTitle))
	w.win.AddCSSClass(style.WindowClass)
	// An invisible titlebar keeps client-side decorations (shadow, resize edges) without a
	// title bar: the sidebar's brand row is the drag handle and holds the window controls.
	titlebar := gtk.NewBox(gtk.OrientationHorizontal, 0)
	titlebar.SetVisible(false)
	w.win.SetTitlebar(titlebar)
	w.win.SetChild(w.shell.root)
	// Closing hides: the coordinator must keep the intent, or a capture would restore it.
	w.win.ConnectCloseRequest(func() bool {
		w.hide()
		return true
	})

	display := w.win.Widget.Display()
	if display == nil {
		display = gdk.DisplayGetDefault()
	}
	theme, err := newAppearance(display)
	if err != nil {
		w.win.Destroy()
		return nil, err
	}
	w.theme = theme

	surface, err := coord.RegisterSurface(w.setMapped)
	if err != nil {
		w.theme.close()
		w.win.Destroy()
		return nil, fmt.Errorf("window: register capture surface: %w", err)
	}
	w.surface = surface
	pointer, err := pointergtk.NewParticipant(w.win, w.surface, w.restoreInputRegion)
	if err != nil {
		w.surface.Unregister()
		w.theme.close()
		w.win.Destroy()
		return nil, fmt.Errorf("window: register pointer participant: %w", err)
	}
	w.pointer = pointer
	return w, nil
}

// Present shows the window and raises it. The first time it shows Conversations; after
// that the page last shown. A capture in progress delays the map until it ends.
func (w *Window) Present() {
	if w.closed {
		return
	}
	fresh := !w.router.shown
	w.router.show()
	if fresh {
		w.focusNav()
	}
	w.raise = true
	w.surface.SetVisible(true)
}

// OpenSetup shows the Setup page and presents the window.
func (w *Window) OpenSetup() {
	if w.closed {
		return
	}
	w.router.navigate(PageSetup)
	w.focusNav()
	w.Present()
}

// Apply hands a controller event to every page built so far. It builds none.
func (w *Window) Apply(ev core.Event) {
	if w.closed {
		return
	}
	w.router.apply(ev)
}

// Close destroys the window for good: the capture coordinator forgets it, every built page
// closes, the stylesheet and settings watchers go. Later calls to any method do nothing.
func (w *Window) Close() {
	if w.closed {
		return
	}
	w.closed = true
	w.shell.closed = true
	if w.pointer != nil {
		w.pointer.Close()
		w.pointer = nil
	}
	w.surface.Unregister()
	w.router.close()
	w.theme.close()
	if w.tick != 0 {
		w.win.RemoveTickCallback(w.tick)
		w.tick = 0
	}
	w.win.Destroy()
}

// hide is the close request: the window unmaps and stays built.
func (w *Window) hide() {
	if w.closed {
		return
	}
	w.raise = false
	w.router.hide()
	w.surface.SetVisible(false)
}

// navigate is a page button's press or keyboard activation.
func (w *Window) navigate(id PageID) {
	if w.closed {
		return
	}
	w.router.navigate(id)
}

func (w *Window) attach(_ PageID, p Page) { w.shell.attach(p.Root()) }

func (w *Window) selected(id PageID) { w.shell.selectPage(id, w.router.built[id].Root()) }

// focusNav puts keyboard focus on the current page's button, so the window opens with
// focus somewhere useful and never on the window controls.
func (w *Window) focusNav() {
	if id := w.router.current; id.valid() {
		w.win.SetFocus(w.shell.nav[id])
	}
}

// setMapped is the capture participant: the coordinator calls it on the main loop with the
// visibility to apply, false for as long as a capture runs. A map the user asked for
// presents and raises; a map that restores the window after a capture only maps it, so a
// screenshot never moves keyboard focus.
func (w *Window) setMapped(visible bool) {
	if w.closed {
		return
	}
	if !visible {
		if w.win.Visible() {
			w.last = monitorSize{w.shell.root.Width(), w.shell.root.Height()}
			w.win.SetVisible(false)
		}
		return
	}
	raise := w.raise
	w.raise = false
	if w.win.Visible() {
		if raise {
			w.win.Present()
		}
		return
	}
	w.fixSize()
	if raise {
		w.win.Present()
	} else {
		w.win.SetVisible(true)
	}
}

// fixSize pins the size for a map from hidden: a fixed size (min = max) makes tiling
// compositors (niri, sway) map the window floating, also when it maps again after a
// capture or a close, which are new maps to the compositor. The size is the one the window
// had, so a user's resize survives. The constraint goes a couple of frames after the map,
// so the user can resize it again.
func (w *Window) fixSize() {
	if w.tick != 0 {
		w.win.RemoveTickCallback(w.tick)
		w.tick = 0
	}
	width, height := fitSize(w.last, displayMonitors(w.win.Widget.Display()))
	w.win.SetDefaultSize(width, height)
	// The request pins the size even if GTK sizes a non-resizable window by its content.
	w.shell.root.SetSizeRequest(width, height)
	w.win.SetResizable(false)
	frames := 0
	w.tick = w.win.AddTickCallback(func(gtk.Widgetter, gdk.FrameClocker) bool {
		frames++
		if frames < releaseFrames {
			return true
		}
		w.tick = 0
		w.shell.root.SetSizeRequest(-1, -1)
		w.win.SetResizable(true)
		return false
	})
}
