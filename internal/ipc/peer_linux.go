package ipc

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

const notRunningText = "fazai is not running (start it with `fazai` or `systemctl --user start fazai`)"

// defaultSocketPath is $XDG_RUNTIME_DIR/fazai/fazai.sock, or a per-uid directory under the temp
// dir when XDG_RUNTIME_DIR is unset.
func defaultSocketPath() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("fazai-%d", os.Getuid()))
	}
	return filepath.Join(dir, "fazai", "fazai.sock")
}

// maxUnixSocketPath is the longest socket path in bytes: sun_path holds 108 with its NUL.
const maxUnixSocketPath = 107

// samePeer serves only processes with the daemon's own uid, read with SO_PEERCRED.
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
