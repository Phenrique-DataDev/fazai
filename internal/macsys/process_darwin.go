// Package macsys holds the macOS process facts that golang.org/x/sys has no portable call for:
// waiting for a child without reaping it, and signalling a process group whose members are
// already dying.
package macsys

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Process states from <sys/proc.h>, which x/sys does not name.
const (
	pWExit = 0x2000 // P_WEXIT: the process is working on exiting
	sZomb  = 5      // SZOMB: it has exited and waits to be reaped
)

// ErrNoProcess means no process has that pid.
var ErrNoProcess = errors.New("no such process")

// Process is one process incarnation as the kernel lists it.
type Process struct {
	Parent int
	// Started tells two processes that got the same pid apart.
	Started time.Time
	// Exiting is true from the moment the process begins to exit until it is reaped. Such a
	// process runs no more of its own code and takes no signal.
	Exiting bool
}

// Lookup reads pid's entry in the process table, or ErrNoProcess.
func Lookup(pid int) (Process, error) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if errors.Is(err, unix.EIO) || errors.Is(err, unix.ESRCH) {
		// x/sys reports an empty reply, which is how the kernel says "no such pid", as EIO.
		return Process{}, ErrNoProcess
	}
	if err != nil {
		return Process{}, fmt.Errorf("look up process %d: %w", pid, err)
	}
	if int(k.Proc.P_pid) != pid {
		return Process{}, ErrNoProcess
	}
	return Process{
		Parent:  int(k.Eproc.Ppid),
		Started: time.Unix(k.Proc.P_starttime.Unix()),
		Exiting: exiting(k),
	}, nil
}

func exiting(k *unix.KinfoProc) bool {
	return k.Proc.P_stat == sZomb || k.Proc.P_flag&pWExit != 0
}

// WaitExit blocks until our child pid has exited, without reaping it, so its pid stays reserved
// until the caller waits for it. It returns ECHILD when pid is not an unreaped child of ours.
//
// waitid(WEXITED|WNOWAIT), which Linux uses for this, is no option here: on macOS it also returns
// when the child is only stopped (golang.org/issue/19314).
func WaitExit(pid int) error {
	kq, err := unix.Kqueue()
	if err != nil {
		return fmt.Errorf("kqueue: %w", err)
	}
	defer unix.Close(kq)
	unix.CloseOnExec(kq)

	watch := make([]unix.Kevent_t, 1)
	unix.SetKevent(&watch[0], pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	watch[0].Fflags = unix.NOTE_EXIT
	err = ignoringEINTR(func() error { _, err := unix.Kevent(kq, watch, nil, nil); return err })
	gone := errors.Is(err, unix.ESRCH) // it began to exit before we could watch it
	if err != nil && !gone {
		return fmt.Errorf("watch process %d: %w", pid, err)
	}
	// The kernel watches any process of this user. Only a child of ours keeps its pid until we
	// reap it, so anything else must not be waited for, or trusted, by number.
	p, err := Lookup(pid)
	switch {
	case errors.Is(err, ErrNoProcess):
		return unix.ECHILD
	case err != nil:
		return err
	case p.Parent != os.Getpid():
		return unix.ECHILD
	case gone:
		return nil
	}
	got := make([]unix.Kevent_t, 1)
	return ignoringEINTR(func() error { _, err := unix.Kevent(kq, nil, got, nil); return err })
}

// KillGroup sends SIGKILL to the process group pgid. ESRCH means that nobody is left to kill.
//
// When every member is already exiting, macOS finds the group but nobody who can take the signal
// and answers EPERM, where Linux succeeds. That case is reported as ESRCH; an EPERM with a live
// member (one running as another user) stays an error.
func KillGroup(pgid int) error {
	err := syscall.Kill(-pgid, syscall.SIGKILL)
	if !errors.Is(err, syscall.EPERM) {
		return err
	}
	members, lerr := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if lerr != nil {
		return err
	}
	for i := range members {
		if !exiting(&members[i]) {
			return err
		}
	}
	return syscall.ESRCH
}

func ignoringEINTR(fn func() error) error {
	for {
		if err := fn(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
