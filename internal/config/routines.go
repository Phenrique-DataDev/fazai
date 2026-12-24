package config

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const routinesFile = "routines.json"

// routinesFormat is the on-disk version; bump when the shape changes.
const routinesFormat = 1

const (
	MaxRoutines       = 32
	MaxRoutineSteps   = 40
	MaxRoutineNameLen = 80   // characters
	maxRequestLen     = 4000 // characters
	MaxRoutineStepLen = 400  // characters
)

// Routine is a request that worked, saved to be asked again by name with the steps that did it.
type Routine struct {
	Name    string   `json:"name"`
	Request string   `json:"request"`
	Steps   []string `json:"steps"` // tools.Prepared.Trace of each step that changed something
}

// Routines is every saved routine, oldest first. Its methods return a changed copy.
type Routines []Routine

type storedRoutines struct {
	Format   int      `json:"format"`
	Routines Routines `json:"routines"`
}

// RoutinesPath is the file LoadRoutines and SaveRoutines use.
func (s *Store) RoutinesPath() string { return s.routinesFile().path() }

// Routines stay on this computer, like the history: they name its apps and windows.
func (s *Store) routinesFile() privatePath {
	return privatePath{base: s.stateDir, name: routinesFile}
}

// LoadRoutines reads routines.json. A missing file is no routines; a file that can't be used in
// full is an error naming it.
func (s *Store) LoadRoutines() (Routines, error) {
	var sr storedRoutines
	if err := loadMemory(s.routinesFile(), "routines", &sr, func() error {
		if sr.Format != routinesFormat {
			return fmt.Errorf("routines format %d is not supported (want %d)", sr.Format, routinesFormat)
		}
		return sr.Routines.validate()
	}); err != nil {
		return nil, err
	}
	return sr.Routines, nil
}

// SaveRoutines validates rs and replaces routines.json atomically and privately.
func (s *Store) SaveRoutines(rs Routines) error {
	if err := rs.validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return saveMemory(s.routinesFile(), "routines", storedRoutines{Format: routinesFormat, Routines: append(Routines{}, rs...)})
}

// Add returns rs with r at the end. A name already in use is refused: replacing a routine that
// works has to be the user's choice, made with Remove.
func (rs Routines) Add(r Routine) (Routines, error) {
	r.Name = strings.Join(strings.Fields(r.Name), " ")
	if have, ok := rs.Find(r.Name); ok {
		return nil, fmt.Errorf("there is already a routine named %q; remove it first or pick another name", have.Name)
	}
	out := append(append(Routines(nil), rs...), r)
	if err := out.validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// Remove returns rs without the routine called name.
func (rs Routines) Remove(name string) (Routines, error) {
	key := routineKey(name)
	for i, r := range rs {
		if routineKey(r.Name) == key {
			return append(append(Routines(nil), rs[:i]...), rs[i+1:]...), nil
		}
	}
	return nil, fmt.Errorf("there is no routine named %q", strings.TrimSpace(name))
}

// Find returns the routine called name.
func (rs Routines) Find(name string) (Routine, bool) {
	key := routineKey(name)
	for _, r := range rs {
		if routineKey(r.Name) == key {
			return r, true
		}
	}
	return Routine{}, false
}

// Match returns the routine a request asks for: the whole request is its name, alone or after
// "run" or "run routine". A request that only mentions a routine is an ordinary request.
func (rs Routines) Match(request string) (Routine, bool) {
	if r, ok := rs.Find(request); ok {
		return r, true
	}
	name, ok := strings.CutPrefix(routineKey(request), "run ")
	if !ok {
		return Routine{}, false
	}
	if r, ok := rs.Find(name); ok {
		return r, true
	}
	if name, ok = strings.CutPrefix(name, "routine "); ok {
		return rs.Find(name)
	}
	return Routine{}, false
}

// routineKey is a name as it is spoken: dictation capitalizes and ends a sentence as it likes.
func routineKey(s string) string {
	return strings.TrimRight(strings.ToLower(strings.Join(strings.Fields(s), " ")), " .!?,;:…")
}

func (rs Routines) validate() error {
	if len(rs) > MaxRoutines {
		return fmt.Errorf("there are %d routines; the limit is %d", len(rs), MaxRoutines)
	}
	seen := map[string]bool{}
	for _, r := range rs {
		if err := checkLine("routine name", r.Name, MaxRoutineNameLen); err != nil {
			return err
		}
		key := routineKey(r.Name)
		if key == "" {
			return errors.New("the routine name needs at least one letter or number")
		}
		if seen[key] {
			return fmt.Errorf("the routine %q appears twice", r.Name)
		}
		seen[key] = true
		if err := checkRequest(r.Request); err != nil {
			return fmt.Errorf("the routine %q: %w", r.Name, err)
		}
		if len(r.Steps) == 0 {
			return fmt.Errorf("the routine %q has no steps", r.Name)
		}
		if len(r.Steps) > MaxRoutineSteps {
			return fmt.Errorf("the routine %q has %d steps; the limit is %d", r.Name, len(r.Steps), MaxRoutineSteps)
		}
		for _, s := range r.Steps {
			if err := checkLine("step", s, MaxRoutineStepLen); err != nil {
				return fmt.Errorf("the routine %q: %w", r.Name, err)
			}
		}
	}
	return nil
}

// checkRequest is checkLine for a request, which the user may have written over several lines.
func checkRequest(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("the request is empty")
	}
	if !utf8.ValidString(s) {
		return errors.New("the request is not valid text")
	}
	if n := utf8.RuneCountInString(s); n > maxRequestLen {
		return fmt.Errorf("the request is %d characters long; the limit is %d", n, maxRequestLen)
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return errors.New("the request contains control characters")
		}
	}
	return nil
}
