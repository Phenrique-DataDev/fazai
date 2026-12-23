package macos

import (
	"errors"
	"testing"

	"github.com/nathabonfim59/fazai/internal/macinput"
)

func TestActGuard(t *testing.T) {
	down := errors.New("down")
	fine := func() error { return nil }
	free := macinput.State{OnConsole: true, Accessibility: true}
	secure := free
	secure.SecureInput = true
	for name, c := range map[string]struct {
		ready func() error
		state macinput.State
		want  error
	}{
		"no watcher given": {nil, free, errInputUnwatched},
		"watcher down":     {func() error { return down }, free, down},
		"password field":   {fine, secure, macinput.ErrSecureInput},
		"unknown state":    {fine, macinput.State{}, macinput.ErrNotOnConsole},
		"free":             {fine, free, nil},
	} {
		if err := actGuard(c.ready, func() macinput.State { return c.state })(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}
