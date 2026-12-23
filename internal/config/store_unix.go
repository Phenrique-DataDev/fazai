//go:build !windows

package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// readPrivateFile reads p without following symlinks and without ever blocking:
// O_NOFOLLOW rejects a symlinked file outright, O_NONBLOCK keeps a FIFO open from
// waiting on a writer, and the regular-file check plus the bounded reader keep races and
// growth from escaping the size cap.
func readPrivateFile(p privatePath, limit int64) ([]byte, error) {
	path := p.path()
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("config: %s is a symlink", path)
	}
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

// ensurePrivateDir creates base/sub… with mode 0700 and requires the final directory to be
// a real directory, not a symlink, so writes cannot land outside the configured location.
// kind ("settings", "history") names the file class in errors.
func ensurePrivateDir(kind, base string, sub ...string) (string, error) {
	dir := filepath.Join(append([]string{base}, sub...)...)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("config: create %s dir: %w", kind, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("config: stat %s dir: %w", kind, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return "", fmt.Errorf("config: %s dir %s is a symlink; replace it with a real directory", kind, dir)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("config: %s is not a directory", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("config: secure %s dir: %w", kind, err)
	}
	return dir, nil
}

// checkPrivateDir verifies base/sub…, when it exists, is a real directory and not a symlink,
// so reads never escape the configured location. A missing dir is fine.
func checkPrivateDir(kind, base string, sub ...string) error {
	dir := filepath.Join(append([]string{base}, sub...)...)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: stat %s dir: %w", kind, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("config: %s dir %s is a symlink; replace it with a real directory", kind, dir)
	}
	if !info.IsDir() {
		return fmt.Errorf("config: %s is not a directory", dir)
	}
	return nil
}

// writePrivateFile writes data to p atomically and privately: a 0600 temp file in p's dir
// is synced, renamed over the file (replacing any symlink rather than writing through it),
// and the directory is synced. The dir itself must be a real directory (ensurePrivateDir).
func writePrivateFile(p privatePath, kind string, data []byte) error {
	dir, err := ensurePrivateDir(kind, p.base, p.sub...)
	if err != nil {
		return err
	}
	path := p.path()
	tmp, err := os.CreateTemp(dir, "."+kind+"-*.tmp")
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

// removePrivateFile removes p when it is a regular file. A missing file is a no-op; a
// symlink, directory or other non-regular file is an error and is left alone. what names
// the file in errors ("conversation \"c1\"").
func removePrivateFile(p privatePath, what string) error {
	path := p.path()
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: stat %s: %w", what, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("config: %s is not a regular file; refusing to delete it", path)
	}
	if err := os.Remove(path); err != nil {
		// An external removal between Lstat and Remove keeps the delete idempotent.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("config: delete %s: %w", what, err)
	}
	if err := syncDir(p.dir()); err != nil {
		return fmt.Errorf("config: finish delete of %s: %w", what, err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// screenListedName lets every listed name through: on Unix a bad name is found by reading
// the file and comparing its stored id, as it always was.
func screenListedName(string, string) error { return nil }
