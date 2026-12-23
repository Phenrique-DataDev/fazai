//go:build !windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// openCodeSessionCleanup removes the tree while the flock is still held, then releases it: a
// stale cleaner can never see this root unlocked while it still has contents.
func openCodeSessionCleanup(priv *privateDir, releaseLock func() error) func() error {
	return func() error {
		removeErr := priv.remove()
		releaseErr := releaseLock()
		return errors.Join(removeErr, releaseErr)
	}
}

// openCodeResolveError keeps Linux resolution errors exactly as they were.
func openCodeResolveError(err error) error { return err }

// openCodeCatalogExecutable is the executable the launch catalog resolves. On Linux the
// resolved prefix is the absolute executable alone.
func openCodeCatalogExecutable(_ string, cmd []string) string { return cmd[0] }

// writeOpenCodeConfig creates a config exclusively with mode 0600 and verifies the resulting
// regular file before returning. The caller's private directory cleanup removes it on error.
func writeOpenCodeConfig(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create OpenCode config: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("secure OpenCode config: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return fmt.Errorf("write OpenCode config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close OpenCode config: %w", err)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("verify OpenCode config: %w", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return fmt.Errorf("OpenCode config has mode %v, want regular 0600", st.Mode())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("OpenCode config owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("OpenCode config is owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return nil
}

// prepareOpenCodePrivateDB creates the database parent and an empty database before any CLI
// process runs. SQLite otherwise creates it through the process umask, commonly 0644; OpenCode
// chmods it later, but credentials must never exist at that mode even transiently.
func prepareOpenCodePrivateDB(path string) error {
	parent := filepath.Dir(path)
	if err := os.Mkdir(parent, 0o700); err != nil {
		return fmt.Errorf("create OpenCode private database directory: %w", err)
	}
	if err := os.Chmod(parent, 0o700); err != nil {
		return fmt.Errorf("secure OpenCode private database directory: %w", err)
	}
	if err := verifyPrivateRoot(parent); err != nil {
		return fmt.Errorf("verify OpenCode private database directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create OpenCode private login database: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("secure OpenCode private login database: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close OpenCode private login database: %w", err)
	}
	return verifyOpenCodePrivateDB(path)
}

func verifyOpenCodePrivateDB(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("agent: OpenCode private login database was not created")
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return fmt.Errorf("agent: OpenCode private login database has mode %v, want regular 0600", st.Mode())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("agent: OpenCode private login database owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("agent: OpenCode private login database is owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return nil
}
