package ipc

import (
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const notRunningText = "fazai is not running (start it with `fazai`)"

// maxUnixSocketPath is the longest socket path in bytes: sun_path holds 104 with its NUL.
const maxUnixSocketPath = 103

// defaultSocketPath is fazai's own folder in ~/Library/Application Support, which macOS never
// cleans up behind a running daemon as it does with the temporary folder.
func defaultSocketPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), fmt.Sprintf("fazai-%d", os.Getuid()), "run", "fazai.sock")
	}
	return filepath.Join(home, "Library", "Application Support", "fazai", "run", "fazai.sock")
}

// samePeer serves only processes with the daemon's own uid, read with LOCAL_PEERCRED: the
// effective uid of the process that connected, taken when it did.
func samePeer(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *unix.Xucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return false
	}
	return int(cred.Uid) == os.Getuid()
}
