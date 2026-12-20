//go:build !windows

package atspi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func describe(t target) string {
	if t.name == "" {
		return fmt.Sprintf("unnamed %s", t.role)
	}
	return fmt.Sprintf("%s %q", t.role, t.name)
}

// fresh is what the element looks like right now.
type fresh struct {
	actions   []string
	editable  bool
	readOnly  bool
	focusable bool
}

// recheck reads the element again and refuses to go on unless it is still the one the snapshot
// described: same role, name, advertised actions, editability and focusability, and it is alive,
// on screen and enabled. A ref must never land on a different widget or a different action after
// the UI changed.
func (b *Backend) recheck(ctx context.Context, tr Transport, gen uint64, t target) (fresh, error) {
	var f fresh
	stale := func(why string) error {
		return fmt.Errorf("%w: the %s %s", desktop.ErrStaleSnapshot, describe(t), why)
	}
	// call maps a vanished element to the stale error and a dead bus to a reset.
	call := func(err error) error {
		switch {
		case errors.Is(err, ErrGone):
			return stale("is gone")
		case errors.Is(err, ErrClosed):
			b.drop(gen)
			return fmt.Errorf("%w: the accessibility bus connection closed", desktop.ErrStaleSnapshot)
		}
		return err
	}

	body, err := tr.Call(ctx, t.obj, ifAccessible, "GetState")
	if err != nil {
		return f, call(err)
	}
	bits, err := decodeStates(body)
	if err != nil {
		return f, err
	}
	st := states(bits)
	if st.has(stDefunct) || st.has(stStale) {
		return f, stale("is gone")
	}

	if body, err = tr.Call(ctx, t.obj, ifAccessible, "GetRole"); err != nil {
		return f, call(err)
	}
	rn, err := decodeUint(body, "role")
	if err != nil {
		return f, err
	}
	v, err := tr.Property(ctx, t.obj, ifAccessible, "Name")
	if err != nil {
		return f, call(err)
	}
	rawName, ok := asString(v)
	if !ok {
		return f, malformed("name")
	}
	// Exact comparison: the numeric role and a hash of the full raw name, not the display strings.
	if rn != t.id.roleNum || hashString(rawName) != t.id.nameHash {
		return f, stale("changed")
	}
	if !st.onScreen() {
		return f, fmt.Errorf("atspi: the %s is not visible; scroll it into view and take a new snapshot", describe(t))
	}
	if st.disabled() {
		return f, fmt.Errorf("atspi: the %s is disabled", describe(t))
	}

	if body, err = tr.Call(ctx, t.obj, ifAccessible, "GetInterfaces"); err != nil {
		return f, call(err)
	}
	ifaces, err := decodeStrings(body, "interfaces")
	if err != nil {
		return f, err
	}
	var raw []string
	if slices.Contains(ifaces, ifAction) {
		if body, err = tr.Call(ctx, t.obj, ifAction, "GetActions"); err != nil {
			return f, call(err)
		}
		if raw, err = decodeActionNames(body); err != nil {
			return f, err
		}
	}
	f.actions = selectableActions(raw)
	f.editable = slices.Contains(ifaces, ifEditable) && st.has(stEditable)
	f.readOnly = st.has(stReadOnly)
	f.focusable = slices.Contains(ifaces, ifComponent) && st.has(stFocusable)

	if hashActions(raw) != t.id.actionsKey || f.editable != t.editable || f.focusable != t.focusable {
		return f, stale("changed")
	}
	return f, nil
}

// begin takes the gate and validates the ref. Everything after it, until the returned release,
// cannot be interleaved with a Snapshot.
func (b *Backend) begin(ctx context.Context, id string, ref int) (tr Transport, gen uint64, t target, f fresh, release func(), err error) {
	release, err = b.acquire(ctx)
	if err != nil {
		return nil, 0, target{}, f, nil, b.opError(ctx, err)
	}
	t, tr, gen, err = b.lookup(id, ref)
	if err == nil {
		f, err = b.recheck(ctx, tr, gen, t)
	}
	if err != nil {
		release()
		return nil, 0, target{}, f, nil, b.opError(ctx, err)
	}
	return tr, gen, t, f, release, nil
}

// opError turns a deadline into a message that says what ran out.
func (b *Backend) opError(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
		return fmt.Errorf("atspi: the operation timed out (another accessibility operation or the application may be stuck): %w", err)
	}
	return err
}

// effect sends the one call that changes something. Any failure that leaves the outcome unknown
// (no answer in time, the element or bus vanished, caller cancelled) is ErrActionUnconfirmed, never
// success; a plain error reply from the application means nothing happened and is returned as is.
func (b *Backend) effect(ctx context.Context, tr Transport, gen uint64, t target, iface, method string, args ...any) ([]any, error) {
	// Nothing has been sent yet, so these refusals are definite: the action did not happen.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !b.sameGen(gen) {
		return nil, fmt.Errorf("%w: the accessibility bus connection was reset", desktop.ErrStaleSnapshot)
	}
	ectx, cancel := context.WithTimeout(ctx, b.cfg.ActionTimeout)
	defer cancel()
	body, err := tr.Call(ectx, t.obj, iface, method, args...)
	if err == nil {
		if !b.sameGen(gen) {
			// A Close raced the call: the reply cannot be trusted to describe what the app did.
			return nil, fmt.Errorf("%w (%s %s): the accessibility bus connection was reset during the call", ErrActionUnconfirmed, describe(t), method)
		}
		return body, nil
	}
	if errors.Is(err, ErrClosed) {
		b.drop(gen)
	}
	// From here the message may have reached the application. A reset (Close) that raced the call
	// counts too: the bytes may have been written before the connection went away.
	if errors.Is(err, ErrGone) || errors.Is(err, ErrClosed) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || ectx.Err() != nil || !b.sameGen(gen) {
		return nil, fmt.Errorf("%w (%s %s): %w", ErrActionUnconfirmed, describe(t), method, err)
	}
	return nil, fmt.Errorf("atspi: %s on the %s failed: %w", method, describe(t), err)
}

// Do performs an action on a node of the latest snapshot. The action must be one the node
// advertised, matched case-insensitively and exactly (no click/press aliasing), or "focus". The
// element is re-read first and refused if it changed. If the application does not answer in time
// the error wraps ErrActionUnconfirmed: the action may have happened.
func (b *Backend) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	want := strings.ToLower(strings.TrimSpace(action))
	if want == "" {
		return errors.New("atspi: action is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.OpTimeout)
	defer cancel()

	tr, gen, t, f, release, err := b.begin(ctx, snapshotID, ref)
	if err != nil {
		return err
	}
	defer release()

	if want == "focus" {
		if !f.focusable {
			return fmt.Errorf("atspi: the %s cannot take keyboard focus", describe(t))
		}
		body, err := b.effect(ctx, tr, gen, t, ifComponent, "GrabFocus")
		if err != nil {
			return err
		}
		ok, err := decodeBool(body, "GrabFocus")
		if err != nil {
			return fmt.Errorf("%w: %w", ErrActionUnconfirmed, err)
		}
		if !ok {
			return fmt.Errorf("atspi: the %s did not take focus", describe(t))
		}
		return nil
	}

	idx := -1
	for i, a := range f.actions {
		if a != want {
			continue
		}
		if idx >= 0 {
			return fmt.Errorf("atspi: the %s advertises %q more than once; it cannot be chosen unambiguously", describe(t), want)
		}
		idx = i
	}
	if idx < 0 {
		avail := "none"
		if len(f.actions) > 0 {
			avail = strings.Join(f.actions, ", ")
		}
		return fmt.Errorf("atspi: the %s has no action %q; its actions: %s (\"focus\" also works)", describe(t), want, avail)
	}

	body, err := b.effect(ctx, tr, gen, t, ifAction, "DoAction", int32(idx))
	if err != nil {
		return err
	}
	done, err := decodeBool(body, "DoAction")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrActionUnconfirmed, err)
	}
	if !done {
		return fmt.Errorf("atspi: the %s refused %q", describe(t), want)
	}
	return nil
}

// SetText replaces the text of an editable node of the latest snapshot, after re-reading it.
func (b *Backend) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errors.New("atspi: text must be valid UTF-8 without NUL characters")
	}
	if len(text) > maxTextBytes {
		return fmt.Errorf("atspi: text is %d bytes; the limit is %d", len(text), maxTextBytes)
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.OpTimeout)
	defer cancel()

	tr, gen, t, f, release, err := b.begin(ctx, snapshotID, ref)
	if err != nil {
		return err
	}
	defer release()

	if !f.editable || f.readOnly {
		return fmt.Errorf("atspi: the %s is not an editable text field", describe(t))
	}
	body, err := b.effect(ctx, tr, gen, t, ifEditable, "SetTextContents", text)
	if err != nil {
		return err
	}
	ok, err := decodeBool(body, "SetTextContents")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrActionUnconfirmed, err)
	}
	if !ok {
		return fmt.Errorf("atspi: the %s refused the new text", describe(t))
	}
	return nil
}
