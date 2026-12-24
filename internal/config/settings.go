// Package config stores fazai's settings and conversation history. On Linux
// settings live under the XDG config directory ($XDG_CONFIG_HOME/fazai/settings.json,
// default ~/.config) and history under the XDG state directory ($XDG_STATE_HOME/fazai/history/,
// default ~/.local/state). Files are 0600 inside a 0700 directory, and writes go through a temp
// file + rename: a symlinked file is replaced, never written through, and a crash never leaves
// a half-written file. Symlinks are never followed: a symlinked file is rejected on load
// (alongside FIFOs and other non-regular files, without blocking) and replaced on save, and a
// symlinked final dir makes the save fail rather than write outside the configured location.
//
// On macOS both live in ~/Library/Application Support/fazai, with the same file rules.
//
// On Windows settings roam with the profile (%APPDATA%\fazai) and history stays on this
// computer (%LOCALAPPDATA%\fazai\history). Every directory fazai keeps there has a protected
// DACL granting only the current user, every read and write walks it without following
// reparse points, and anything shared with another account is refused rather than trusted.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/core"
)

const settingsFile = "settings.json"

// maxSettingsSize bounds a plausible settings file; bigger means corrupt, not more settings.
const maxSettingsSize = 1 << 20

// Dirs overrides the directories a Store uses. An empty field resolves to its platform
// default: the XDG directory on Linux, Application Support on macOS, the profile folder on Windows.
type Dirs struct {
	Config string // settings; default $XDG_CONFIG_HOME/fazai or ~/.config/fazai (Windows: %APPDATA%\fazai)
	State  string // history; default $XDG_STATE_HOME/fazai or ~/.local/state/fazai (Windows: %LOCALAPPDATA%\fazai)
}

// dirRole names where one Store directory comes from on each platform. An absolute XDG
// variable wins everywhere; otherwise Linux falls back under $HOME, macOS to Application
// Support and Windows to the profile folder variable.
type dirRole struct {
	xdgEnv     string // XDG_CONFIG_HOME or XDG_STATE_HOME
	homeSuffix string // Linux fallback under $HOME
	profileEnv string // Windows fallback: APPDATA (roams) or LOCALAPPDATA (stays on this computer)
}

var (
	configRole = dirRole{xdgEnv: "XDG_CONFIG_HOME", homeSuffix: ".config", profileEnv: "APPDATA"}
	stateRole  = dirRole{xdgEnv: "XDG_STATE_HOME", homeSuffix: ".local/state", profileEnv: "LOCALAPPDATA"}
)

// privatePath names a file inside a Store directory: base (configDir or stateDir), then the
// sub-directories, then the file name. The platform code checks the whole chain from base on.
type privatePath struct {
	base string
	sub  []string
	name string
}

func (p privatePath) dir() string {
	return filepath.Join(append([]string{p.base}, p.sub...)...)
}

func (p privatePath) path() string {
	return filepath.Join(p.dir(), p.name)
}

// Store keeps fazai's on-disk state. Store is not safe for concurrent use; the
// orchestrator serializes calls through its persistence worker.
type Store struct {
	configDir string
	stateDir  string
}

// New resolves dirs to the directories the Store will use. An injected dir must be
// absolute; a relative XDG or profile environment value is ignored, as the spec requires.
func New(dirs Dirs) (*Store, error) {
	cfg, err := resolveDir(dirs.Config, configRole)
	if err != nil {
		return nil, err
	}
	st, err := resolveDir(dirs.State, stateRole)
	if err != nil {
		return nil, err
	}
	return &Store{configDir: cfg, stateDir: st}, nil
}

func resolveDir(injected string, role dirRole) (string, error) {
	if injected != "" {
		if !filepath.IsAbs(injected) {
			return "", fmt.Errorf("config: directory %q is not absolute", injected)
		}
		return filepath.Clean(injected), nil
	}
	return defaultDir(role)
}

// SettingsPath is the file LoadSettings and SaveSettings use.
func (s *Store) SettingsPath() string {
	return s.settingsFile().path()
}

func (s *Store) settingsFile() privatePath {
	return privatePath{base: s.configDir, name: settingsFile}
}

// LoadSettings reads settings.json, applying each present field over core.DefaultSettings:
// explicit false and zero values are kept, omitted fields stay at their defaults, and
// unknown fields are ignored so newer versions' settings still load. A missing file yields
// the defaults. A malformed or invalid file yields the defaults plus an error naming the
// file and the problem.
func (s *Store) LoadSettings() (core.Settings, error) {
	path := s.SettingsPath()
	data, err := readPrivateFile(s.settingsFile(), maxSettingsSize)
	if errors.Is(err, fs.ErrNotExist) {
		return core.DefaultSettings(), nil
	}
	if err != nil {
		return core.DefaultSettings(), err
	}
	set := core.DefaultSettings()
	if err := decodeObject(data, "settings", &set); err != nil {
		return core.DefaultSettings(), fmt.Errorf("config: %s: %w", path, err)
	}
	if err := Validate(set); err != nil {
		return core.DefaultSettings(), fmt.Errorf("config: %s: %w", path, err)
	}
	return set, nil
}

// decodeObject reads exactly one JSON object into v; what names the file's content in errors.
func decodeObject(data []byte, what string, v any) error {
	if trimmed := bytes.TrimSpace(data); len(trimmed) == 0 {
		return fmt.Errorf("%s file is empty", what)
	} else if trimmed[0] != '{' {
		return fmt.Errorf("%s must be a JSON object", what)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("cannot parse %s: %w", what, err)
	}
	var extra any
	switch err := dec.Decode(&extra); {
	case err == nil:
		return fmt.Errorf("unexpected data after the %s object", what)
	case err != io.EOF:
		return fmt.Errorf("cannot parse %s: %w", what, err)
	}
	return nil
}

// SaveSettings validates set, then writes it atomically and privately (see writePrivateFile):
// a private temp file in the config dir is synced and renamed over settings.json, replacing
// any symlink rather than writing through it. The config dir itself must be a real directory,
// so writes cannot land outside the configured location. A body that would exceed
// maxSettingsSize is rejected before anything on disk changes.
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
	return writePrivateFile(s.settingsFile(), "settings", data)
}

// Validate reports the first problem in set, or nil. Empty means "use the default" only for
// fields where core documents it (agent, model, effort, language); the enums require a real
// value.
func Validate(s core.Settings) error {
	switch s.Agent {
	case "", core.AgentClaude, core.AgentCodex, core.AgentOpenCode:
	default:
		return fmt.Errorf("config: agent %q is not one of claude, codex, opencode", string(s.Agent))
	}
	switch s.Approvals {
	case core.ApproveConsequential, core.ApproveEverything, core.ApproveNothing, core.ApproveYolo:
	default:
		return fmt.Errorf("config: approvals %q is not one of consequential, everything, nothing, yolo", string(s.Approvals))
	}
	if !s.Effort.Valid() {
		return fmt.Errorf("config: effort %q is not one of low, medium, high, xhigh, max", string(s.Effort))
	}
	if s.ContinueWithin < 0 {
		return fmt.Errorf("config: continue_within %v is negative", s.ContinueWithin)
	}
	switch s.HUDEdge {
	case core.HUDTop, core.HUDBottom:
	default:
		return fmt.Errorf("config: hud_edge %q is not top or bottom", string(s.HUDEdge))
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
