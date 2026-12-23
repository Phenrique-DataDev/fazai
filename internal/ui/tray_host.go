//go:build linux

package ui

import (
	"context"
	"log/slog"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

type trayRunFunc func(ctx context.Context, initial tray.Snapshot, changes <-chan tray.Snapshot, act func(tray.Action)) error

// trayHost owns one StatusNotifierItem runner. setState, setYolo and stop belong to the
// GTK thread; the runner and its menu callbacks stay off it until enqueueAction posts.
type trayHost struct {
	ctl    core.Controller
	post   func(func()) bool
	show   func(string)
	notify func(string) // puts a notice on the HUD
	quit   func()

	ctx      context.Context
	cancel   context.CancelFunc
	changes  chan tray.Snapshot
	done     chan struct{}
	snapshot tray.Snapshot
}

func newTrayHost(ctl core.Controller, initial tray.Snapshot, post func(func()) bool, show, notify func(string), quit func(), run trayRunFunc) *trayHost {
	ctx, cancel := context.WithCancel(context.Background())
	h := &trayHost{
		ctl: ctl, post: post, show: show, notify: notify, quit: quit,
		ctx: ctx, cancel: cancel,
		changes: make(chan tray.Snapshot, 1), done: make(chan struct{}),
		snapshot: initial,
	}
	go func() {
		err := run(ctx, initial, h.changes, h.enqueueAction)
		shuttingDown := ctx.Err() != nil
		h.cancel() // callbacks belonging to an ended transport are inert
		if err != nil && !shuttingDown {
			slog.Warn("ui: status notifier tray failed", "err", err)
		}
		close(h.done)
	}()
	return h
}

// startTray begins the tray at the end of a successful GTK activation.
func (a *App) startTray(quit func(), run trayRunFunc) {
	initial := tray.Snapshot{State: a.model.View().State, Yolo: a.settings.yolo}
	a.tray = newTrayHost(a.ctl, initial, a.dispatch.Post, a.Show, a.trayNotice, quit, run)
}

// trayNotice shows text like a controller notice: queued behind the events already waiting
// and drawn by the same refresh. It belongs to no conversation or turn, so the HUD takes it
// in any state.
func (a *App) trayNotice(text string) {
	if !a.dispatch.EnqueueEvent(core.Event{Kind: core.EvNotice, Text: text}) {
		slog.Debug("ui: tray notice dropped, the UI is shutting down", "notice", text)
	}
}

func traySnapshot(state core.State, settings core.Settings) tray.Snapshot {
	return tray.Snapshot{State: state, Yolo: settings.Approvals == core.ApproveYolo}
}

func (h *trayHost) setState(state core.State) {
	if h.snapshot.State == state {
		return
	}
	h.snapshot.State = state
	h.publish()
}

func (h *trayHost) setYolo(yolo bool) {
	if h.snapshot.Yolo == yolo {
		return
	}
	h.snapshot.Yolo = yolo
	h.publish()
}

// publish keeps at most one pending snapshot. Snapshots are complete states, so a busy
// transport only needs the newest one.
func (h *trayHost) publish() {
	next := h.snapshot
	select {
	case h.changes <- next:
		return
	default:
	}
	select {
	case <-h.changes:
	default:
	}
	// GTK is the only sender, so the capacity-one channel is empty after the drain.
	h.changes <- next
}

func (h *trayHost) stop() { h.cancel() }

func (h *trayHost) wait() { <-h.done }

func (h *trayHost) enqueueAction(action tray.Action) {
	if h.ctx.Err() != nil {
		return
	}
	h.post(func() { h.dispatchAction(action) })
}

// dispatchAction runs on the GTK main loop. Menu callbacks can be stale, so enabledness
// and the state-dependent verb come from the controller now, not from the menu snapshot.
func (h *trayHost) dispatchAction(action tray.Action) {
	if h.ctx.Err() != nil {
		return
	}
	status := h.ctl.Status()
	if !trayActionEnabled(traySnapshot(status.State, status.Settings), action) {
		return
	}

	switch action {
	case tray.Talk:
		if status.State == core.StateListening {
			h.ctl.StopListening()
		} else {
			h.ctl.Listen()
		}
	case tray.TypeRequest:
		h.show("hud")
	case tray.NewConversation:
		h.ctl.NewConversation()
	case tray.Open:
		h.show("window")
	case tray.ToggleYolo:
		h.toggleYolo()
	case tray.PauseResume:
		if status.State == core.StatePaused {
			h.ctl.Resume()
		} else {
			h.ctl.Pause()
		}
	case tray.Quit:
		h.quit()
	}
}

// trayActionEnabled fails closed: an action the menu model does not list, known or not,
// is never dispatched.
func trayActionEnabled(snapshot tray.Snapshot, action tray.Action) bool {
	for _, item := range snapshot.Items() {
		if item.Action == action {
			return item.Enabled
		}
	}
	return false
}

func (h *trayHost) toggleYolo() {
	settings := h.ctl.Settings()
	if settings.Approvals == core.ApproveYolo {
		settings.Approvals = core.ApproveConsequential
	} else {
		settings.Approvals = core.ApproveYolo
	}
	if err := h.ctl.UpdateSettings(settings); err != nil {
		slog.Warn("ui: tray yolo update refused", "err", err)
		// The menu gives no feedback of its own. Its check mark follows EvSettings only, so
		// it still shows the real mode.
		if text := copybook.YoloRefusal(err); text != "" {
			h.notify(text)
		}
	}
}
