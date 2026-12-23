package agent

import "errors"

// errOpenCodeUnsupported refuses OpenCode on macOS. It keeps every screenshot of a session inside its
// database. Linux holds that database in memory; here it would be on disk.
var errOpenCodeUnsupported = errors.New("OpenCode isn't supported on macOS because it saves screenshots to disk. Choose Claude Code or Codex in settings.")

// OpenCodeUnsupported explains why OpenCode can't run on this system; nil when it can.
func OpenCodeUnsupported() error { return errOpenCodeUnsupported }

// openCodeSessionPrivateDir and lockOpenCodeSession are never reached: the launch is refused first.
func openCodeSessionPrivateDir([]string) (*privateDir, error) { return nil, errOpenCodeUnsupported }
func lockOpenCodeSession(*privateDir) (func() error, error)   { return nil, errOpenCodeUnsupported }
