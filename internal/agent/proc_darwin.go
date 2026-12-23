package agent

import "github.com/nathabonfim59/fazai/internal/macsys"

// waitExit blocks until the leader has exited without reaping it, so its pid stays reserved
// while stragglers of its group are signalled. Any error means that could not be established.
func (g *procGroup) waitExit() error { return macsys.WaitExit(g.pid) }

// kill SIGKILLs the whole process group. The caller guarantees the leader is still unreaped,
// so the group id cannot name anyone else. A group whose members are all exiting already is
// reported as gone (ESRCH), not as the EPERM macOS answers.
func (g *procGroup) kill() error { return macsys.KillGroup(g.pid) }
