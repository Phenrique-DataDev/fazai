//go:build !windows

package pagetest

import "sync"

// gate is the main-loop dispatch handed to pages as post. Workers call post from any
// goroutine; fn runs later on the GTK thread through idle. Once the test closes the gate,
// post refuses new work and work already queued is dropped when its turn comes, so a
// result arriving after cleanup never touches a destroyed widget.
type gate struct {
	idle func(func()) // schedules on the GTK main loop; must not block

	mu     sync.Mutex
	closed bool
}

func (g *gate) post(fn func()) bool {
	if fn == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	g.idle(func() {
		// close runs on the GTK thread too, so it cannot slip in between this check and fn.
		if g.open() {
			fn()
		}
	})
	return true
}

func (g *gate) open() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.closed
}

func (g *gate) close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closed = true
}
