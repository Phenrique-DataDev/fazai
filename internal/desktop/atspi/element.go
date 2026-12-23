//go:build linux

package atspi

import (
	"context"
	"errors"
	"sync/atomic"
	"time"
)

// errSlowElement drops one element. It is not fatal: the rest of the tree is still read.
var errSlowElement = errors.New("atspi: an element did not answer in time")

// elementTransport bounds every call by limit and remembers whether one ran out of time.
type elementTransport struct {
	Transport
	limit time.Duration
	slow  atomic.Bool
}

func (t *elementTransport) Call(ctx context.Context, o Object, iface, method string, args ...any) ([]any, error) {
	cctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	out, err := t.Transport.Call(cctx, o, iface, method, args...)
	return out, t.outcome(ctx, cctx, err)
}

func (t *elementTransport) Property(ctx context.Context, o Object, iface, name string) (any, error) {
	cctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	v, err := t.Transport.Property(cctx, o, iface, name)
	return v, t.outcome(ctx, cctx, err)
}

// outcome turns a call that hit limit, with the snapshot itself still live, into errSlowElement.
func (t *elementTransport) outcome(ctx, cctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || cctx.Err() == nil || !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	t.slow.Store(true)
	return errSlowElement
}
