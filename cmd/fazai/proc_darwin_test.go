package main

import (
	"strconv"

	"github.com/nathabonfim59/fazai/internal/macsys"
)

// procStat returns the process's start time and whether it is a zombie. ok is false when the
// process is gone.
func procStat(pid int) (start string, zombie, ok bool) {
	p, err := macsys.Lookup(pid)
	if err != nil {
		return "", false, false
	}
	return strconv.FormatInt(p.Started.UnixMicro(), 10), p.Exiting, true
}
