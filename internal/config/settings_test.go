package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := New(Dirs{Config: filepath.Join(dir, "cfg"), State: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	return st, filepath.Join(dir, "cfg")
}

func writeSettings(t *testing.T, st *Store, body string) {
	t.Helper()
	path := st.SettingsPath()
	if _, err := ensurePrivateDir("settings", st.configDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMissingFileReturnsDefaults(t *testing.T) {
	st, _ := newStore(t)
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got != core.DefaultSettings() {
		t.Fatalf("got %+v, want defaults %+v", got, core.DefaultSettings())
	}
}

func TestLoadEmptyObjectReturnsDefaults(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, "{}")
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got != core.DefaultSettings() {
		t.Fatalf("got %+v, want defaults", got)
	}
}

func TestLoadAgentAndYolo(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, `{"agent": "codex", "approvals": "yolo"}`)
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := core.DefaultSettings()
	want.Agent = core.AgentCodex
	want.Approvals = core.ApproveYolo
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if err := st.SaveSettings(got); err != nil {
		t.Fatal(err)
	}
	back, err := st.LoadSettings()
	if err != nil || back != want {
		t.Fatalf("roundtrip: got %+v err %v, want %+v", back, err, want)
	}
}

func TestLoadPartialMergesOverDefaultsAndKeepsExplicitZero(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, `{
		"model": "opus",
		"effort": "low",
		"need_takeover": false,
		"continue_within": 0,
		"show_overlay": false
	}`)
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	want := core.DefaultSettings()
	want.Model = "opus"
	want.Effort = "low"
	want.NeedTakeover = false // explicit false must not snap back to the default true
	want.ContinueWithin = 0   // explicit zero must not snap back to 3m
	want.ShowOverlay = false  // explicit false must not snap back to the default true
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadIgnoresUnknownFields(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, `{
		"model": "opus",
		"aprovals": "nonsense",
		"future_field": {"nested": [1, 2]},
		"another": null
	}`)
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatalf("unknown fields must load for compatibility: %v", err)
	}
	want := core.DefaultSettings()
	want.Model = "opus"
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestLoadLanguageWithSpaces(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, `{"language": "portuguese brazil"}`)
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.Language != "portuguese brazil" {
		t.Fatalf("got language %q", got.Language)
	}
}

func TestSaveLoadRoundtripAndPermissions(t *testing.T) {
	st, cfgDir := newStore(t)
	in := core.Settings{
		Model:          "opus",
		Effort:         "max",
		Approvals:      core.ApproveEverything,
		NeedTakeover:   false,
		ContinueWithin: 7 * time.Minute,
		Language:       "pt-BR",
		ShowOverlay:    false,
		HUDEdge:        "bottom",
		SpeakReplies:   true,
	}
	if err := st.SaveSettings(in); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got != in {
		t.Fatalf("roundtrip mismatch: got %+v, want %+v", got, in)
	}
	assertPrivate(t, st.SettingsPath(), cfgDir)
	data, err := os.ReadFile(st.SettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "\n  \"model\": \"opus\"") {
		t.Fatalf("settings should be human-readable JSON, got %s", data)
	}
}

func TestSaveOverExistingFile(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, `{"model": "first"}`)
	second := core.DefaultSettings()
	second.Model = "second"
	if err := st.SaveSettings(second); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadSettings()
	if err != nil || got.Model != "second" {
		t.Fatalf("got %q err %v, want second", got.Model, err)
	}
}

func TestSaveDoesNotWriteThroughSymlink(t *testing.T) {
	st, _ := newStore(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"model": "linked"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSettings(t, st, `{"model": "old"}`)
	if err := os.Remove(st.SettingsPath()); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, st.SettingsPath())

	set := core.DefaultSettings()
	set.Model = "written"
	if err := st.SaveSettings(set); err != nil {
		t.Fatal(err)
	}
	linked, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(linked) != `{"model": "linked"}` {
		t.Fatalf("symlink target was written through: %s", linked)
	}
	info, err := os.Lstat(st.SettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("settings.json should be a regular file after save, mode %v", info.Mode())
	}
	got, err := st.LoadSettings()
	if err != nil || got.Model != "written" {
		t.Fatalf("got %q err %v, want written", got.Model, err)
	}
}

func TestLoadRejectsSymlink(t *testing.T) {
	st, _ := newStore(t)
	target := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(target, []byte(`{"hud_edge": "bottom"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ensurePrivateDir("settings", st.configDir); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, st.SettingsPath())
	got, err := st.LoadSettings()
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink rejection, got err %v", err)
	}
	if got != core.DefaultSettings() {
		t.Fatalf("on error settings must be defaults, got %+v", got)
	}
}

func TestSaveRejectsSymlinkedConfigDir(t *testing.T) {
	// A symlinked final config dir would write and chmod outside the configured location;
	// the save must fail instead. Symlinked parent components stay allowed.
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "cfg")
	symlink(t, target, link)
	st, err := New(Dirs{Config: link})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(core.DefaultSettings()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink rejection, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, settingsFile)); !os.IsNotExist(err) {
		t.Fatalf("no file may be written through a symlinked dir: %v", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
		t.Fatalf("linked dir mode changed to %v; chmod must not have run", info.Mode().Perm())
	}
}

func TestSaveRejectsOversizedBody(t *testing.T) {
	// A save whose encoding exceeds maxSettingsSize would create a file LoadSettings later
	// rejects as corrupt; fail before touching disk and keep the previous file.
	st, _ := newStore(t)
	writeSettings(t, st, `{"model": "original"}`)
	big := core.DefaultSettings()
	big.Model = strings.Repeat("m", maxSettingsSize)
	if err := st.SaveSettings(big); err == nil || !strings.Contains(err.Error(), "over the") {
		t.Fatalf("want oversize rejection, got %v", err)
	}
	got, err := st.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if got.Model != "original" {
		t.Fatalf("previous settings must survive a rejected save, got model %q", got.Model)
	}
}

func TestLoadMalformed(t *testing.T) {
	cases := map[string]string{
		"truncated":       `{"model": "op`,
		"empty":           ``,
		"array":           `[]`,
		"null":            `null`,
		"scalar":          `"just a string"`,
		"trailing":        `{"model": "a"} {"model": "b"}`,
		"wrong type":      `{"approvals": 7, "need_takeover": "yes"}`,
		"bad approvals":   `{"approvals": "sometimes"}`,
		"empty approvals": `{"approvals": ""}`,
		"bad agent":       `{"agent": "gemini"}`,
		"bad effort":      `{"effort": "ludicrous"}`,
		"bad hud edge":    `{"hud_edge": "left"}`,
		"empty hud edge":  `{"hud_edge": ""}`,
		"negative wait":   `{"continue_within": -5}`,
		"model spaces":    `{"model": "some model"}`,
		"language junk":   `{"language": "en\nUS"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			st, _ := newStore(t)
			writeSettings(t, st, body)
			got, err := st.LoadSettings()
			if err == nil {
				t.Fatalf("malformed settings %q loaded without error", body)
			}
			if !strings.Contains(err.Error(), st.SettingsPath()) {
				t.Fatalf("error should name the file: %v", err)
			}
			if got != core.DefaultSettings() {
				t.Fatalf("on error settings must be defaults, got %+v", got)
			}
		})
	}
}

func TestLoadTooLarge(t *testing.T) {
	st, _ := newStore(t)
	writeSettings(t, st, `{"model": "x"}`+strings.Repeat(" ", maxSettingsSize))
	if _, err := st.LoadSettings(); err == nil || !strings.Contains(err.Error(), tooLargeText) {
		t.Fatalf("want too-large error, got %v", err)
	}
}

func TestLoadRejectsNonRegularFile(t *testing.T) {
	st, _ := newStore(t)
	if _, err := ensurePrivateDir("settings", st.configDir); err != nil {
		t.Fatal(err)
	}
	mkfifo(t, st.SettingsPath())
	done := make(chan error, 1)
	go func() {
		_, err := st.LoadSettings()
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("want not-a-regular-file error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("LoadSettings blocked on a FIFO")
	}
}

func TestSaveFailureLeavesNoTempFile(t *testing.T) {
	st, cfgDir := newStore(t)
	// settings.json as a directory makes the rename fail after the temp write.
	if _, err := ensurePrivateDir("settings", st.configDir, settingsFile); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(core.DefaultSettings()); err == nil {
		t.Fatal("save over a directory must fail")
	}
	assertNoTemp(t, cfgDir)
}

func TestSaveFailureReadOnlyParent(t *testing.T) {
	posixOnly(t)
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission bits")
	}
	// cfgDir does not exist and its parent refuses writes, so MkdirAll fails.
	parent := t.TempDir()
	cfgDir := filepath.Join(parent, "cfg")
	st, err := New(Dirs{Config: cfgDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	if err := st.SaveSettings(core.DefaultSettings()); err == nil {
		t.Fatal("save without a writable parent must fail")
	}
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("no dir should exist after a failed save: %v", err)
	}
}

func TestSaveFailureConfigDirIsFile(t *testing.T) {
	// A regular file where the config dir belongs also fails the save.
	st, cfgDir := newStore(t)
	if err := os.WriteFile(cfgDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(core.DefaultSettings()); err == nil {
		t.Fatal("save with a file as the config dir must fail")
	}
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		// .fazai- is the Windows temp name (winsys.WritePrivateFile).
		if strings.HasPrefix(e.Name(), ".settings-") || strings.HasPrefix(e.Name(), ".fazai-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestSaveRejectsInvalidSettings(t *testing.T) {
	st, _ := newStore(t)
	bad := core.DefaultSettings()
	bad.Approvals = "ask-nicely"
	if err := st.SaveSettings(bad); err == nil {
		t.Fatal("invalid settings must not reach disk")
	}
	if _, err := os.Stat(st.SettingsPath()); !os.IsNotExist(err) {
		t.Fatalf("no file should exist after a rejected save: %v", err)
	}
}

func TestNewDirsResolution(t *testing.T) {
	if _, err := New(Dirs{Config: "relative/dir"}); err == nil {
		t.Fatal("a relative injected dir must be rejected")
	}
	abs := t.TempDir()
	st, err := New(Dirs{Config: abs})
	if err != nil {
		t.Fatal(err)
	}
	if st.SettingsPath() != filepath.Join(abs, settingsFile) {
		t.Fatalf("unexpected settings path %s", st.SettingsPath())
	}
}

func TestNewXDGEnv(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	st, err := New(Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(xdg, "fazai", settingsFile)
	if st.SettingsPath() != want {
		t.Fatalf("got %s, want %s", st.SettingsPath(), want)
	}
}

func TestNewNoHome(t *testing.T) {
	posixOnly(t)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")
	if _, err := New(Dirs{}); err == nil {
		t.Fatal("resolving with neither XDG nor HOME must fail")
	}
}

func TestValidate(t *testing.T) {
	ok := core.DefaultSettings()
	if err := Validate(ok); err != nil {
		t.Fatalf("defaults must validate: %v", err)
	}
	ok.Effort = "xhigh"
	ok.Model = "claude-sonnet-4-5"
	ok.Language = "portuguese brazil"
	ok.HUDEdge = "bottom"
	if err := Validate(ok); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	for _, agent := range []core.AgentKind{"", core.AgentClaude, core.AgentCodex, core.AgentOpenCode} {
		ok.Agent = agent
		if err := Validate(ok); err != nil {
			t.Fatalf("agent %q rejected: %v", agent, err)
		}
	}
	ok.Agent = ""
	ok.Approvals = core.ApproveYolo
	if err := Validate(ok); err != nil {
		t.Fatalf("yolo approvals rejected: %v", err)
	}
	bads := []func(*core.Settings){
		func(s *core.Settings) { s.Agent = "gemini" },
		func(s *core.Settings) { s.Agent = "chatgpt" },
		func(s *core.Settings) { s.Approvals = "ask-nicely" },
		func(s *core.Settings) { s.Effort = "ultra" },
		func(s *core.Settings) { s.ContinueWithin = -time.Second },
		func(s *core.Settings) { s.HUDEdge = "side" },
		func(s *core.Settings) { s.Model = "a b" },
		func(s *core.Settings) { s.Model = "x\ny" },
		func(s *core.Settings) { s.Language = "en\x01US" },
	}
	for i, bad := range bads {
		s := core.DefaultSettings()
		bad(&s)
		if err := Validate(s); err == nil {
			t.Fatalf("case %d: invalid settings passed validation", i)
		}
	}
}
