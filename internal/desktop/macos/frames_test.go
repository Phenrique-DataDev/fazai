package macos

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type drops struct {
	mu   sync.Mutex
	imgs []uintptr
}

func (d *drops) add(i uintptr) { d.mu.Lock(); d.imgs = append(d.imgs, i); d.mu.Unlock() }

func TestFrames(t *testing.T) {
	var d drops
	f := &frames{drop: d.add}
	img, err := f.request(ctxBG, func(token uint64) { go f.deliver(token, frame{image: 42}) })
	if img != 42 || err != nil {
		t.Fatalf("%d, %v", img, err)
	}
	if _, err = f.request(ctxBG, func(token uint64) { f.deliver(token, frame{err: errBoom}) }); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	f.deliver(1, frame{image: 43}) // a second answer to a request already served
	if len(d.imgs) != 1 || d.imgs[0] != 43 || len(f.waiting) != 0 || len(f.slots) != 0 {
		t.Fatalf("%v %v %d", d.imgs, f.waiting, len(f.slots))
	}
}

// Late answers are released, and captures that never end don't pile up.
func TestFramesAbandoned(t *testing.T) {
	var d drops
	f := &frames{drop: d.add}
	short := func(start func(uint64)) error {
		ctx, cancel := context.WithTimeout(ctxBG, 10*time.Millisecond)
		defer cancel()
		_, err := f.request(ctx, start)
		return err
	}
	var tokens []uint64
	started := 0
	for range maxPending + 2 {
		if err := short(func(token uint64) { started++; tokens = append(tokens, token) }); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	if started != maxPending {
		t.Fatalf("%d captures started", started)
	}
	f.deliver(tokens[0], frame{image: 7})
	if len(d.imgs) != 1 || d.imgs[0] != 7 {
		t.Fatalf("%v", d.imgs)
	}
	if img, err := f.request(ctxBG, func(token uint64) { f.deliver(token, frame{image: 8}) }); img != 8 || err != nil {
		t.Fatalf("%d, %v", img, err)
	}
}

// Nothing is captured for a caller that already left.
func TestFramesCancelled(t *testing.T) {
	f := &frames{drop: func(uintptr) {}}
	ctx, cancel := context.WithCancel(ctxBG)
	cancel()
	for range 50 {
		if _, err := f.request(ctx, func(uint64) { t.Fatal("started") }); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
}

// Every image is either handed over or dropped, whoever wins.
func TestFramesRace(t *testing.T) {
	var d drops
	f := &frames{drop: d.add}
	got := 0
	const n = 300
	var wg sync.WaitGroup
	for i := range n {
		ctx, cancel := context.WithTimeout(ctxBG, time.Duration(i%5)*100*time.Microsecond)
		img, err := f.request(ctx, func(token uint64) {
			wg.Go(func() { time.Sleep(200 * time.Microsecond); f.deliver(token, frame{image: 1}) })
		})
		cancel()
		if err == nil && img == 1 {
			got++
		}
		wg.Wait()
	}
	started := int(f.next)
	if got+len(d.imgs) != started || len(f.waiting) != 0 {
		t.Fatalf("%d received + %d dropped of %d, %d still waiting", got, len(d.imgs), started, len(f.waiting))
	}
}
