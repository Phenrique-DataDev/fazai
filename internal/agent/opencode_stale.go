package agent

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

const (
	openCodeSessionMemoryPrefix = "fazai-opencode-session-"
	openCodeSessionLockName     = ".fazai-opencode-session.lock"
	openCodeSessionLockMagic    = "fazai-opencode-session-lock-v1"
	openCodeSessionTokenHexLen  = 32
	openCodeSessionMaxTreeDepth = 64
)

// CleanupStaleOpenCodeDirs removes abandoned per-session OpenCode private roots left by a
// crashed session: on Linux from the caller's verified XDG_RUNTIME_DIR memory filesystem, on
// Windows from LOCALAPPDATA\fazai\private. A root is removed only when it is a verified private
// directory holding a valid session marker that no live session holds locked. Malformed, live,
// unsafe or foreign candidates are left untouched. On macOS, where OpenCode is refused, it clears
// every private tree a crash left on disk, Codex's included.
func CleanupStaleOpenCodeDirs(baseEnv []string) error {
	return cleanStaleOpenCodeDirs(baseEnv)
}

func isOpenCodeSessionDirName(name string) bool {
	return len(name) > len(openCodeSessionMemoryPrefix) &&
		strings.HasPrefix(name, openCodeSessionMemoryPrefix) &&
		!strings.ContainsAny(name, "/\x00")
}

// newOpenCodeMarkerContents returns a fresh random token and the exact marker bytes holding it.
func newOpenCodeMarkerContents() (string, []byte, error) {
	var tokenBytes [16]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return "", nil, fmt.Errorf("agent: create OpenCode session lock token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes[:])
	return token, []byte(openCodeSessionLockMagic + " " + token + "\n"), nil
}

// readOpenCodeMarker reads one byte more than a valid marker can hold, so an oversized marker
// is detected without reading it whole.
func readOpenCodeMarker(marker io.Reader) ([]byte, error) {
	limit := int64(len(openCodeSessionLockMagic) + 1 + openCodeSessionTokenHexLen + 1 + 1)
	return io.ReadAll(io.LimitReader(marker, limit))
}

func validOpenCodeMarker(contents []byte) bool {
	prefix := openCodeSessionLockMagic + " "
	wantLen := len(prefix) + openCodeSessionTokenHexLen + 1
	if len(contents) != wantLen || !strings.HasPrefix(string(contents), prefix) || contents[len(contents)-1] != '\n' {
		return false
	}
	for _, c := range contents[len(prefix) : len(contents)-1] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
