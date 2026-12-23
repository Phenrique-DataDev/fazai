package winhud

import (
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// trayModelDeps is what the notification area menu acts on. None of it is called with the
// model's lock held.
type trayModelDeps struct {
	Ctl core.Controller
	// Quit asks the HUD to stop. It only signals: it must not wait for the tray to close.
	Quit func()
	// Gate reads the capture and pointer guards, from any goroutine: the generation moves at
	// every guard edge and open is false while one holds.
	Gate func() (generation uint64, open bool)
	// Refused receives the controller's error, as returned, when it refuses a Yolo change. It
	// runs on the save worker, which checks that the tray hasn't stopped just before calling it;
	// a stop may still land during the call, and close joins it. It must not wait for close.
	Refused func(error)
	// Open shows the settings window. It only asks: it must not wait for it.
	Open func()
	// Type opens the text entry, like Open. It is nil where there is none, and the menu then
	// lacks the item.
	Type func()
}

// trayMenu is one opening of the menu: the items as the user sees them and the guard
// generation they were shown in. An item's command id is its Action; 0 is no choice.
type trayMenu struct {
	items  []tray.Item
	serial uint64
	gate   uint64
}

// trayModel is the portable half of the Windows notification area icon: what it shows and what
// a menu choice does, with the semantics of the Linux tray (internal/ui/tray_host.go). The
// Shell side runs on its own thread, so every method is safe from any goroutine.
type trayModel struct {
	d trayModelDeps

	mu     sync.Mutex
	shown  tray.Snapshot
	serial uint64 // the last menu opened
	live   uint64 // the menu still in effect, until its choice acts; 0 is none
	taken  uint64 // the last menu a choice was made from
	closed bool

	// The save worker runs only while Yolo toggles wait, so saves never overlap.
	saving  bool
	toggles int

	calls sync.WaitGroup // running opens, choices and the save worker; added to only while !closed
}

// newTrayModel seeds the tray from st, which the caller read after subscribing to events.
func newTrayModel(d trayModelDeps, st core.Status) (*trayModel, error) {
	if d.Ctl == nil || d.Quit == nil || d.Gate == nil || d.Refused == nil || d.Open == nil {
		return nil, errors.New("winhud: the tray needs a controller, a quit signal, a guard gate, a refusal callback and a window to open")
	}
	return &trayModel{d: d, shown: traySnapshot(st.State, st.Settings)}, nil
}

func traySnapshot(state core.State, s core.Settings) tray.Snapshot {
	return tray.Snapshot{State: state, Yolo: s.Approvals == core.ApproveYolo}
}

// trayItems is the Linux menu, without the item for a text entry where there is none.
func trayItems(s tray.Snapshot, typing bool) []tray.Item {
	return slices.DeleteFunc(s.Items(), func(it tray.Item) bool {
		return it.Action == tray.TypeRequest && !typing
	})
}

// setSnapshot takes the state and settings now in effect, after the HUD applied an event, and
// reports whether they changed. Then the icon must be redrawn and an open popup dismissed: its
// menu is already void, so a choice made from a stale check mark does nothing.
func (m *trayModel) setSnapshot(next tray.Snapshot) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || next == m.shown {
		return false
	}
	m.shown, m.live = next, 0
	return true
}

// snapshot is what the icon and its title show now.
func (m *trayModel) snapshot() tray.Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.shown
}

// open makes the menu from the controller's current state, replacing any earlier one. It is
// refused while a guard holds, so no menu covers a capture or catches the agent's click, and
// when the menu was voided while it was being made: its items may already be out of date.
func (m *trayModel) open() (trayMenu, bool) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return trayMenu{}, false
	}
	m.serial++
	serial := m.serial
	m.live = serial
	m.calls.Add(1)
	m.mu.Unlock()
	defer m.calls.Done()

	gate, ok := m.d.Gate()
	if !ok {
		return trayMenu{}, false
	}
	st := m.d.Ctl.Status()
	if !m.current(serial, gate) {
		return trayMenu{}, false
	}
	return trayMenu{items: trayItems(traySnapshot(st.State, st.Settings), m.d.Type != nil), serial: serial, gate: gate}, true
}

// current reports that the menu is still in effect in the guard generation it was made in. It
// reads the gate first, without the lock, so a guard's own dismiss can't deadlock with it.
func (m *trayModel) current(serial, gate uint64) bool {
	if now, open := m.d.Gate(); !open || now != gate {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live == serial
}

// dismiss voids the open menu: it closed without a choice, or a guard is about to start.
func (m *trayModel) dismiss() {
	m.mu.Lock()
	m.live = 0
	m.mu.Unlock()
}

// choose acts on command id of menu and reports whether it did. A menu is good for one choice,
// within the guard generation it opened in, of an item it showed enabled. As on Linux, whether
// the item is still enabled and which verb it means come from the controller now.
// A new snapshot, dismissal, open, guard or stop while that is read voids the choice.
func (m *trayModel) choose(menu trayMenu, id uint32) bool {
	if !m.begin(menu.serial) {
		return false
	}
	defer m.calls.Done()

	seen, ok := trayItem(menu.items, id)
	if !ok || !seen.Enabled {
		return false
	}
	st := m.d.Ctl.Status()
	if now, ok := trayItem(trayItems(traySnapshot(st.State, st.Settings), m.d.Type != nil), id); !ok || !now.Enabled {
		return false
	}
	// Last, so nothing slow sits between the recheck and the action.
	if !m.current(menu.serial, menu.gate) {
		return false
	}

	switch seen.Action {
	case tray.Talk:
		if st.State == core.StateListening {
			m.d.Ctl.StopListening()
		} else {
			m.d.Ctl.Listen()
		}
	case tray.TypeRequest:
		if m.d.Type == nil {
			return false
		}
		m.d.Type()
	case tray.NewConversation:
		m.d.Ctl.NewConversation()
	case tray.ToggleYolo:
		return m.toggleYolo()
	case tray.PauseResume:
		if st.State == core.StatePaused {
			m.d.Ctl.Resume()
		} else {
			m.d.Ctl.Pause()
		}
	case tray.Open:
		m.d.Open()
	case tray.Quit:
		m.d.Quit()
	default:
		return false
	}
	return true
}

// begin claims the live menu for its one choice, which close then waits for. The menu stays
// live so that anything voiding it before the choice acts is seen.
func (m *trayModel) begin(serial uint64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || serial == 0 || serial != m.live || serial == m.taken {
		return false
	}
	m.taken = serial
	m.calls.Add(1)
	return true
}

func (m *trayModel) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func trayItem(items []tray.Item, id uint32) (tray.Item, bool) {
	for _, it := range items {
		if uint32(it.Action) == id {
			return it, true
		}
	}
	return tray.Item{}, false
}

// toggleYolo hands one toggle to the save worker, starting it when none runs.
func (m *trayModel) toggleYolo() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.toggles++
	if !m.saving {
		m.saving = true
		m.calls.Add(1)
		go m.save()
	}
	return true
}

// save is the worker: it writes waiting toggles one at a time and ends when none is left.
func (m *trayModel) save() {
	defer m.calls.Done()
	for {
		m.mu.Lock()
		if m.toggles == 0 {
			m.saving = false
			m.mu.Unlock()
			return
		}
		m.toggles--
		m.mu.Unlock()
		m.writeToggle()
	}
}

// writeToggle flips Yolo in the settings as they are now, changing only the approval mode. The
// check mark follows the settings event a save causes, so a refusal changes nothing on screen.
func (m *trayModel) writeToggle() {
	s := m.d.Ctl.Settings()
	if s.Approvals == core.ApproveYolo {
		s.Approvals = core.ApproveConsequential
	} else {
		s.Approvals = core.ApproveYolo
	}
	if err := m.d.Ctl.UpdateSettings(s); err != nil {
		slog.Warn("winhud: tray yolo update refused", "err", err)
		if !m.isClosed() {
			m.d.Refused(err)
		}
	}
}

// stop refuses further choices without waiting, so the UI thread may call it.
func (m *trayModel) stop() {
	m.mu.Lock()
	m.closed, m.live = true, 0
	m.mu.Unlock()
}

// close stops the tray and joins the calls in flight and the save worker; never call it on the
// UI thread. A Yolo change already accepted is still written, so turning it off and quitting at
// once isn't lost; after close returns the tray never calls out again. It is idempotent.
func (m *trayModel) close() {
	m.stop()
	m.calls.Wait()
}
