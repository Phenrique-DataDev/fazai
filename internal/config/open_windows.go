//go:build windows

package config

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// openNoFollow opens path for reading, refusing a symlink or junction. The reparse point itself
// is opened, never its target, so the check and the read are on the same file.
func openNoFollow(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("config: %s is a symlink", path)
	}
	return os.NewFile(uintptr(h), path), nil
}

// xdgDir resolves fazai's folder on Windows: settings roam with the profile (%APPDATA%), history
// stays on this computer (%LOCALAPPDATA%), the split Windows apps use for the two XDG roles.
func xdgDir(injected, env, _ string) (string, error) {
	if injected != "" {
		if !filepath.IsAbs(injected) {
			return "", fmt.Errorf("config: directory %q is not absolute", injected)
		}
		return filepath.Clean(injected), nil
	}
	// An absolute XDG variable still wins, as on Linux: it is how tests, portable installs and
	// MSYS2/Cygwin shells point fazai elsewhere. Unset or relative falls back to the profile.
	if v := os.Getenv(env); v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, "fazai"), nil
	}
	base, err := os.UserConfigDir()
	if env == "XDG_STATE_HOME" {
		base, err = os.UserCacheDir()
	}
	if err != nil {
		return "", fmt.Errorf("config: cannot resolve the profile folder for %s: %w", env, err)
	}
	return filepath.Join(base, "fazai"), nil
}

// syncDir has no Windows counterpart: a directory cannot be flushed through a handle. The data
// file is flushed before the rename, and NTFS journals the rename itself.
func syncDir(string) error { return nil }
