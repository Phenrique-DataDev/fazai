package macinput

import (
	"errors"
	"testing"
)

func TestActErr(t *testing.T) {
	ok := State{Accessibility: true, OnConsole: true}
	for _, tt := range []struct {
		name string
		edit func(*State)
		want error
	}{
		{"allowed", func(*State) {}, nil},
		{"nothing known", func(s *State) { *s = State{} }, ErrNotOnConsole},
		{"no permission", func(s *State) { s.Accessibility = false }, ErrAccessibility},
		{"secure input", func(s *State) { s.SecureInput = true }, ErrSecureInput},
		{"locked", func(s *State) { s.Locked = true }, ErrLocked},
		{"other user on screen", func(s *State) { s.OnConsole = false }, ErrNotOnConsole},
	} {
		s := ok
		tt.edit(&s)
		if err := s.ActErr(); !errors.Is(err, tt.want) {
			t.Errorf("%s: ActErr() = %v, want %v", tt.name, err, tt.want)
		}
	}
	// Watching needs neither permission to act nor Secure Input off; those are judged apart.
	if err := (State{OnConsole: true, SecureInput: true}).SessionErr(); err != nil {
		t.Errorf("SessionErr() = %v", err)
	}
}
