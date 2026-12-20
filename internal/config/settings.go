// Package config stores fazai's settings under the XDG config directory
// ($XDG_CONFIG_HOME/fazai/settings.json, default ~/.config) and conversation history
// under the XDG state directory ($XDG_STATE_HOME/fazai/history/, default
// ~/.local/state). Files are 0600 inside a 0700 directory, and writes go through a temp
// file + rename: a symlinked file is replaced, never written through, and a crash
// never leaves a half-written file. Symlinks are never followed: a symlinked file
// is rejected on load (alongside FIFOs and other non-regular files, without blocking) and
// replaced on save, and a symlinked final dir makes the save fail rather than write
// outside the configured location.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/core"
)

const settingsFile = "settings.json"

// maxSettingsSize bounds a plausible settings file; bigger means corrupt, not more settings.
const maxSettingsSize = 1 << 20

// Dirs overrides the directories a Store uses. An empty field resolves to its XDG default.
type Dirs struct {
	Config string // settings; default $XDG_CONFIG_HOME/fazai or ~/.config/fazai
	State  string // history; default $XDG_STATE_HOME/fazai or ~/.local/state/fazai
}

// Store keeps fazai's on-disk state. Store is not safe for concurrent use; the
// orchestrator serializes calls through its persistence worker.
type Store struct {
	configDir string
	stateDir  string
}

// New resolves dirs to the directories the Store will use. An injected dir must be
// absolute; a relative XDG environment value is ignored, as the spec requires.
func New(dirs Dirs) (*Store, error) {
	cfg, err := xdgDir(dirs.Config, "XDG_CONFIG_HOME", ".config")
	if err != nil {
		return nil, err
	}
	st, err := xdgDir(dirs.State, "XDG_STATE_HOME", ".local/state")
	if err != nil {
		return nil, err
	}
	return &Store{configDir: cfg, stateDir: st}, nil
}

// SettingsPath is the file LoadSettings and SaveSettings use.
func (s *Store) SettingsPath() string {
	return filepath.Join(s.configDir, settingsFile)
}

// LoadSettings reads settings.json, applying each present field over core.DefaultSettings:
// explicit false and zero values are kept, omitted fields stay at their defaults, and
// unknown fields are ignored so newer versions' settings still load. A missing file yields
// the defaults. A malformed or invalid file yields the defaults plus an error naming the
// file and the problem.
func (s *Store) LoadSettings() (core.Settings, error) {
	path := s.SettingsPath()
	data, err := readPrivateFile(path, maxSettingsSize)
	if errors.Is(err, fs.ErrNotExist) {
		return core.DefaultSettings(), nil
	}
	if err != nil {
		return core.DefaultSettings(), err
	}
	set := core.DefaultSettings()
	if err := decodeSettings(data, &set); err != nil {
		return core.DefaultSettings(), fmt.Errorf("config: %s: %w", path, err)
	}
	if err := Validate(set); err != nil {
		return core.DefaultSettings(), fmt.Errorf("config: %s: %w", path, err)
	}
	return set, nil
}

// readPrivateFile reads path without following symlinks and without ever blocking:
// O_NOFOLLOW rejects a symlinked file outright, O_NONBLOCK keeps a FIFO open from
// waiting on a writer, and the regular-file check plus the bounded reader keep races and
// growth from escaping the size cap.
func readPrivateFile(path string, limit int64) ([]byte, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("config: %s is not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("config: %s is too large (limit %d bytes)", path, limit)
	}
	return data, nil
}

func decodeSettings(data []byte, set *core.Settings) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 {
		return errors.New("settings file is empty")
	} else if trimmed[0] != '{' {
		return errors.New("settings must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(set); err != nil {
		return fmt.Errorf("cannot parse settings: %w", err)
	}
	var extra any
	switch err := dec.Decode(&extra); {
	case err == nil:
		return errors.New("unexpected data after the settings object")
	case err != io.EOF:
		return fmt.Errorf("cannot parse settings: %w", err)
	}
	return nil
}

// SaveSettings validates set, then writes it atomically and privately: a 0600 temp file in
// the config dir is synced, renamed over settings.json (replacing any symlink rather than
// writing through it), and the directory is synced. The config dir itself must be a real
// directory — a symlink or other non-directory is rejected so writes cannot land outside
// the configured location. A body that would exceed maxSettingsSize is rejected before
// anything on disk changes.
func (s *Store) SaveSettings(set core.Settings) error {
	if err := Validate(set); err != nil {
		return err
	}
	data, err := json.MarshalIndent(set, "", "  ")
	if err != nil {
		return fmt.Errorf("config: encode settings: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxSettingsSize {
		return fmt.Errorf("config: encoded settings are %d bytes, over the %d-byte limit", len(data), maxSettingsSize)
	}
	return writePrivateFile(s.configDir, s.SettingsPath(), ".settings-*.tmp", "settings", data)
}

// writePrivateFile writes data to path atomically and privately: a 0600 temp file in dir
// is synced, renamed over path (replacing any symlink rather than writing through it), and
// the directory is synced. dir itself must be a real directory — a symlink or other
// non-directory is rejected so writes cannot land outside the configured location.
// kind ("settings", "history") names the file class in errors.
func writePrivateFile(dir, path, tmpPattern, kind string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("config: create %s dir: %w", kind, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("config: stat %s dir: %w", kind, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("config: %s dir %s is a symlink; replace it with a real directory", kind, dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("config: %s is not a directory", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("config: secure %s dir: %w", kind, err)
	}
	tmp, err := os.CreateTemp(dir, tmpPattern)
	if err != nil {
		return fmt.Errorf("config: create temp %s file: %w", kind, err)
	}
	tmpName := tmp.Name()
	cleanup := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: write %s: %w", kind, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return cleanup(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return cleanup(err)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: write %s: %w", kind, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("config: replace %s: %w", path, err)
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("config: finish %s write: %w", kind, err)
	}
	return nil
}

// Validate reports the first problem in set, or nil. Empty means "use the default" only for
// fields where core documents it (model, effort, language); the enums require a real value.
func Validate(s core.Settings) error {
	switch s.Approvals {
	case core.ApproveConsequential, core.ApproveEverything, core.ApproveNothing:
	default:
		return fmt.Errorf("config: approvals %q is not one of consequential, everything, nothing", string(s.Approvals))
	}
	switch s.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("config: effort %q is not one of low, medium, high, xhigh, max", s.Effort)
	}
	if s.ContinueWithin < 0 {
		return fmt.Errorf("config: continue_within %v is negative", s.ContinueWithin)
	}
	switch s.HUDEdge {
	case "top", "bottom":
	default:
		return fmt.Errorf("config: hud_edge %q is not top or bottom", s.HUDEdge)
	}
	if err := checkNoJunk("model", s.Model, true); err != nil {
		return err
	}
	return checkNoJunk("language", s.Language, false)
}

// checkNoJunk keeps control characters out of values that are passed to command lines,
// prompts and APIs. rejectSpace additionally forbids whitespace (model names never have
// any); language hints may legitimately contain spaces.
func checkNoJunk(field, v string, rejectSpace bool) error {
	for _, r := range v {
		if unicode.IsControl(r) || (rejectSpace && unicode.IsSpace(r)) {
			return fmt.Errorf("config: %s %q contains whitespace or control characters", field, v)
		}
	}
	return nil
}
