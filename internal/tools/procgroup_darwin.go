package tools

import "github.com/nathabonfim59/fazai/internal/macsys"

// signalGroup SIGKILLs every process of the group led by pid. A group whose members are all
// exiting already is reported as gone (ESRCH), not as the EPERM macOS answers.
func signalGroup(pid int) error { return macsys.KillGroup(pid) }

// waitExit blocks until the process has exited without reaping it, so its pid stays reserved
// while stragglers of its group are signalled. Any error means that could not be established.
func waitExit(pid int) error { return macsys.WaitExit(pid) }
