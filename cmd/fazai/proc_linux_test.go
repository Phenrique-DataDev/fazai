package main

import (
	"os"
	"strconv"
	"strings"
)

// procStat returns the process's start time in clock ticks since boot (field 22 of
// /proc/<pid>/stat) and whether it is a zombie. ok is false when the process is gone.
func procStat(pid int) (start string, zombie, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return "", false, false
	}
	f := strings.Fields(s[i+2:]) // state is field 3, so starttime (22) is index 19
	if len(f) < 20 {
		return "", false, false
	}
	return f[19], f[0] == "Z" || f[0] == "X", true
}
