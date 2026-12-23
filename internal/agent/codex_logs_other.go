//go:build !darwin

package agent

import "context"

// codexNewestVersion sets no limit here.
var codexNewestVersion [2]int

// blockCodexLogs leaves Codex's log database where it was: see codex_logs_darwin.go.
func blockCodexLogs(string) (string, error) { return "", nil }

func checkCodexLogsBlocked(context.Context, int, string) error { return nil }
