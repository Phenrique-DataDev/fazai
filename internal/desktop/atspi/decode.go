//go:build !windows

package atspi

import (
	"fmt"
	"math"

	"github.com/godbus/dbus/v5"
)

// Applications are untrusted: every decoder checks shapes instead of asserting, and returns
// ErrMalformed rather than panicking on a hostile or buggy reply.

func malformed(what string) error { return fmt.Errorf("%w: %s", ErrMalformed, what) }

func asString(v any) (string, bool) {
	switch s := v.(type) {
	case string:
		return s, true
	case dbus.ObjectPath:
		return string(s), true
	}
	return "", false
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int32:
		return int(n), true
	case uint32:
		return int(n), true
	case int64:
		if n > math.MaxInt32 || n < math.MinInt32 {
			return 0, false
		}
		return int(n), true
	case int:
		return n, true
	case int16:
		return int(n), true
	case uint16:
		return int(n), true
	case uint8:
		return int(n), true
	}
	return 0, false
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	if i, ok := asInt(v); ok {
		return float64(i), true
	}
	return 0, false
}

func single(body []any, what string) (any, error) {
	if len(body) != 1 {
		return nil, malformed(what + ": want one value")
	}
	return body[0], nil
}

func decodeObject(v any) (Object, error) {
	f, ok := v.([]any)
	if !ok || len(f) != 2 {
		return Object{}, malformed("object reference")
	}
	d, ok1 := asString(f[0])
	p, ok2 := asString(f[1])
	if !ok1 || !ok2 || d == "" || p == "" {
		return Object{}, malformed("object reference fields")
	}
	return Object{Dest: d, Path: p}, nil
}

// decodeObjects reads an a(so) reply.
// With strict a bad item fails the list; otherwise it is skipped so one broken child cannot hide
// its siblings.
func decodeObjects(body []any, strict bool) ([]Object, error) {
	v, err := single(body, "object list")
	if err != nil {
		return nil, err
	}
	var items [][]any
	switch l := v.(type) {
	case [][]any:
		items = l
	case []any:
		for _, e := range l {
			f, ok := e.([]any)
			if !ok {
				return nil, malformed("object list item")
			}
			items = append(items, f)
		}
	default:
		return nil, malformed("object list")
	}
	out := make([]Object, 0, len(items))
	for _, it := range items {
		o, err := decodeObject(it)
		if err != nil {
			if strict {
				return nil, err
			}
			continue
		}
		out = append(out, o)
	}
	return out, nil
}

func decodeString(body []any, what string) (string, error) {
	v, err := single(body, what)
	if err != nil {
		return "", err
	}
	s, ok := asString(v)
	if !ok {
		return "", malformed(what)
	}
	return s, nil
}

func decodeStrings(body []any, what string) ([]string, error) {
	v, err := single(body, what)
	if err != nil {
		return nil, err
	}
	l, ok := v.([]string)
	if !ok {
		return nil, malformed(what)
	}
	return l, nil
}

func decodeBool(body []any, what string) (bool, error) {
	v, err := single(body, what)
	if err != nil {
		return false, err
	}
	b, ok := v.(bool)
	if !ok {
		return false, malformed(what)
	}
	return b, nil
}

func decodeUint(body []any, what string) (int, error) {
	v, err := single(body, what)
	if err != nil {
		return 0, err
	}
	n, ok := asInt(v)
	if !ok || n < 0 {
		return 0, malformed(what)
	}
	return n, nil
}

// decodeStates folds the two 32-bit state words into one bit set (bit n = AtspiStateType n).
func decodeStates(body []any) (uint64, error) {
	v, err := single(body, "states")
	if err != nil {
		return 0, err
	}
	w, ok := v.([]uint32)
	if !ok || len(w) == 0 || len(w) > 2 {
		return 0, malformed("states")
	}
	bits := uint64(w[0])
	if len(w) == 2 {
		bits |= uint64(w[1]) << 32
	}
	return bits, nil
}

// decodeExtents reads the (iiii) x, y, width, height reply.
func decodeExtents(body []any) ([4]int, error) {
	var r [4]int
	v, err := single(body, "extents")
	if err != nil {
		return r, err
	}
	f, ok := v.([]any)
	if !ok || len(f) != 4 {
		return r, malformed("extents")
	}
	for i := range f {
		n, ok := asInt(f[i])
		if !ok {
			return r, malformed("extents field")
		}
		r[i] = n
	}
	return r, nil
}

// decodeActionNames reads an a(sss) reply (name, description, key binding) and returns the names.
func decodeActionNames(body []any) ([]string, error) {
	v, err := single(body, "actions")
	if err != nil {
		return nil, err
	}
	var items [][]any
	switch l := v.(type) {
	case [][]any:
		items = l
	case []any:
		for _, e := range l {
			f, ok := e.([]any)
			if !ok {
				return nil, malformed("action item")
			}
			items = append(items, f)
		}
	default:
		return nil, malformed("actions")
	}
	names := make([]string, 0, len(items))
	for _, it := range items {
		if len(it) == 0 {
			return nil, malformed("action item")
		}
		n, ok := asString(it[0])
		if !ok {
			return nil, malformed("action name")
		}
		names = append(names, n)
	}
	return names, nil
}
