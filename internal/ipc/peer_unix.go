//go:build !windows

package ipc

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

// fallbackRuntimeDir is used when XDG_RUNTIME_DIR is unset: a per-uid directory under the temp dir.
func fallbackRuntimeDir() string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("fazai-%d", os.Getuid()))
}

func samePeer(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return false
	}
	return int(cred.Uid) == os.Getuid()
}
