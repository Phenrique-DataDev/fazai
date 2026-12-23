package health

import "github.com/nathabonfim59/fazai/internal/agent"

// defaultPrivateTree is the macOS private root for agent checks: the same 0700 folder under the
// user's caches that agent sessions get, cleaned up after a crash in the same way.
func defaultPrivateTree(env []string) (*privateTree, error) {
	t, err := agent.NewPrivateTree(env, "fazai-health-")
	if err != nil {
		return nil, err
	}
	return &privateTree{root: t.Root(), mkdir: t.Mkdir, remove: t.Remove}, nil
}
