package macos

import (
	"context"
	"sync"
)

// frame is the answer to one capture request: an image owned by whoever receives it, or an error.
type frame struct {
	image uintptr
	err   error
}

// maxPending is how many captures may be unanswered. macOS may lose one; a second still works, and
// no more pile up behind a capture service that hangs.
const maxPending = 2

// frames matches the answers macOS gives on its own threads to the requests waiting for them. A
// request is known to macOS by a number, never by a Go pointer.
type frames struct {
	drop func(image uintptr) // releases an image nobody waits for any more

	mu      sync.Mutex
	next    uint64
	waiting map[uint64]chan frame
	once    sync.Once
	slots   chan struct{}
}

// request calls start with a number and waits until deliver gets the answer to it, or ctx ends. The
// answer to an abandoned request is dropped when it comes.
func (f *frames) request(ctx context.Context, start func(token uint64)) (uintptr, error) {
	if err := ctx.Err(); err != nil {
		return 0, err // the select below may still pick a free slot
	}
	f.once.Do(func() { f.slots = make(chan struct{}, maxPending) })
	select {
	case f.slots <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	ch := make(chan frame, 1)
	f.mu.Lock()
	f.next++
	token := f.next
	if f.waiting == nil {
		f.waiting = map[uint64]chan frame{}
	}
	f.waiting[token] = ch
	f.mu.Unlock()
	start(token)
	select {
	case r := <-ch:
		return r.image, r.err
	case <-ctx.Done():
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	select {
	case r := <-ch: // it came meanwhile
		if r.image != 0 {
			f.drop(r.image)
		}
	default:
		f.waiting[token] = nil // still counted, no longer waited for
	}
	return 0, ctx.Err()
}

// deliver takes the answer to a request, once.
func (f *frames) deliver(token uint64, r frame) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch, ok := f.waiting[token]
	if !ok {
		if r.image != 0 {
			f.drop(r.image)
		}
		return
	}
	delete(f.waiting, token)
	<-f.slots
	if ch == nil {
		if r.image != 0 {
			f.drop(r.image)
		}
		return
	}
	ch <- r
}
