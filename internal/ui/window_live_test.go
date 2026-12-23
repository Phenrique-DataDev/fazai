//go:build linux

package ui

// Live proof of the main window as the daemon hosts it: real App.Run, the real GTK window with
// its real pages, a test controller holding synthetic history and settings (no agent), real
// wayland.Screen captures at full size, and the compositor's own JSON for what it maps. The
// same scenario runs on the private three-output sway of live-outputs.sh (TestLiveWindow) and
// on the private nested niri of live-niri.sh (TestLiveNiriWindow, window_niri_test.go); only
// the compositor queries differ (winManager).
//
// Everything the user could do goes through public surfaces: App.Show as ctl show sends it,
// App.Overlay, controller events, the compositor closing the window, and the widgets' own
// gestures and activation run on the GTK thread through the App's dispatcher. No input
// reaches any desktop, and nothing in production exists for this test.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

const (
	// winMissing is the failure of a Show("window") after which the compositor maps no
	// window of this process with the window's title.
	winMissing = "no fazai window mapped"

	// winRawMax bounds the compositor JSON a failure quotes.
	winRawMax = 8 << 10

	winConv      = "win-live"
	winTitleA    = "Rename the quarterly report on the desktop"
	winTitleB    = "Find the train times to Porto for Saturday"
	winHexDetail = "Hex isn't running on this test desktop"

	// The gesture names the window shell and the settings page give their own press
	// gestures (window.navPressName, settings.selectOnPress): emitting on them runs the
	// app's handlers, not GTK's own button gesture.
	winNavPress     = "fazai-nav-press"
	winSegmentPress = "fazai-select-on-press"

	winPoll = 50 * time.Millisecond
)

// TestLiveWindow runs the window scenario on the private headless sway of
// internal/ui/testdata/live-outputs.sh (window mode): three outputs, the focused one at 2x.
func TestLiveWindow(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	runLiveWindow(t, env, winSway{sock: env.SwaySock})
}

// winInfo is one toplevel as the compositor reports it.
type winInfo struct {
	id       int64
	appID    string
	title    string
	pid      int
	floating bool
	focused  bool
}

func (i winInfo) String() string {
	return fmt.Sprintf("{id %d app %q title %q pid %d floating %v focused %v}", i.id, i.appID, i.title, i.pid, i.floating, i.focused)
}

// winManager is what the scenario asks the compositor: every toplevel it maps (with the JSON it
// answered, for failure messages), and to close one the way its own close binding would (the
// client gets a close request).
type winManager interface {
	name() string
	windows(ctx context.Context) ([]winInfo, []byte, error)
	close(ctx context.Context, id int64) error
}

// liveWindow drives one App. It embeds the overlay proof's capture helpers (full-size grabs of
// every output, settled waits, fixtures, exports), so both proofs judge frames the same way.
type liveWindow struct {
	*liveOverlay
	wm   winManager
	wctl *winCtl
	pid  int

	native uintptr // the main window's GObject, once found; same object for the whole run
	bg     frames

	// The display's gtk-overlay-scrolling before the test turned it off. GTK thread, then
	// read after a fence.
	scrollPrev     bool
	scrollSaved    bool
	scrollRestored bool
}

const propOverlayScrolling = "gtk-overlay-scrolling"

// setOverlayScrolling sets the display's gtk-overlay-scrolling and reads it back, remembering
// the value it replaced the first time. GTK thread only.
func (w *liveWindow) setOverlayScrolling(on bool) error {
	gs := gtk.SettingsGetDefault()
	if gs == nil {
		return errors.New("no GTK settings for the default display")
	}
	if !w.scrollSaved {
		prev, ok := gs.ObjectProperty(propOverlayScrolling).(bool)
		if !ok {
			return fmt.Errorf("%s is not a boolean", propOverlayScrolling)
		}
		w.scrollPrev, w.scrollSaved = prev, true
	}
	gs.SetObjectProperty(propOverlayScrolling, on)
	if got, ok := gs.ObjectProperty(propOverlayScrolling).(bool); !ok || got != on {
		return fmt.Errorf("%s reads %v after setting %v", propOverlayScrolling, gs.ObjectProperty(propOverlayScrolling), on)
	}
	return nil
}

// restoreOverlayScrolling puts back the value setOverlayScrolling replaced. GTK thread only.
func (w *liveWindow) restoreOverlayScrolling() error {
	if !w.scrollSaved || w.scrollRestored {
		return nil
	}
	if err := w.setOverlayScrolling(w.scrollPrev); err != nil {
		return err
	}
	w.scrollRestored = true
	return nil
}

func runLiveWindow(t *testing.T, env uitest.OutputEnv, wm winManager) {
	ctl := newWinCtl()
	app := NewApp()
	w := &liveWindow{
		liveOverlay: &liveOverlay{t: t, env: env, screen: &wayland.Screen{}, app: app, ctl: ctl.testController, want: env.Names()},
		wm:          wm,
		wctl:        ctl,
		pid:         os.Getpid(),
	}
	out, ok := env.Layout[env.Focus]
	if !ok {
		t.Fatalf("focused output %s is not in the layout %v", env.Focus, env.Names())
	}
	w.focus = out
	w.outputs()

	// Overlay scrollbars show on a scroll and fade out later, so the same page could be
	// captured with or without one. Plain scrollbars are static: queued before Show, this
	// runs at activation ahead of it, before any page exists. Only scrolled windows change;
	// the HUD keeps its animations.
	scrolling := make(chan error, 1)
	if !app.dispatch.Post(func() { scrolling <- w.setOverlayScrolling(false) }) {
		t.Fatal("the dispatcher is closed before Run")
	}
	// ctl show window before the GTK loop runs: buffered until activation.
	app.Show("window")
	stop := startTestApp(t, app, ctl, true)
	t.Cleanup(func() {
		// Until the end of the test drops the fixtures, the GTK thread owns them and the
		// scrolling flags; restoreOverlayScrolling checks those flags there.
		if !w.dropped {
			if err := w.onMain("destroy fixtures", w.dropFixtures); err != nil {
				t.Errorf("cleanup: %v", err)
			}
			if err := w.onMain("restore overlay scrolling", w.restoreOverlayScrolling); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		}
	})
	w.barrier("activation")
	select {
	case err := <-scrolling:
		if err != nil {
			t.Fatalf("turning overlay scrolling off: %v", err)
		}
	default:
		t.Fatal("turning overlay scrolling off did not run at activation")
	}

	first := w.mapped(`Show("window") before Run`, 0)
	w.sameToplevel(`Show("window") before Run`, true)
	w.showWhileShown(first)
	w.closeHides("close after the first map", first)

	w.bg = w.winBackground()
	conv := w.reopenConversations(first)
	set := w.settingsPage(conv)
	hudTop, noHUD := w.edgeBottomToTop(set)
	w.overlayOff(hudTop)
	all, cur := w.allThreeHidden(noHUD)
	w.closeAndReopen(cur, all)

	w.gtkDo("restore overlay scrolling", w.restoreOverlayScrolling)
	if err := w.onMain("destroy fixtures", w.dropFixtures); err != nil {
		t.Fatal(err)
	}
	w.dropped = true
	if err := stop(); err != nil {
		t.Fatalf("App.Run: %v", err)
	}
	if n := ctl.unsubscribed.Load(); n != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", n)
	}
}

// --- steps --------------------------------------------------------------------------------------

// showWhileShown: a second ctl show on a shown window maps nothing new; the compositor keeps
// the same window, floating and focused, and GTK the same toplevel.
func (w *liveWindow) showWhileShown(cur winInfo) {
	w.t.Helper()
	w.app.Show("window")
	w.barrier(`Show("window") while shown`)
	deadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(deadline) {
		mine, _, raw := w.ours()
		if len(mine) != 1 || mine[0].id != cur.id || !mine[0].floating || !mine[0].focused {
			w.t.Fatalf(`Show("window") while shown: %s has %v, want only %v unchanged; JSON: %s`, w.wm.name(), mine, cur, winClip(raw))
		}
		time.Sleep(winPoll)
	}
	w.sameToplevel(`Show("window") while shown`, true)
}

// closeHides closes the window from the compositor: it unmaps and GTK keeps it, hidden; the
// daemon keeps running (the dispatcher still runs work on the GTK thread).
func (w *liveWindow) closeHides(what string, cur winInfo) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), ovBudget)
	err := w.wm.close(ctx, cur.id)
	cancel()
	if err != nil {
		w.t.Fatalf("%s: %v", what, err)
	}
	w.untilWM(what+": the window unmapped", func(ws []winInfo) bool { return len(ws) == 0 })
	w.sameToplevel(what, false)
	w.barrier(what + ": the daemon still runs")
}

// winBackground maps the synthetic desktop with nothing of fazai showing and waits for it on
// every output. It is the reference every hidden frame must equal exactly.
func (w *liveWindow) winBackground() frames {
	w.t.Helper()
	if err := w.onMain("add fixtures", w.addFixtures); err != nil {
		w.t.Fatal(err)
	}
	return w.waitFrames("background", func(fr frames) string {
		var bad []string
		for _, n := range w.want {
			c := fr[n]
			r := c.Output.Logical
			for _, s := range []struct {
				fy   float64
				want color.RGBA
			}{{bgSplit / 2, bgLight}, {(1 + bgSplit) / 2, bgDark}} {
				p, err := uitest.CapturePixel(c, desktop.Point{X: r.X + r.W/2, Y: r.Y + r.H*s.fy})
				if err != nil {
					bad = append(bad, err.Error())
				} else if got := c.Image.RGBAAt(p.X, p.Y); !uitest.Near(got, s.want, 2) {
					bad = append(bad, fmt.Sprintf("%s at %v is %v, want %v", n, p, got, s.want))
				}
			}
		}
		return strings.Join(bad, "; ")
	})
}

// reopenConversations: ctl show maps the same toplevel again, floating and focused, on
// Conversations with the controller's history in it.
func (w *liveWindow) reopenConversations(prev winInfo) frames {
	w.t.Helper()
	w.app.Show("window")
	w.mapped(`Show("window") after close`, prev.id)
	w.sameToplevel(`Show("window") after close`, true)
	w.requireNav("reopened", 0)
	w.waitPage("Conversations", []string{winTitleA, winTitleB},
		[]string{copybook.Text(copybook.SettingsOverlay), copybook.Text(copybook.SetupIntro)})
	fr := w.waitFrames("conversations", w.onlyFocus(w.bg, "the window"))
	w.scene("window-conversations", w.focusOnly(fr))
	return fr
}

// settingsPage navigates by the sidebar's own press gesture: the page shows the saved overlay
// and HUD edge.
func (w *liveWindow) settingsPage(conv frames) frames {
	w.t.Helper()
	w.pressNav(1)
	w.requireNav("Settings", 1)
	w.waitPage("Settings", []string{copybook.Text(copybook.SettingsOverlay), copybook.Text(copybook.SettingsHUDEdge), winHexDetail},
		[]string{winTitleA, winTitleB, copybook.Text(copybook.SetupIntro)})
	w.requireSettingsShown("saved settings", true, "bottom")
	w.scrollSettingsToEnd()
	return w.held("settings", func(fr frames) string {
		if diffFrames(fr, conv, []string{w.focus.Name}) == "" {
			return "the window still shows Conversations"
		}
		return w.onlyFocus(w.bg, "the window")(fr)
	})
}

// held waits like waitFrames, then requires the frame to stay exactly the same for a whole
// style.Morph.Duration: two equal captures can fall within a HUD morph, a frame held that long
// cannot. A change restarts the wait, bounded.
func (w *liveWindow) held(what string, check func(frames) string) frames {
	w.t.Helper()
	deadline := time.Now().Add(3 * ovBudget)
	for {
		fr := w.waitFrames(what, check)
		end := time.Now().Add(style.Morph.Duration)
		d := ""
		for d == "" && time.Now().Before(end) {
			time.Sleep(ovPoll)
			d = diffFrames(fr, w.captureAll(), w.want)
		}
		if d == "" {
			return fr
		}
		if time.Now().After(deadline) {
			w.scene(winSceneName("stuck-"+what), fr)
			w.t.Fatalf("%s: never held still for %v: %s", what, style.Morph.Duration, d)
		}
	}
}

// untilEqual polls captures until one equals ref exactly on every output and returns it with
// "". Past the budget it returns the last capture and what differs, and exports ref and that
// capture as <scene>-want and <scene>-got.
func (w *liveWindow) untilEqual(what string, ref frames, scene string) (frames, string) {
	w.t.Helper()
	deadline := time.Now().Add(ovBudget)
	for {
		cur := w.captureAll()
		d := diffFrames(cur, ref, w.want)
		if d == "" {
			return cur, ""
		}
		if time.Now().After(deadline) {
			w.scene(scene+"-want", ref)
			w.scene(scene+"-got", cur)
			return cur, fmt.Sprintf("%s: %s", what, d)
		}
		time.Sleep(ovPoll)
	}
}

// scrollSettingsToEnd scrolls the Settings controls to their end, as the user would to reach
// the screen group, and waits until the overlay switch and both edge segments are in view.
// The header with Save sits outside that scroller and stays in view.
func (w *liveWindow) scrollSettingsToEnd() {
	w.t.Helper()
	w.gtkDo("scroll Settings to the end", func() error {
		win, err := w.mainWindow()
		if err != nil {
			return err
		}
		sc, err := winSettingsScroller(win)
		if err != nil {
			return err
		}
		adj := sc.VAdjustment()
		adj.SetValue(adj.Upper() - adj.PageSize())
		return nil
	})
	w.untilGTK("Settings controls in view", func(win *gtk.Window) string {
		sc, err := winSettingsScroller(win)
		if err != nil {
			return err.Error()
		}
		sw, err := winOverlaySwitch(win)
		if err != nil {
			return err.Error()
		}
		top, err := winSegment(win, copybook.SettingsEdgeTop)
		if err != nil {
			return err.Error()
		}
		bottom, err := winSegment(win, copybook.SettingsEdgeBottom)
		if err != nil {
			return err.Error()
		}
		for _, c := range []struct {
			name string
			wd   gtk.Widgetter
		}{{"overlay switch", sw}, {"Top", top}, {"Bottom", bottom}} {
			if bad := winInView(c.name, c.wd, sc); bad != "" {
				return bad
			}
		}
		save, err := winSaveButton(win)
		if err != nil {
			return err.Error()
		}
		return winInView("Save", save, win)
	})
}

// winSettingsScroller is the scrolled window holding the overlay switch: the controls' own.
func winSettingsScroller(win *gtk.Window) (*gtk.ScrolledWindow, error) {
	sw, err := winOverlaySwitch(win)
	if err != nil {
		return nil, err
	}
	for p := gtk.BaseWidget(sw).Parent(); p != nil; p = gtk.BaseWidget(p).Parent() {
		if sc, ok := p.(*gtk.ScrolledWindow); ok {
			return sc, nil
		}
	}
	return nil, errors.New("the overlay switch is in no scrolled window")
}

// winInView reports, or "", whether wd lies wholly inside the box of view.
func winInView(name string, wd, view gtk.Widgetter) string {
	r, ok := gtk.BaseWidget(wd).ComputeBounds(view)
	if !ok {
		return name + " has no bounds"
	}
	vw, vh := float32(gtk.BaseWidget(view).Width()), float32(gtk.BaseWidget(view).Height())
	if r.X() < 0 || r.Y() < 0 || r.X()+r.Width() > vw || r.Y()+r.Height() > vh || r.Width() <= 0 || r.Height() <= 0 {
		return fmt.Sprintf("%s at %v,%v %vx%v is not inside the %vx%v view", name, r.X(), r.Y(), r.Width(), r.Height(), vw, vh)
	}
	return ""
}

// edgeBottomToTop: the paused HUD shows at the saved bottom edge; choosing Top in Settings and
// saving moves the live HUD to the top. It returns the settled frame with the HUD at the top
// and the same frame without the HUD.
func (w *liveWindow) edgeBottomToTop(set frames) (hudTop, noHUD frames) {
	w.t.Helper()
	w.ctl.Publish(core.Event{Kind: core.EvState, Conversation: winConv, Turn: 1, State: core.StatePaused, Text: "You moved the mouse"})
	bottom := w.held("paused HUD at the bottom", w.changedIn(set, false))
	box := w.hudBox("bottom HUD", bottom, set, false)
	w.t.Logf("paused HUD at the bottom: %v px", box)

	w.pressSegment(copybook.SettingsEdgeTop)
	w.save("HUD edge top")
	w.requireSaved(1, true, "top")
	w.requireSettingsShown("after saving top", true, "top")
	hudTop = w.held("HUD moved to the top", func(fr frames) string {
		if diffFrames(fr, bottom, []string{w.focus.Name}) == "" {
			return "nothing moved"
		}
		return w.onlyFocus(w.bg, "the window and HUD")(fr)
	})

	// Without the HUD the same page must differ from hudTop only in the top half.
	w.ctl.Publish(core.Event{Kind: core.EvState, Conversation: winConv, Turn: 1, State: core.StateIdle})
	noHUD = w.held("HUD hidden at idle", func(fr frames) string {
		if diffFrames(fr, hudTop, []string{w.focus.Name}) == "" {
			return "the HUD is still up"
		}
		return w.onlyFocus(w.bg, "the window")(fr)
	})
	box = w.hudBox("top HUD", hudTop, noHUD, true)
	w.t.Logf("paused HUD at the top: %v px", box)
	w.ctl.Publish(core.Event{Kind: core.EvState, Conversation: winConv, Turn: 2, State: core.StatePaused, Text: "You moved the mouse"})
	// The same paused HUD at the same edge must draw the same frame again, exactly.
	again, d := w.untilEqual("paused HUD at the top again", hudTop, "window-top")
	if d != "" {
		w.t.Errorf("the paused HUD at the top drew differently the second time: %s", d)
	}
	w.scene("window-settings", w.focusOnly(again))
	return again, noHUD
}

// overlayOff: turning markers and annotations off in Settings and saving makes Annotate
// report the overlay off, and capture hiding still hides the HUD and the window exactly.
func (w *liveWindow) overlayOff(hudTop frames) {
	w.t.Helper()
	w.toggleOverlay(false)
	w.save("overlay off")
	w.requireSaved(2, false, "top")
	w.requireSettingsShown("after saving overlay off", false, "top")
	w.barrier("settings applied")
	if id := w.app.Overlay().Annotate(core.Annotation{Kind: core.AnnRect, Rect: w.annRect(), Color: "accent"}); id != "" {
		w.t.Errorf("Annotate with the overlay off returned %q, want \"\"", id)
	}
	pre := w.held("overlay off saved", func(fr frames) string {
		if diffFrames(fr, hudTop, []string{w.focus.Name}) == "" {
			return "the switch did not change"
		}
		return w.onlyFocus(w.bg, "the window and HUD")(fr)
	})
	w.hideExactly("overlay off", "", pre)

	w.toggleOverlay(true)
	w.save("overlay on")
	w.requireSaved(3, true, "top")
	w.requireSettingsShown("after saving overlay on", true, "top")
}

// allThreeHidden: on Setup with its live health, the paused HUD at the top and an annotation,
// a capture sees exactly the bare desktop, and afterwards each of the three shows again.
func (w *liveWindow) allThreeHidden(settingsNoHUD frames) (all frames, cur winInfo) {
	w.t.Helper()
	w.ctl.Publish(core.Event{Kind: core.EvState, Conversation: winConv, Turn: 2, State: core.StateIdle})
	if _, d := w.untilEqual("HUD hidden before Setup", settingsNoHUD, "window-settings-nohud"); d != "" {
		w.t.Fatalf("the Settings page without the HUD did not come back exactly: %s", d)
	}
	w.pressNav(2)
	w.requireNav("Setup", 2)
	w.waitPage("Setup", []string{copybook.Text(copybook.SetupIntro), copybook.Text(copybook.SetupCheckClaude), winHexDetail},
		[]string{winTitleA, copybook.Text(copybook.SettingsOverlay)})
	setup := w.held("setup", func(fr frames) string {
		if diffFrames(fr, settingsNoHUD, []string{w.focus.Name}) == "" {
			return "the window still shows Settings"
		}
		return w.onlyFocus(w.bg, "the window")(fr)
	})
	w.scene("window-setup", w.focusOnly(setup))
	winBox := w.changeBox("the window on Setup", setup, w.bg)

	w.ctl.Publish(core.Event{Kind: core.EvState, Conversation: winConv, Turn: 3, State: core.StatePaused, Text: "You moved the mouse"})
	hud := w.held("paused HUD over Setup", w.changedIn(setup, true))
	hudBox := w.hudBox("HUD over Setup", hud, setup, true)

	ann := w.annRect()
	if id := w.app.Overlay().Annotate(core.Annotation{Kind: core.AnnRect, Rect: ann, Color: "accent"}); id == "" {
		w.t.Fatal("Annotate with the overlay back on returned \"\"")
	}
	annProbe := desktop.Rect{X: ann.X - 12, Y: ann.Y - 12, W: ann.W + 24, H: ann.H + 24}
	all = w.held("HUD, window and annotation", func(fr frames) string {
		if n, err := region(fr[w.focus.Name], hud[w.focus.Name], annProbe); err != nil {
			return err.Error()
		} else if n < minChanged {
			return fmt.Sprintf("the annotation changed %d pixels", n)
		}
		return w.onlyFocus(w.bg, "fazai")(fr)
	})
	w.scene("window-all", w.focusOnly(all))
	w.positives("before the capture", all, setup, hud, w.bg, winBox, hudBox, annProbe)

	cur = w.hideExactly("HUD, window and annotation", "window-hidden", all)
	restored := w.captureAll()
	w.positives("after the capture", restored, setup, hud, w.bg, winBox, hudBox, annProbe)
	return all, cur
}

// closeAndReopen: closing hides the window and leaves the HUD and the annotation; ctl show
// reopens the same toplevel on the page last shown, floating and focused.
func (w *liveWindow) closeAndReopen(cur winInfo, all frames) {
	w.t.Helper()
	w.closeHides("close with the HUD and annotation up", cur)
	w.held("closed", func(fr frames) string {
		if diffFrames(fr, all, []string{w.focus.Name}) == "" {
			return "the window still shows"
		}
		if diffFrames(fr, w.bg, []string{w.focus.Name}) == "" {
			return "the HUD and the annotation went with the window"
		}
		return ""
	})
	w.app.Show("window")
	w.mapped(`Show("window") after the last close`, cur.id)
	w.sameToplevel(`Show("window") after the last close`, true)
	w.requireNav("reopened on Setup", 2)
	w.waitPage("Setup after reopening", []string{copybook.Text(copybook.SetupIntro), winHexDetail}, []string{winTitleA})
	if _, d := w.untilEqual("reopened with the HUD and annotation", all, "window-reopened"); d != "" {
		w.t.Fatalf("the reopened frame differs from the one before closing: %s", d)
	}
}

// --- checks ------------------------------------------------------------------------------------

// hideExactly runs one capture with everything in pre showing: inside fn every output is the
// bare background and the compositor maps no fazai window; afterwards the frame is pre again
// and the window is mapped, floating and focused; it returns that window. scene, unless "",
// exports the hidden frame.
func (w *liveWindow) hideExactly(what, scene string, pre frames) winInfo {
	w.t.Helper()
	if diffFrames(pre, w.bg, []string{w.focus.Name}) == "" {
		w.t.Fatalf("%s: nothing of fazai shows before the capture", what)
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), 2*ovBudget)
	defer cancel()
	var inside frames
	err := w.app.Overlay().HideForCapture(ctx, func() error {
		fr, err := w.hidden(ctx, w.bg, w.want)
		inside = fr
		if err != nil {
			return err
		}
		ws, _, err := w.wm.windows(ctx)
		if err != nil {
			return err
		}
		if mine := w.filter(ws); len(mine) != 0 {
			return fmt.Errorf("the compositor maps %v during the capture", mine)
		}
		return nil
	})
	if inside != nil && scene != "" {
		w.scene(scene, w.focusOnly(inside))
	}
	if err != nil {
		w.t.Fatalf("%s: HideForCapture: %v", what, err)
	}
	if _, d := w.untilEqual(what+": restored", pre, "window-restored"); d != "" {
		w.t.Fatalf("%s: the restored frame differs from the one before the capture: %s", what, d)
	}
	return w.mapped(what+": restored", 0)
}

// positives checks a frame for each of the three: the window against the bare desktop, the HUD
// against the window alone, the annotation against the window and HUD.
func (w *liveWindow) positives(when string, fr, window, withHUD, bg frames, winBox, hudBox image.Rectangle, annProbe desktop.Rect) {
	w.t.Helper()
	c := fr[w.focus.Name]
	if n, err := uitest.DiffPixels(c.Image, bg[w.focus.Name].Image, winBox, 0); err != nil || n < winBox.Dx()*winBox.Dy()/4 {
		w.t.Errorf("%s: the window changed %d of %v pixels over the desktop (%v)", when, n, winBox, err)
	}
	if n, err := uitest.DiffPixels(c.Image, window[w.focus.Name].Image, hudBox, 0); err != nil || n < minChanged {
		w.t.Errorf("%s: the HUD changed %d pixels in %v over the window (%v)", when, n, hudBox, err)
	}
	if n, err := region(c, withHUD[w.focus.Name], annProbe); err != nil || n < minChanged {
		w.t.Errorf("%s: the annotation changed %d pixels in %+v (%v)", when, n, annProbe, err)
	}
}

// onlyFocus requires the focused output to differ from ref and every other output to equal it.
func (w *liveWindow) onlyFocus(ref frames, what string) func(frames) string {
	return func(fr frames) string {
		if diffFrames(fr, ref, []string{w.focus.Name}) == "" {
			return what + " is not on " + w.focus.Name
		}
		return diffFrames(fr, ref, w.others())
	}
}

// changedIn waits for a change on the focused output confined to one half: the top or the
// bottom. The other half and the other outputs stay exactly as in ref.
func (w *liveWindow) changedIn(ref frames, top bool) func(frames) string {
	return func(fr frames) string {
		c, r := fr[w.focus.Name], ref[w.focus.Name]
		changed, ok := diffBounds(c.Image, r.Image)
		if !ok {
			return "nothing changed"
		}
		if half := w.half(c, top); !changed.In(half) {
			return fmt.Sprintf("the change %v is not within the %s half %v", changed, halfName(top), half)
		}
		return diffFrames(fr, ref, w.others())
	}
}

// hudBox is the bounds of what the HUD changed on the focused output, which must lie in the
// half of its edge.
func (w *liveWindow) hudBox(what string, with, without frames, top bool) image.Rectangle {
	w.t.Helper()
	box := w.changeBox(what, with, without)
	if half := w.half(with[w.focus.Name], top); !box.In(half) {
		w.t.Fatalf("%s: %v is not within the %s half %v", what, box, halfName(top), half)
	}
	return box
}

func (w *liveWindow) changeBox(what string, a, b frames) image.Rectangle {
	w.t.Helper()
	box, ok := diffBounds(a[w.focus.Name].Image, b[w.focus.Name].Image)
	if !ok {
		w.t.Fatalf("%s: nothing differs", what)
	}
	return box
}

func (w *liveWindow) half(c desktop.Capture, top bool) image.Rectangle {
	b := c.Image.Bounds()
	mid := b.Min.Y + b.Dy()/2
	if top {
		return image.Rect(b.Min.X, b.Min.Y, b.Max.X, mid)
	}
	return image.Rect(b.Min.X, mid, b.Max.X, b.Max.Y)
}

func halfName(top bool) string {
	if top {
		return "top"
	}
	return "bottom"
}

// annRect is a box in the lower left of the focused output: clear of the top HUD.
func (w *liveWindow) annRect() desktop.Rect {
	lo := w.focus.Logical
	return desktop.Rect{X: lo.X + lo.W*0.06, Y: lo.Y + lo.H*0.70, W: lo.W * 0.22, H: lo.H * 0.14}
}

func (w *liveWindow) others() []string {
	var out []string
	for _, n := range w.want {
		if n != w.focus.Name {
			out = append(out, n)
		}
	}
	return out
}

// focusOnly keeps the focused output's frame for export: the window, HUD and annotation are
// all there, and the other outputs are checked equal to the background instead.
func (w *liveWindow) focusOnly(fr frames) frames {
	return frames{w.focus.Name: fr[w.focus.Name]}
}

// --- compositor --------------------------------------------------------------------------------

// filter keeps this process's toplevels titled as the main window. The app id is checked
// apart (mapped), so a wrong one fails as such and not as a missing window.
func (w *liveWindow) filter(ws []winInfo) []winInfo {
	title := copybook.Text(copybook.WindowTitle)
	var out []winInfo
	for _, i := range ws {
		if i.pid == w.pid && i.title == title {
			out = append(out, i)
		}
	}
	return out
}

// ours returns this process's main windows, and every toplevel with the compositor's JSON for
// failure messages.
func (w *liveWindow) ours() (mine, all []winInfo, raw []byte) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), ovBudget)
	defer cancel()
	all, raw, err := w.wm.windows(ctx)
	if err != nil {
		w.t.Fatalf("%s windows: %v", w.wm.name(), err)
	}
	return w.filter(all), all, raw
}

func (w *liveWindow) untilWM(what string, ok func([]winInfo) bool) []winInfo {
	w.t.Helper()
	deadline := time.Now().Add(ovBudget)
	for {
		mine, all, raw := w.ours()
		if ok(mine) {
			return mine
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%s: not within %v; %s has %v of all toplevels %v; JSON: %s", what, ovBudget, w.wm.name(), mine, all, winClip(raw))
		}
		time.Sleep(winPoll)
	}
}

// mapped waits until the compositor maps exactly one window of this process titled as the main
// window, floating and focused, other than prev (0: any), and returns it. The app id is logged
// and checked by winAppIDOK.
func (w *liveWindow) mapped(what string, prev int64) winInfo {
	w.t.Helper()
	deadline := time.Now().Add(ovBudget)
	for {
		mine, all, raw := w.ours()
		if len(mine) == 1 && mine[0].id != prev && mine[0].floating && mine[0].focused && winAppIDOK(mine[0].appID) {
			w.t.Logf("%s: %s maps %v", what, w.wm.name(), mine[0])
			return mine[0]
		}
		if time.Now().After(deadline) {
			if len(mine) == 0 {
				w.t.Fatalf("%s: %s in %s within %v (pid %d, title %q); toplevels %v; JSON: %s",
					what, winMissing, w.wm.name(), ovBudget, w.pid, copybook.Text(copybook.WindowTitle), all, winClip(raw))
			}
			w.t.Fatalf("%s: %s has %v, want one window with app id %q or %q, floating and focused (not id %d); JSON: %s",
				what, w.wm.name(), mine, appID, filepath.Base(os.Args[0]), prev, winClip(raw))
		}
		time.Sleep(winPoll)
	}
}

// winAppIDOK accepts the app id a fazai toplevel can carry: none reported, the application id,
// or the program's name. In the private test sessions both compositors were seen reporting the
// test binary's name (window.test on sway, ui.test on niri) rather than the application id, so
// that name is accepted too. The pid and the title still identify the window exactly.
func winAppIDOK(id string) bool {
	return id == "" || id == appID || id == filepath.Base(os.Args[0])
}

// winSceneName makes a step's description a capture name: lower-case letters, digits and
// dashes, as the harnesses export them.
func winSceneName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// winClip bounds compositor JSON quoted in a failure.
func winClip(raw []byte) string {
	if len(raw) > winRawMax {
		return string(raw[:winRawMax]) + fmt.Sprintf("… (%d bytes)", len(raw))
	}
	return string(raw)
}

// --- GTK thread -------------------------------------------------------------------------------

// gtkDo runs fn on the GTK thread through the App's dispatcher and waits for it, bounded.
func (w *liveWindow) gtkDo(what string, fn func() error) {
	w.t.Helper()
	done := make(chan error, 1)
	if !w.app.dispatch.Post(func() { done <- fn() }) {
		w.t.Fatalf("%s: the dispatcher is closed", what)
	}
	select {
	case err := <-done:
		if err != nil {
			w.t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(ovBudget):
		w.t.Fatalf("%s: the GTK loop did not run it within %v", what, ovBudget)
	}
}

// barrier returns once the dispatcher has run everything queued before it on the GTK thread:
// GTK is up and earlier Show calls have run. It hides nothing, so the window keeps its map.
func (w *liveWindow) barrier(what string) {
	w.t.Helper()
	w.gtkDo(what, func() error { return nil })
}

// mainWindow is the app's one main window. GTK thread only.
func (w *liveWindow) mainWindow() (*gtk.Window, error) {
	if w.app.gtkApp == nil {
		return nil, errors.New("no GTK application")
	}
	var found []*gtk.Window
	for _, win := range w.app.gtkApp.Windows() {
		if win.HasCSSClass(style.WindowClass) {
			found = append(found, win)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%d windows with class %s in the application, want 1", len(found), style.WindowClass)
	}
	return found[0], nil
}

// sameToplevel requires the one main window, the same GObject for the whole run, shown or not.
func (w *liveWindow) sameToplevel(what string, visible bool) {
	w.t.Helper()
	w.gtkDo(what+": the GTK window", func() error {
		win, err := w.mainWindow()
		if err != nil {
			return err
		}
		native := coreglib.BaseObject(win).Native()
		if w.native == 0 {
			w.native = native
		} else if native != w.native {
			return fmt.Errorf("a new toplevel %#x replaced %#x", native, w.native)
		}
		if win.Visible() != visible {
			return fmt.Errorf("window visible %v, want %v", win.Visible(), visible)
		}
		return nil
	})
}

// untilGTK polls check on the GTK thread until it returns "".
func (w *liveWindow) untilGTK(what string, check func(win *gtk.Window) string) {
	w.t.Helper()
	deadline := time.Now().Add(ovBudget)
	for {
		var bad string
		w.gtkDo(what, func() error {
			win, err := w.mainWindow()
			if err != nil {
				return err
			}
			bad = check(win)
			return nil
		})
		if bad == "" {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%s: not within %v: %s", what, ovBudget, bad)
		}
		time.Sleep(winPoll)
	}
}

// waitPage waits until the window's mapped labels hold every want and none of absent: the page
// shown is the one asked for, with its live content.
func (w *liveWindow) waitPage(what string, want, absent []string) {
	w.t.Helper()
	w.untilGTK(what+" page", func(win *gtk.Window) string {
		texts := winMappedTexts(win)
		var bad []string
		for _, s := range want {
			if !winHasText(texts, s) {
				bad = append(bad, fmt.Sprintf("no %q", s))
			}
		}
		for _, s := range absent {
			if winHasText(texts, s) {
				bad = append(bad, fmt.Sprintf("%q still shows", s))
			}
		}
		return strings.Join(bad, "; ")
	})
}

// navButtons are the sidebar's page buttons, in sidebar order.
func winNavButtons(win *gtk.Window) ([]*gtk.ToggleButton, error) {
	var out []*gtk.ToggleButton
	for _, d := range winDescendants(win) {
		if b, ok := d.(*gtk.ToggleButton); ok && b.HasCSSClass(style.ClassNav) {
			out = append(out, b)
		}
	}
	if len(out) != 3 {
		return nil, fmt.Errorf("%d page buttons, want 3", len(out))
	}
	return out, nil
}

// pressNav presses page button i with the shell's own press gesture.
func (w *liveWindow) pressNav(i int) {
	w.t.Helper()
	w.gtkDo(fmt.Sprintf("press page button %d", i), func() error {
		win, err := w.mainWindow()
		if err != nil {
			return err
		}
		nav, err := winNavButtons(win)
		if err != nil {
			return err
		}
		g, err := winPressGesture(nav[i], winNavPress)
		if err != nil {
			return err
		}
		coreglib.BaseObject(g).Emit("pressed", int32(1), float64(8), float64(8))
		return nil
	})
}

// requireNav: page button i alone is on and marked selected.
func (w *liveWindow) requireNav(what string, i int) {
	w.t.Helper()
	w.untilGTK(what+": page button", func(win *gtk.Window) string {
		nav, err := winNavButtons(win)
		if err != nil {
			return err.Error()
		}
		for j, b := range nav {
			on := j == i
			if b.Active() != on || b.HasCSSClass(style.ClassSelected) != on {
				return fmt.Sprintf("button %d active %v selected %v, want %v", j, b.Active(), b.HasCSSClass(style.ClassSelected), on)
			}
		}
		return ""
	})
}

// overlaySwitch is the switch in the Settings row titled SettingsOverlay.
func winOverlaySwitch(win *gtk.Window) (*gtk.Switch, error) {
	title := copybook.Text(copybook.SettingsOverlay)
	var found []*gtk.Switch
	for _, d := range winDescendants(win) {
		row, ok := d.(*gtk.Box)
		if !ok || !row.HasCSSClass(style.ClassRow) || !winHasText(winTexts(row), title) {
			continue
		}
		for _, c := range winDescendants(row) {
			if s, ok := c.(*gtk.Switch); ok {
				found = append(found, s)
			}
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%d switches in the %q row, want 1", len(found), title)
	}
	return found[0], nil
}

// winSegment is the segment button labelled key.
func winSegment(win *gtk.Window, key copybook.Key) (*gtk.ToggleButton, error) {
	text := copybook.Text(key)
	var found []*gtk.ToggleButton
	for _, d := range winDescendants(win) {
		if b, ok := d.(*gtk.ToggleButton); ok && b.HasCSSClass(style.ClassSegment) && winHasExact(winTexts(b), text) {
			found = append(found, b)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%d segments labelled %q, want 1", len(found), text)
	}
	return found[0], nil
}

// requireSettingsShown: the Settings page shows overlay and edge as given.
func (w *liveWindow) requireSettingsShown(what string, overlay bool, edge core.HUDEdge) {
	w.t.Helper()
	w.untilGTK(what+": settings controls", func(win *gtk.Window) string {
		s, err := winOverlaySwitch(win)
		if err != nil {
			return err.Error()
		}
		top, err := winSegment(win, copybook.SettingsEdgeTop)
		if err != nil {
			return err.Error()
		}
		bottom, err := winSegment(win, copybook.SettingsEdgeBottom)
		if err != nil {
			return err.Error()
		}
		if s.Active() != overlay || top.Active() != (edge == "top") || bottom.Active() != (edge == "bottom") {
			return fmt.Sprintf("overlay %v top %v bottom %v, want overlay %v edge %s", s.Active(), top.Active(), bottom.Active(), overlay, edge)
		}
		return ""
	})
}

// pressSegment presses a segment with the page's own select-on-press gesture.
func (w *liveWindow) pressSegment(key copybook.Key) {
	w.t.Helper()
	w.gtkDo("press "+string(key), func() error {
		win, err := w.mainWindow()
		if err != nil {
			return err
		}
		b, err := winSegment(win, key)
		if err != nil {
			return err
		}
		g, err := winPressGesture(b, winSegmentPress)
		if err != nil {
			return err
		}
		coreglib.BaseObject(g).Emit("pressed", int32(1), float64(8), float64(8))
		return nil
	})
}

// toggleOverlay activates the overlay switch, as Space on it would, until it is on.
func (w *liveWindow) toggleOverlay(on bool) {
	w.t.Helper()
	w.gtkDo(fmt.Sprintf("overlay switch to %v", on), func() error {
		win, err := w.mainWindow()
		if err != nil {
			return err
		}
		s, err := winOverlaySwitch(win)
		if err != nil {
			return err
		}
		if s.Active() == on {
			return fmt.Errorf("the switch is already %v", on)
		}
		if !s.Activate() {
			return errors.New("the switch did not activate")
		}
		return nil
	})
	w.untilGTK(fmt.Sprintf("overlay switch %v", on), func(win *gtk.Window) string {
		s, err := winOverlaySwitch(win)
		if err != nil {
			return err.Error()
		}
		if s.Active() != on {
			return fmt.Sprintf("the switch is %v, want %v", s.Active(), on)
		}
		return ""
	})
}

// save activates the page's Save button, which must be enabled.
func (w *liveWindow) save(what string) {
	w.t.Helper()
	w.gtkDo("save "+what, func() error {
		win, err := w.mainWindow()
		if err != nil {
			return err
		}
		b, err := winSaveButton(win)
		if err != nil {
			return err
		}
		if !b.IsSensitive() {
			return errors.New("save is disabled: the edit did not reach the form")
		}
		if !b.Activate() {
			return errors.New("save did not activate")
		}
		return nil
	})
}

// requireSaved: the controller gets its nth save, bounded (a button's activation clicks it a
// moment later), then holds exactly n, the last with overlay and edge as given and every other
// field as first seeded.
func (w *liveWindow) requireSaved(n int, overlay bool, edge core.HUDEdge) {
	w.t.Helper()
	deadline := time.Now().Add(ovBudget)
	saves := w.wctl.saved()
	for len(saves) < n && time.Now().Before(deadline) {
		time.Sleep(winPoll)
		saves = w.wctl.saved()
	}
	w.barrier(fmt.Sprintf("after save %d", n))
	saves = w.wctl.saved()
	if len(saves) != n {
		w.t.Fatalf("%d saves, want %d: %+v", len(saves), n, saves)
	}
	want := w.wctl.seed
	want.ShowOverlay, want.HUDEdge = overlay, edge
	if got := saves[n-1]; got != want {
		w.t.Fatalf("save %d = %+v, want %+v", n, got, want)
	}
}

// winSaveButton is the Settings header's Save: a button made with its label
// (gtk.NewButtonWithLabel in settings/page.go), so Button.Label reads it.
func winSaveButton(win *gtk.Window) (*gtk.Button, error) {
	text := copybook.Text(copybook.SettingsSave)
	var found []*gtk.Button
	for _, d := range winDescendants(win) {
		if b, ok := d.(*gtk.Button); ok && b.Label() == text {
			found = append(found, b)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%d %q buttons, want 1", len(found), text)
	}
	return found[0], nil
}

func winPressGesture(b *gtk.ToggleButton, name string) (*gtk.GestureClick, error) {
	var found []*gtk.GestureClick
	list := b.ObserveControllers()
	for i := uint(0); i < list.NItems(); i++ {
		obj := list.Item(i)
		if obj == nil {
			continue
		}
		if g, ok := obj.Cast().(*gtk.GestureClick); ok && g.Name() == name && g.PropagationPhase() == gtk.PhaseCapture {
			found = append(found, g)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("%d capture-phase press gestures named %q, want 1", len(found), name)
	}
	return found[0], nil
}

func winDescendants(root gtk.Widgetter) []gtk.Widgetter {
	var out []gtk.Widgetter
	for c := gtk.BaseWidget(root).FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
		out = append(out, c)
		out = append(out, winDescendants(c)...)
	}
	return out
}

// winTexts lists the text of every label under root.
func winTexts(root gtk.Widgetter) []string {
	var out []string
	for _, d := range winDescendants(root) {
		if l, ok := d.(*gtk.Label); ok {
			out = append(out, l.Text())
		}
	}
	return out
}

// winMappedTexts lists the text of every mapped label: what the page shown can display.
func winMappedTexts(root gtk.Widgetter) []string {
	var out []string
	for _, d := range winDescendants(root) {
		if l, ok := d.(*gtk.Label); ok && l.Mapped() {
			out = append(out, l.Text())
		}
	}
	return out
}

func winHasText(texts []string, s string) bool {
	for _, t := range texts {
		if strings.Contains(t, s) {
			return true
		}
	}
	return false
}

func winHasExact(texts []string, s string) bool {
	for _, t := range texts {
		if t == s {
			return true
		}
	}
	return false
}

// --- controller -------------------------------------------------------------------------------

// winCtl is the test controller with synthetic history and settings that saves in memory and
// records each save. Nothing runs an agent.
type winCtl struct {
	*testController

	seed    core.Settings
	history []core.Conversation

	mu    sync.Mutex
	set   core.Settings
	saves []core.Settings
}

func newWinCtl() *winCtl {
	seed := core.DefaultSettings()
	seed.ShowOverlay = true
	seed.HUDEdge = "bottom" // saved by the user; the default is top
	now := time.Now()
	conv := func(id, title, reply string, age time.Duration) core.Conversation {
		at := now.Add(-age)
		return core.Conversation{ID: id, Title: title, Started: at, Updated: at, Messages: []core.Message{
			{Role: core.RoleUser, Text: title, At: at},
			{Role: core.RoleStep, Step: &core.Step{ID: id + "-s1", Tool: "screenshot", Title: "Looking at the screen", Status: core.StepOK}},
			{Role: core.RoleAssistant, Text: reply, At: at},
		}}
	}
	return &winCtl{
		testController: newTestController(core.Status{
			State:        core.StateIdle,
			Conversation: core.Conversation{ID: winConv},
			Settings:     seed,
			Health:       core.Health{Hex: winHexDetail},
		}),
		seed: seed,
		set:  seed,
		history: []core.Conversation{
			conv("win-a", winTitleA, "Renamed it to Q3 report.", 2*time.Hour),
			conv("win-b", winTitleB, "The 9:12 train arrives at 12:05.", 26*time.Hour),
		},
	}
}

func (c *winCtl) Status() core.Status {
	st := c.testController.Status()
	c.mu.Lock()
	st.Settings = c.set
	c.mu.Unlock()
	return st
}

func (c *winCtl) Settings() core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.set
}

func (c *winCtl) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set = s
	c.saves = append(c.saves, s)
	return nil
}

func (c *winCtl) saved() []core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]core.Settings(nil), c.saves...)
}

func (c *winCtl) Conversations() ([]core.ConversationInfo, error) {
	var out []core.ConversationInfo
	for _, cv := range c.history {
		out = append(out, core.ConversationInfo{ID: cv.ID, Title: cv.Title, Started: cv.Started, Updated: cv.Updated, Turns: 1})
	}
	return out, nil
}

func (c *winCtl) LoadConversation(id string) (core.Conversation, error) {
	for _, cv := range c.history {
		if cv.ID == id {
			return cv, nil
		}
	}
	return core.Conversation{}, fmt.Errorf("no conversation %q", id)
}

func (c *winCtl) DeleteConversation(string) error {
	return errors.New("deleting is not part of this test")
}

// Recheck reports the same synthetic health on the test bus.
func (c *winCtl) Recheck() {
	h := c.Status().Health
	c.Publish(core.Event{Kind: core.EvHealth, Health: &h})
}

// --- sway ---------------------------------------------------------------------------------------

// winSway asks the private sway of live-outputs.sh through its IPC socket.
type winSway struct{ sock string }

type winSwayNode struct {
	ID       int64         `json:"id"`
	Type     string        `json:"type"`
	Name     string        `json:"name"`
	AppID    string        `json:"app_id"`
	PID      int           `json:"pid"`
	Focused  bool          `json:"focused"`
	Nodes    []winSwayNode `json:"nodes"`
	Floating []winSwayNode `json:"floating_nodes"`
}

func (winSway) name() string { return "sway" }

func (s winSway) run(ctx context.Context, args ...string) ([]byte, error) {
	if s.sock == "" {
		return nil, errors.New("no SWAYSOCK")
	}
	cmd := exec.CommandContext(ctx, "swaymsg", append([]string{"-s", s.sock}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("swaymsg %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

func (s winSway) windows(ctx context.Context) ([]winInfo, []byte, error) {
	out, err := s.run(ctx, "-t", "get_tree", "-r")
	if err != nil {
		return nil, nil, err
	}
	var root winSwayNode
	if err := json.Unmarshal(out, &root); err != nil {
		return nil, out, fmt.Errorf("sway tree: %w", err)
	}
	var ws []winInfo
	var walk func(n winSwayNode, floating bool)
	walk = func(n winSwayNode, floating bool) {
		if n.PID != 0 && (n.Type == "con" || n.Type == "floating_con") {
			ws = append(ws, winInfo{id: n.ID, appID: n.AppID, title: n.Name, pid: n.PID,
				floating: floating || n.Type == "floating_con", focused: n.Focused})
		}
		for _, c := range n.Nodes {
			walk(c, floating)
		}
		for _, c := range n.Floating {
			walk(c, true)
		}
	}
	walk(root, false)
	return ws, out, nil
}

func (s winSway) close(ctx context.Context, id int64) error {
	_, err := s.run(ctx, fmt.Sprintf("[con_id=%d] kill", id))
	return err
}
