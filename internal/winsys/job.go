//go:build windows

// Package winsys holds the Win32 pieces fazai's Windows build shares across packages: process
// groups as Job Objects, waiting on a process without reaping it, and the per-user directories.
// It is the Windows counterpart of the POSIX calls the Linux build makes in place.
package winsys

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job is a process group: every process assigned to it, and every process those start later,
// can be ended together. It stands in for setpgid + kill(-pgid).
type Job struct {
	mu sync.Mutex
	h  windows.Handle
}

// NewJob creates an anonymous job. With killOnClose, closing the last handle ends every process
// still in it, so a crashed daemon cannot leave children behind.
func NewJob(killOnClose bool) (*Job, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	if killOnClose {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			_ = windows.CloseHandle(h)
			return nil, fmt.Errorf("configure job object: %w", err)
		}
	}
	return &Job{h: h}, nil
}

// Assign puts the running process pid in the job. A process created before Assign that has
// already started children of its own leaves those outside: callers assign right after Start.
func (j *Job) Assign(pid int) error {
	p, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(p)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return errors.New("job object is closed")
	}
	if err := windows.AssignProcessToJobObject(j.h, p); err != nil {
		return fmt.Errorf("assign process %d to job: %w", pid, err)
	}
	return nil
}

// Terminate ends every process in the job. A closed job has nothing left to end.
func (j *Job) Terminate() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return nil
	}
	if err := windows.TerminateJobObject(j.h, 1); err != nil {
		return fmt.Errorf("terminate job: %w", err)
	}
	return nil
}

// Close releases the job. Processes still in it keep running unless the job kills on close.
func (j *Job) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return nil
	}
	err := windows.CloseHandle(j.h)
	j.h = 0
	return err
}

// WaitExit blocks until pid has exited. Waiting on a process handle does not release the pid:
// Windows keeps it reserved while any handle (os/exec holds one) is open, which is the guarantee
// waitid(WNOWAIT) gives on Linux.
func WaitExit(pid int) error {
	p, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(p)
	ev, err := windows.WaitForSingleObject(p, windows.INFINITE)
	if err != nil {
		return fmt.Errorf("wait for process %d: %w", pid, err)
	}
	if ev != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("wait for process %d: unexpected result %#x", pid, ev)
	}
	return nil
}

// Groups maps a leader pid to its job for code that only passes pids around.
type Groups struct{ m sync.Map }

// Start creates a job for pid and assigns it.
func (g *Groups) Start(pid int) error {
	j, err := NewJob(false)
	if err != nil {
		return err
	}
	if err := j.Assign(pid); err != nil {
		_ = j.Close()
		return err
	}
	g.m.Store(pid, j)
	return nil
}

// Kill terminates pid's job. ok is false when pid has none (never started or already released).
func (g *Groups) Kill(pid int) (ok bool, err error) {
	v, found := g.m.Load(pid)
	if !found {
		return false, nil
	}
	return true, v.(*Job).Terminate()
}

// Release closes pid's job, after which pid may be reused and nothing signals it again.
func (g *Groups) Release(pid int) {
	if v, found := g.m.LoadAndDelete(pid); found {
		_ = v.(*Job).Close()
	}
}
