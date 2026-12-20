//go:build !windows

// Package layershell places GTK4 windows on wlr-layer-shell layers (overlay HUD, click-through
// annotation canvas) through gtk4-layer-shell. It must be the only cgo bridge to that library.
package layershell

/*
#cgo pkg-config: gtk4 gtk4-layer-shell-0
#include <gtk/gtk.h>
#include <gtk4-layer-shell.h>
#include <stdlib.h>

static int fz_supported(void) { return gtk_layer_is_supported(); }
static void fz_init(GtkWindow *w) { gtk_layer_init_for_window(w); }
static void fz_layer(GtkWindow *w, int l) { gtk_layer_set_layer(w, (GtkLayerShellLayer)l); }
static void fz_anchor(GtkWindow *w, int edge, int on) { gtk_layer_set_anchor(w, (GtkLayerShellEdge)edge, on); }
static void fz_margin(GtkWindow *w, int edge, int px) { gtk_layer_set_margin(w, (GtkLayerShellEdge)edge, px); }
static void fz_keyboard(GtkWindow *w, int mode) { gtk_layer_set_keyboard_mode(w, (GtkLayerShellKeyboardMode)mode); }
static void fz_exclusive(GtkWindow *w, int zone) { gtk_layer_set_exclusive_zone(w, zone); }
static void fz_namespace(GtkWindow *w, const char *ns) { gtk_layer_set_namespace(w, ns); }
static void fz_monitor(GtkWindow *w, GdkMonitor *m) { gtk_layer_set_monitor(w, m); }
*/
import "C"

import (
	"unsafe"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

// Layer is a layer-shell layer.
type Layer int

const (
	LayerBackground Layer = 0
	LayerBottom     Layer = 1
	LayerTop        Layer = 2
	LayerOverlay    Layer = 3
)

// Edge is a screen edge.
type Edge int

const (
	EdgeLeft   Edge = 0
	EdgeRight  Edge = 1
	EdgeTop    Edge = 2
	EdgeBottom Edge = 3
)

// Keyboard is the keyboard interactivity mode.
type Keyboard int

const (
	KeyboardNone      Keyboard = 0
	KeyboardExclusive Keyboard = 1
	KeyboardOnDemand  Keyboard = 2
)

// cptr converts a GObject address from gotk4 (a uintptr owned by C memory, never moved by Go).
func cptr(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

func ptr(w *gtk.Window) *C.GtkWindow { return (*C.GtkWindow)(cptr(coreglib.BaseObject(w).Native())) }

// Supported reports whether the compositor offers wlr-layer-shell.
func Supported() bool { return C.fz_supported() != 0 }

// Init turns w into a layer surface. Call before the window is first shown.
func Init(w *gtk.Window, namespace string) {
	C.fz_init(ptr(w))
	cs := C.CString(namespace)
	defer C.free(unsafe.Pointer(cs))
	C.fz_namespace(ptr(w), cs)
}

// SetLayer picks the layer.
func SetLayer(w *gtk.Window, l Layer) { C.fz_layer(ptr(w), C.int(l)) }

// Anchor anchors (or un-anchors) an edge.
func Anchor(w *gtk.Window, e Edge, on bool) {
	v := 0
	if on {
		v = 1
	}
	C.fz_anchor(ptr(w), C.int(e), C.int(v))
}

// Margin sets the margin from an anchored edge.
func Margin(w *gtk.Window, e Edge, px int) { C.fz_margin(ptr(w), C.int(e), C.int(px)) }

// SetKeyboard sets keyboard interactivity.
func SetKeyboard(w *gtk.Window, k Keyboard) { C.fz_keyboard(ptr(w), C.int(k)) }

// ExclusiveZone sets the exclusive zone (-1: ignore other surfaces' zones, 0: none).
func ExclusiveZone(w *gtk.Window, z int) { C.fz_exclusive(ptr(w), C.int(z)) }

// SetMonitor pins the surface to a monitor (nil = compositor's choice, usually the focused one).
func SetMonitor(w *gtk.Window, m *gdk.Monitor) {
	if m == nil {
		C.fz_monitor(ptr(w), nil)
		return
	}
	C.fz_monitor(ptr(w), (*C.GdkMonitor)(cptr(coreglib.BaseObject(m).Native())))
}
