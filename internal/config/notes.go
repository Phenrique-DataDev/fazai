package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"
)

const notesFile = "app-notes.json"

// notesFormat is the on-disk version; bump when the shape changes.
const notesFormat = 1

// maxMemorySize bounds a plausible notes or routines file.
const maxMemorySize = 1 << 20

// Every turn carries every note, so the limits keep them short enough not to crowd the request.
const (
	MaxNoteApps    = 10
	MaxNotesPerApp = 5
	MaxNoteLen     = 200 // characters
	MaxAppNameLen  = 80  // characters
)

// AppNotes is what the user wants done in one app or site, one short line per note.
type AppNotes struct {
	App   string   `json:"app"` // as the user wrote it: "Gmail", "Firefox"
	Notes []string `json:"notes"`
}

// Notes is every app's notes, in the order the apps were added. Its methods return a changed
// copy, so a value being read is never modified.
type Notes []AppNotes

type storedNotes struct {
	Format int   `json:"format"`
	Apps   Notes `json:"apps"`
}

// NotesPath is the file LoadNotes and SaveNotes use.
func (s *Store) NotesPath() string { return s.notesFile().path() }

func (s *Store) notesFile() privatePath {
	return privatePath{base: s.configDir, name: notesFile}
}

// LoadNotes reads app-notes.json. A missing file is no notes; a file that can't be used in full
// is an error naming it, so a note is never dropped silently.
func (s *Store) LoadNotes() (Notes, error) {
	var sn storedNotes
	if err := loadMemory(s.notesFile(), "app notes", &sn, func() error {
		if sn.Format != notesFormat {
			return fmt.Errorf("app notes format %d is not supported (want %d)", sn.Format, notesFormat)
		}
		return sn.Apps.validate()
	}); err != nil {
		return nil, err
	}
	return sn.Apps, nil
}

// SaveNotes validates n and replaces app-notes.json atomically and privately.
func (s *Store) SaveNotes(n Notes) error {
	if err := n.validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	return saveMemory(s.notesFile(), "app notes", storedNotes{Format: notesFormat, Apps: append(Notes{}, n...)})
}

// Add returns n with note appended to app's notes. A note the app already has changes nothing.
func (n Notes) Add(app, note string) (Notes, error) {
	app, note = strings.TrimSpace(app), strings.TrimSpace(note)
	out := n.clone()
	i := out.find(app)
	if i < 0 {
		out = append(out, AppNotes{App: app})
		i = len(out) - 1
	}
	for _, have := range out[i].Notes {
		if have == note {
			return out, nil
		}
	}
	out[i].Notes = append(out[i].Notes, note)
	if err := out.validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// Remove returns n without app's note number (counted from 1), or without all of them when
// number is 0. An app left without notes goes away.
func (n Notes) Remove(app string, number int) (Notes, error) {
	i := n.find(app)
	if i < 0 {
		return nil, fmt.Errorf("no notes for %q", strings.TrimSpace(app))
	}
	have := len(n[i].Notes)
	if number < 0 || number > have {
		return nil, fmt.Errorf("%s has no note %d (it has %d)", n[i].App, number, have)
	}
	out := n.clone()
	if number > 0 && have > 1 {
		out[i].Notes = append(out[i].Notes[:number-1], out[i].Notes[number:]...)
		return out, nil
	}
	return append(out[:i], out[i+1:]...), nil
}

func (n Notes) clone() Notes {
	out := make(Notes, len(n))
	for i, a := range n {
		out[i] = AppNotes{App: a.App, Notes: append([]string(nil), a.Notes...)}
	}
	return out
}

func (n Notes) find(app string) int {
	key := appKey(app)
	for i, a := range n {
		if appKey(a.App) == key {
			return i
		}
	}
	return -1
}

// appKey is what makes two app names the same: "Notepad", "notepad.exe" and " NOTEPAD " are one
// app. Nothing fuzzier, so notes for "Mail" never reach "Mailspring".
func appKey(app string) string {
	k := strings.ToLower(strings.TrimSpace(app))
	for _, suffix := range []string{".exe", ".app", ".desktop"} {
		if short, ok := strings.CutSuffix(k, suffix); ok && short != "" {
			return short
		}
	}
	return k
}

func (n Notes) validate() error {
	if len(n) > MaxNoteApps {
		return fmt.Errorf("notes cover %d apps; the limit is %d", len(n), MaxNoteApps)
	}
	seen := map[string]bool{}
	for _, a := range n {
		if err := checkLine("app name", a.App, MaxAppNameLen); err != nil {
			return err
		}
		key := appKey(a.App)
		if seen[key] {
			return fmt.Errorf("notes for %q appear twice", a.App)
		}
		seen[key] = true
		if len(a.Notes) == 0 {
			return fmt.Errorf("%q has no notes", a.App)
		}
		if len(a.Notes) > MaxNotesPerApp {
			return fmt.Errorf("%q has %d notes; the limit is %d per app", a.App, len(a.Notes), MaxNotesPerApp)
		}
		for _, line := range a.Notes {
			if err := checkLine("note", line, MaxNoteLen); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkLine accepts one non-blank line of printable text. These lines are laid out in the
// message to the agent, so a line break could pass for a line fazai wrote.
func checkLine(what, s string, max int) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("the %s is empty", what)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("the %s is not valid text", what)
	}
	if n := utf8.RuneCountInString(s); n > max {
		return fmt.Errorf("the %s is %d characters long; the limit is %d", what, n, max)
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return fmt.Errorf("the %s must be one line of plain text", what)
		}
	}
	return nil
}

// loadMemory reads p into v, which check then validates. A missing file leaves v as it is and
// skips check.
func loadMemory(p privatePath, what string, v any, check func() error) error {
	data, err := readPrivateFile(p, maxMemorySize)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := decodeObject(data, what, v); err != nil {
		return fmt.Errorf("config: %s: %w", p.path(), err)
	}
	if err := check(); err != nil {
		return fmt.Errorf("config: %s: %w", p.path(), err)
	}
	return nil
}

func saveMemory(p privatePath, what string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode %s: %w", what, err)
	}
	if data = append(data, '\n'); len(data) > maxMemorySize {
		return fmt.Errorf("config: encoded %s are %d bytes, over the %d-byte limit", what, len(data), maxMemorySize)
	}
	return writePrivateFile(p, what, data)
}
