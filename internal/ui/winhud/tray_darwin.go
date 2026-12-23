package winhud

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// menuIconPoints is the menu bar icon's side.
const menuIconPoints = 18

// statusOps is a cocoa.StatusItem.
type statusOps interface {
	SetIcon(cocoa.Icon) error
	Cancel()
	Close()
}

// macTray is fazai's item in the menu bar, on the main thread. What its menu holds and what a
// choice does are trayModel's. AppKit opens the menu on its own when the item is clicked, so the
// guards act here: the menu gets no items, and so does not open, for input from before a guard's
// edge, during one, or injected by fazai; and one that is open closes when a guard starts.
type macTray struct {
	model *trayModel
	item  statusOps
	post  func(func()) error
	clock func() uint64
	wait  time.Duration

	menu   trayMenu // the last one filled, main-thread state
	closed bool     // main-thread state

	mu    sync.Mutex
	held  [guardKinds]bool
	since uint64 // input stamped at or before this predates the last guard edge
	up    bool
}

var _ transientMenu = (*macTray)(nil)

func newMacTray(host macHost, m *trayModel, post func(func()) error) (*macTray, error) {
	t := &macTray{model: m, post: post, clock: host.uptime, wait: menuCloseWait}
	item, err := host.newStatus(cocoa.MenuEvents{Fill: t.fill, Up: t.opened, Choose: t.choose})
	if err != nil {
		return nil, fmt.Errorf("winhud: %w", err)
	}
	t.item = item
	t.refresh()
	return t, nil
}

// fill gives the menu its items as it is about to open.
func (t *macTray) fill(at uint64, own bool) []cocoa.MenuItem {
	t.mu.Lock()
	refuse := own || t.isHeldLocked() || at <= t.since
	t.mu.Unlock()
	if refuse || t.closed {
		return nil
	}
	menu, ok := t.model.open()
	if !ok {
		return nil
	}
	t.menu = menu
	out := make([]cocoa.MenuItem, len(menu.items))
	for i, it := range menu.items {
		out[i] = cocoa.MenuItem{ID: int(it.Action), Label: it.Label, Enabled: it.Enabled, Checked: it.Checked}
	}
	return out
}

func (t *macTray) opened(up bool) {
	t.mu.Lock()
	t.up = up
	late := up && t.isHeldLocked()
	t.mu.Unlock()
	if late {
		t.cancel()
	}
}

// choose is an item being chosen, once the menu closed. The model checks it against the guards
// and the state now.
func (t *macTray) choose(id int, own bool) {
	if own || t.closed || id <= 0 {
		return
	}
	t.model.choose(t.menu, uint32(id))
}

func (t *macTray) isHeldLocked() bool {
	for _, h := range t.held {
		if h {
			return true
		}
	}
	return false
}

// cancel closes an open menu. Main thread.
func (t *macTray) cancel() {
	if !t.closed {
		t.item.Cancel()
	}
}

// hold implements transientMenu, on the main thread.
func (t *macTray) hold(k guardKind, on bool) {
	t.mu.Lock()
	t.held[k] = on
	t.since = t.clock()
	up := t.up
	t.mu.Unlock()
	if up {
		t.model.dismiss()
		t.cancel()
	}
}

// awaitClosed implements transientMenu, off the main thread. AppKit may be opening the menu just
// as it is told to close it, so it is told again until it does. The guard's look at the window
// server comes after this, so a menu still on screen fails it.
func (t *macTray) awaitClosed() error {
	deadline := time.Now().Add(t.wait)
	for {
		t.mu.Lock()
		up := t.up
		t.mu.Unlock()
		if !up {
			return nil
		}
		if !time.Now().Before(deadline) {
			return errMenuOpen
		}
		if err := t.post(t.cancel); err != nil {
			return err
		}
		time.Sleep(menuClosePoll)
	}
}

// changed follows the state and Yolo mode on screen: a menu showing the old ones closes.
func (t *macTray) changed(s tray.Snapshot) {
	if !t.model.setSnapshot(s) {
		return
	}
	t.refresh()
	t.mu.Lock()
	up := t.up
	t.mu.Unlock()
	if up {
		t.cancel()
	}
}

// refresh redraws the icon. The HUD works the same with an old one.
func (t *macTray) refresh() {
	icon, err := menuIcon(t.model.snapshot())
	if err == nil {
		err = t.item.SetIcon(icon)
	}
	if err != nil {
		slog.Warn("winhud: menu bar icon", "err", err)
	}
}

// close takes the item away; the model refuses later choices. Main thread.
func (t *macTray) close() {
	if t.closed {
		return
	}
	t.closed = true
	t.model.stop()
	t.item.Close()
	t.mu.Lock()
	t.up = false
	t.mu.Unlock()
}

// menuIcon is the shared tray icon as the menu bar takes it.
func menuIcon(s tray.Snapshot) (cocoa.Icon, error) {
	set := s.Pixmaps()
	icon := cocoa.Icon{SmallSide: menuIconPoints, LargeSide: 2 * menuIconPoints, Points: menuIconPoints, Title: s.Title()}
	for _, size := range []struct {
		side int
		out  *[]byte
	}{{icon.SmallSide, &icon.Small}, {icon.LargeSide, &icon.Large}} {
		src, err := pickPixmap(set, size.side)
		if err != nil {
			return cocoa.Icon{}, err
		}
		*size.out = bgraFromARGB(resampleARGB(src.Data, int(src.Width), size.side))
	}
	return icon, nil
}

// bgraFromARGB turns straight A, R, G, B bytes into premultiplied B, G, R, A.
func bgraFromARGB(argb []byte) []byte {
	out := make([]byte, len(argb))
	for i := 0; i+3 < len(argb); i += 4 {
		a := uint32(argb[i])
		out[i] = uint8(div255(uint32(argb[i+3]) * a))
		out[i+1] = uint8(div255(uint32(argb[i+2]) * a))
		out[i+2] = uint8(div255(uint32(argb[i+1]) * a))
		out[i+3] = argb[i]
	}
	return out
}
