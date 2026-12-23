package tools

import (
	"strings"

	"github.com/nathabonfim59/fazai/internal/macsys"
)

// shellStartTime prints the start time of the process $p, without spaces. ps knows whole seconds
// only, which is enough to tell a recycled pid from the job a test has just started.
const shellStartTime = `LC_ALL=C TZ=UTC ps -o lstart= -p "$p" | sed 's/ *$//' | tr -s ' ' _`

// procStat returns the start time of pid and whether it is a zombie.
func procStat(pid int) (start string, zombie, ok bool) {
	p, err := macsys.Lookup(pid)
	if err != nil {
		return "", false, false
	}
	return strings.ReplaceAll(p.Started.UTC().Format("Mon Jan 2 15:04:05 2006"), " ", "_"), p.Exiting, true
}
