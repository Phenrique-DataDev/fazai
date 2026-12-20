//go:build !windows

package ui

import (
	"sync"

	"github.com/nathabonfim59/fazai/internal/core"
)

// mainLoopSchedule queues fn to run once on the UI main thread (glib.IdleAdd in production).
type mainLoopSchedule func(fn func())

type queueItem struct {
	fn      func()
	ev      core.Event
	isEvent bool
}

// dispatcher marshals tasks and controller events onto the UI main loop.
// Before Start, work is buffered in arrival order so Show and HideForCapture calls
// arriving before GTK activation are preserved. Replaceable events (EvLevel and
// EvPartial) coalesce within the same conversation and turn without crossing any
// ordered event, assistant delta or task boundary.
type dispatcher struct {
	schedule mainLoopSchedule

	mu        sync.Mutex
	started   bool
	closed    bool
	scheduled bool
	queue     []queueItem

	onEvent func(core.Event)
	onFlush func()
}

func newDispatcher(schedule mainLoopSchedule) *dispatcher {
	return &dispatcher{schedule: schedule}
}

// Post queues fn for execution on the UI main loop. It returns false if the
// dispatcher has been closed or fn is nil.
func (d *dispatcher) Post(fn func()) bool {
	if fn == nil {
		return false
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return false
	}
	d.queue = append(d.queue, queueItem{fn: fn})
	wake := d.wakeLocked()
	d.mu.Unlock()
	if wake {
		d.schedule(d.drain)
	}
	return true
}

// EnqueueEvent queues a controller event for ordered main-loop delivery, coalescing
// consecutive replaceable events (EvLevel, EvPartial) within the same turn.
func (d *dispatcher) EnqueueEvent(ev core.Event) bool {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return false
	}
	if replaceableEvent(ev.Kind) {
		for i := len(d.queue) - 1; i >= 0; i-- {
			item := d.queue[i]
			if !item.isEvent || !replaceableEvent(item.ev.Kind) {
				break
			}
			if item.ev.Conversation != ev.Conversation || item.ev.Turn != ev.Turn {
				break
			}
			if item.ev.Kind == ev.Kind {
				d.queue[i].ev = ev
				wake := d.wakeLocked()
				d.mu.Unlock()
				if wake {
					d.schedule(d.drain)
				}
				return true
			}
		}
	}
	d.queue = append(d.queue, queueItem{ev: ev, isEvent: true})
	wake := d.wakeLocked()
	d.mu.Unlock()
	if wake {
		d.schedule(d.drain)
	}
	return true
}

// Start activates delivery on the UI main thread and immediately drains any work
// buffered before startup in arrival order.
func (d *dispatcher) Start(onEvent func(core.Event), onFlush func()) {
	d.mu.Lock()
	if d.closed || d.started {
		d.mu.Unlock()
		return
	}
	d.started = true
	d.onEvent = onEvent
	d.onFlush = onFlush
	d.mu.Unlock()

	d.drain()
}

// ScheduleDirect queues fn directly on the underlying main-loop scheduler, bypassing
// buffering and closed state. Used only for shutdown signaling (gtk.Application.Quit).
func (d *dispatcher) ScheduleDirect(fn func()) {
	if fn == nil || d.schedule == nil {
		return
	}
	d.schedule(fn)
}

// Close drops pending work and prevents future callbacks from running. It is idempotent.
func (d *dispatcher) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	d.queue = nil
	d.scheduled = false
	d.mu.Unlock()
}

func (d *dispatcher) wakeLocked() bool {
	if !d.started || d.scheduled {
		return false
	}
	d.scheduled = true
	return true
}

func (d *dispatcher) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

func (d *dispatcher) drain() {
	d.mu.Lock()
	if d.closed {
		d.queue = nil
		d.scheduled = false
		d.mu.Unlock()
		return
	}
	batch := d.queue
	d.queue = nil
	d.scheduled = false
	onEvent, onFlush := d.onEvent, d.onFlush
	d.mu.Unlock()

	dirty := false
	for _, item := range batch {
		if d.isClosed() {
			return
		}
		if item.isEvent {
			if onEvent != nil {
				onEvent(item.ev)
			}
			dirty = true
			continue
		}
		if dirty && onFlush != nil {
			onFlush()
			dirty = false
			if d.isClosed() {
				return
			}
		}
		if item.fn != nil {
			item.fn()
		}
	}
	if dirty && onFlush != nil && !d.isClosed() {
		onFlush()
	}
}

func replaceableEvent(kind core.EventKind) bool {
	return kind == core.EvLevel || kind == core.EvPartial
}
