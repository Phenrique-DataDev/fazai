//go:build !windows

package health

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// chmodPrivate narrows an injected folder to 0700, as before the Windows port.
func chmodPrivate(dir string) error { return os.Chmod(dir, 0o700) }

// claudePrivateTree is the empty working directory for the Claude check: os.MkdirTemp unless a
// test injects mk, as before the Windows port.
func claudePrivateTree(_ []string, mk func(dir, pattern string) (string, error)) (*privateTree, error) {
	if mk == nil {
		mk = os.MkdirTemp
	}
	return injectedTree(mk)
}

// verifyPrivateFolder adds nothing on Linux: the tree is a 0700 folder on a verified memory
// filesystem, and the Codex login there is a link, never a copy.
func verifyPrivateFolder(string) error { return nil }

// errDetail is the Detail for a storage, lookup or start error: on Linux the error itself, as
// before the Windows port.
func errDetail(err error) string { return err.Error() }

// cleanupDetail is a failed cleanup's detail on Linux: the error without its path.
func cleanupDetail(err error) string { return pathless(err).Error() }

// pathless drops the path from a file-system error; any other error is kept as is.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}
