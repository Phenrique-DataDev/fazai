package tools

import (
	"fmt"
	"os"
	"strings"
)

// shellStartTime prints the start time of the process $p.
const shellStartTime = `sed 's/.*) //' /proc/$p/stat | cut -d' ' -f20`

// procStat returns the start time of pid and whether it is a zombie.
func procStat(pid int) (start string, zombie, ok bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", false, false
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 || i+2 >= len(s) {
		return "", false, false
	}
	f := strings.Fields(s[i+2:]) // f[0] is the state (field 3), so starttime (field 22) is f[19]
	if len(f) < 20 || f[0] == "" {
		return "", false, false
	}
	return f[19], f[0][0] == 'Z', true
}
