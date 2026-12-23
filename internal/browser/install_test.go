//go:build !windows

package browser

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInstallAllWritesWrapperAndManifests(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai bin's"))

	paths, err := Install(root, exe, "all")
	if err != nil {
		t.Fatalf("Install all: %v", err)
	}
	wantWrapper := filepath.Join(root, "fazai", "browser-host")
	var wantPaths []string
	for _, dir := range allBrowserDirs {
		wantPaths = append(wantPaths, filepath.Join(root, dir, "NativeMessagingHosts", HostName+".json"))
	}
	if !slices.Equal(paths, wantPaths) {
		t.Fatalf("paths = %q, want %q", paths, wantPaths)
	}

	wrapper, err := os.ReadFile(wantWrapper)
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	wantScript := "#!/bin/sh\nexec " + installShellQuote(exe) + " browser-host \"$@\"\n"
	if string(wrapper) != wantScript {
		t.Errorf("wrapper = %q, want %q", wrapper, wantScript)
	}
	assertInstallMode(t, wantWrapper, 0o700)
	assertInstallMode(t, filepath.Join(root, "fazai"), 0o700)

	for _, path := range wantPaths {
		manifest := readInstallManifest(t, path)
		if manifest.Name != HostName {
			t.Errorf("%s: name = %q, want %q", path, manifest.Name, HostName)
		}
		if manifest.Description == "" {
			t.Errorf("%s: empty description", path)
		}
		if manifest.Path != wantWrapper {
			t.Errorf("%s: path = %q, want %q", path, manifest.Path, wantWrapper)
		}
		if manifest.Type != "stdio" {
			t.Errorf("%s: type = %q, want stdio", path, manifest.Type)
		}
		wantOrigin := "chrome-extension://" + ExtensionID + "/"
		if !slices.Equal(manifest.AllowedOrigins, []string{wantOrigin}) {
			t.Errorf("%s: allowed_origins = %q, want [%q]", path, manifest.AllowedOrigins, wantOrigin)
		}
		assertInstallMode(t, path, 0o600)
	}
}

func TestInstallSingleBrowser(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	paths, err := Install(root, exe, "brave")
	if err != nil {
		t.Fatalf("Install brave: %v", err)
	}
	want := []string{filepath.Join(root, braveDir, "NativeMessagingHosts", HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	if _, err := os.Lstat(filepath.Join(root, chromiumDir)); !os.IsNotExist(err) {
		t.Errorf("single-browser install touched chromium config: %v", err)
	}
}

func TestInstallResolvesExecutableSymlink(t *testing.T) {
	root := t.TempDir()
	real := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "real-fazai"))
	linkDir := t.TempDir()
	link := filepath.Join(linkDir, "fazai-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink executable: %v", err)
	}

	if _, err := Install(root, link, "chromium"); err != nil {
		t.Fatalf("Install through executable symlink: %v", err)
	}
	wrapper, err := os.ReadFile(filepath.Join(root, "fazai", "browser-host"))
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	if !strings.Contains(string(wrapper), installShellQuote(real)) {
		t.Errorf("wrapper %q does not use resolved executable %q", wrapper, real)
	}
	if strings.Contains(string(wrapper), link) {
		t.Errorf("wrapper %q still uses executable symlink %q", wrapper, link)
	}
}

func TestInstallRejectsRelativeHomeFallback(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "relative-config")
	t.Setenv("HOME", "relative-home")
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	if _, err := Install("", exe, "chrome"); err == nil || !strings.Contains(err.Error(), "home directory") || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("relative HOME fallback error = %v, want an absolute-home error", err)
	}
}

func TestInstallPreservesExistingDirectoryModes(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))
	wrapperDir := filepath.Join(root, "fazai")
	hostDir := filepath.Join(root, chromiumDir, "NativeMessagingHosts")
	for _, dir := range []string{wrapperDir, hostDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatalf("chmod %s: %v", dir, err)
		}
	}

	if _, err := Install(root, exe, "chromium"); err != nil {
		t.Fatalf("Install: %v", err)
	}
	for _, dir := range []string{wrapperDir, hostDir} {
		assertInstallMode(t, dir, 0o755)
	}
	assertInstallMode(t, filepath.Join(wrapperDir, "browser-host"), 0o700)
	assertInstallMode(t, filepath.Join(hostDir, HostName+".json"), 0o600)
}

func TestInstallSupportsSymlinkedConfigDirectory(t *testing.T) {
	base := t.TempDir()
	realRoot := filepath.Join(base, "real-config")
	if err := os.Mkdir(realRoot, 0o700); err != nil {
		t.Fatalf("create real config root: %v", err)
	}
	linkRoot := filepath.Join(base, "config-link")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatalf("symlink config root: %v", err)
	}
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	paths, err := Install(linkRoot, exe, "chrome")
	if err != nil {
		t.Fatalf("Install through symlinked config root: %v", err)
	}
	want := []string{filepath.Join(linkRoot, chromeDir, "NativeMessagingHosts", HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	realManifest := filepath.Join(realRoot, chromeDir, "NativeMessagingHosts", HostName+".json")
	if _, err := os.Stat(realManifest); err != nil {
		t.Errorf("manifest was not written through the config symlink: %v", err)
	}
	manifest := readInstallManifest(t, realManifest)
	wantWrapper := filepath.Join(linkRoot, "fazai", "browser-host")
	if manifest.Path != wantWrapper {
		t.Errorf("manifest wrapper path = %q, want configured path %q", manifest.Path, wantWrapper)
	}
}

func TestInstallSupportsSymlinkedNativeMessagingHostsDir(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))
	browserDir := filepath.Join(root, chromiumDir)
	if err := os.MkdirAll(browserDir, 0o700); err != nil {
		t.Fatalf("create browser dir: %v", err)
	}
	realHosts := filepath.Join(t.TempDir(), "real-native-hosts")
	if err := os.Mkdir(realHosts, 0o755); err != nil {
		t.Fatalf("create real native hosts dir: %v", err)
	}
	if err := os.Chmod(realHosts, 0o755); err != nil {
		t.Fatalf("chmod real native hosts dir: %v", err)
	}
	linkHosts := filepath.Join(browserDir, "NativeMessagingHosts")
	if err := os.Symlink(realHosts, linkHosts); err != nil {
		t.Fatalf("symlink native hosts dir: %v", err)
	}

	paths, err := Install(root, exe, "chromium")
	if err != nil {
		t.Fatalf("Install through symlinked NativeMessagingHosts: %v", err)
	}
	want := []string{filepath.Join(linkHosts, HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	realManifest := filepath.Join(realHosts, HostName+".json")
	manifest := readInstallManifest(t, realManifest)
	if manifest.Name != HostName {
		t.Errorf("manifest written through symlink has name %q, want %q", manifest.Name, HostName)
	}
	assertInstallMode(t, realManifest, 0o600)
	assertInstallMode(t, realHosts, 0o755)
}

func TestInstallReplacesTargetSymlinks(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))
	victim := filepath.Join(t.TempDir(), "victim")
	const victimText = "do not overwrite\n"
	if err := os.WriteFile(victim, []byte(victimText), 0o600); err != nil {
		t.Fatalf("write victim: %v", err)
	}

	wrapper := filepath.Join(root, "fazai", "browser-host")
	manifest := filepath.Join(root, chromiumDir, "NativeMessagingHosts", HostName+".json")
	for _, path := range []string{wrapper, manifest} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatalf("create %s: %v", filepath.Dir(path), err)
		}
		if err := os.Symlink(victim, path); err != nil {
			t.Fatalf("symlink %s: %v", path, err)
		}
	}

	if _, err := Install(root, exe, "chromium"); err != nil {
		t.Fatalf("Install over target symlinks: %v", err)
	}
	for _, path := range []string{wrapper, manifest} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("%s is still a symlink", path)
		}
	}
	data, err := os.ReadFile(victim)
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if string(data) != victimText {
		t.Errorf("victim = %q, want %q", data, victimText)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))

	first, err := Install(root, exe, "chromium")
	if err != nil {
		t.Fatalf("first Install: %v", err)
	}
	wrapperPath := filepath.Join(root, "fazai", "browser-host")
	firstWrapper, err := os.ReadFile(wrapperPath)
	if err != nil {
		t.Fatalf("read first wrapper: %v", err)
	}
	firstManifest, err := os.ReadFile(first[0])
	if err != nil {
		t.Fatalf("read first manifest: %v", err)
	}

	second, err := Install(root, exe, "chromium")
	if err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if !slices.Equal(first, second) {
		t.Errorf("second paths = %q, first %q", second, first)
	}
	secondWrapper, err := os.ReadFile(wrapperPath)
	if err != nil {
		t.Fatalf("read second wrapper: %v", err)
	}
	secondManifest, err := os.ReadFile(second[0])
	if err != nil {
		t.Fatalf("read second manifest: %v", err)
	}
	if string(secondWrapper) != string(firstWrapper) || string(secondManifest) != string(firstManifest) {
		t.Error("repeated install changed file contents")
	}
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(d.Name(), ".tmp-") {
			t.Errorf("temporary install file left behind: %s", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk config root: %v", err)
	}
}

func TestInstallReturnsPartialPathsOnFailure(t *testing.T) {
	root := t.TempDir()
	exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))
	if err := os.WriteFile(filepath.Join(root, chromiumDir), []byte("not a directory"), 0o600); err != nil {
		t.Fatalf("write chromium blocker: %v", err)
	}

	paths, err := Install(root, exe, "all")
	if err == nil {
		t.Fatal("Install succeeded with chromium config blocked")
	}
	want := []string{filepath.Join(root, chromeDir, "NativeMessagingHosts", HostName+".json")}
	if !slices.Equal(paths, want) {
		t.Errorf("partial paths = %q, want %q", paths, want)
	}
	if _, err := os.Stat(want[0]); err != nil {
		t.Errorf("successful partial manifest missing: %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(root, "net.imput.helium")); !os.IsNotExist(statErr) {
		t.Errorf("install continued after failure: %v", statErr)
	}
}

func TestInstallValidation(t *testing.T) {
	t.Run("config directory", func(t *testing.T) {
		exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))
		if _, err := Install("relative-config", exe, "chrome"); err == nil || !strings.Contains(err.Error(), "not absolute") {
			t.Errorf("relative config directory error = %v", err)
		}
	})

	t.Run("browser", func(t *testing.T) {
		for _, name := range []string{"", "firefox", "Chrome", "chrome "} {
			root := t.TempDir()
			exe := writeInstallTestExecutable(t, filepath.Join(t.TempDir(), "fazai"))
			if _, err := Install(root, exe, name); err == nil || !strings.Contains(err.Error(), "chrome, chromium, helium, brave, all") {
				t.Errorf("browser %q error = %v", name, err)
			}
			if _, err := os.Lstat(filepath.Join(root, "fazai")); !os.IsNotExist(err) {
				t.Errorf("browser %q wrote wrapper before validation failed: %v", name, err)
			}
		}
	})

	t.Run("executable", func(t *testing.T) {
		dir := t.TempDir()
		notExec := filepath.Join(dir, "not-executable")
		if err := os.WriteFile(notExec, []byte("x"), 0o600); err != nil {
			t.Fatalf("write non-executable: %v", err)
		}
		for _, tc := range []struct {
			name string
			path string
			want string
		}{
			{"empty", "", "empty"},
			{"relative", "bin/fazai", "not absolute"},
			{"missing", filepath.Join(dir, "missing"), "resolve executable"},
			{"directory", dir, "not a regular file"},
			{"not executable", notExec, "no execute permission"},
			{"control characters", filepath.Join(dir, "fa\nzai"), "control characters"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				if _, err := Install(root, tc.path, "chrome"); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("Install error = %v, want substring %q", err, tc.want)
				}
				if _, err := os.Lstat(filepath.Join(root, "fazai")); !os.IsNotExist(err) {
					t.Errorf("wrote wrapper before validation failed: %v", err)
				}
			})
		}
	})
}

func TestInstallShellQuote(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"/opt/fazai", "'/opt/fazai'"},
		{"/opt/fazai bin/fazai", "'/opt/fazai bin/fazai'"},
		{"/opt/fa'zai/fazai", `'/opt/fa'\''zai/fazai'`},
		{"", "''"},
	} {
		if got := installShellQuote(tc.in); got != tc.want {
			t.Errorf("installShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func writeInstallTestExecutable(t *testing.T, path string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatalf("write executable %s: %v", path, err)
	}
	// Install writes the resolved path, and macOS keeps its temporary folder behind a symlink.
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve executable %s: %v", path, err)
	}
	return resolved
}

type installTestManifest struct {
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Path           string   `json:"path"`
	Type           string   `json:"type"`
	AllowedOrigins []string `json:"allowed_origins"`
}

func readInstallManifest(t *testing.T, path string) installTestManifest {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest %s: %v", path, err)
	}
	var manifest installTestManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("parse manifest %s: %v", path, err)
	}
	return manifest
}

func assertInstallMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s mode = %o, want %o", path, got, want)
	}
}
