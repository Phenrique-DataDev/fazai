package macsys

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// start runs an idle or short-lived child that leads its own process group. A child that is not
// reaped by the test itself is killed and reaped at the end.
func start(t *testing.T, argv ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return cmd
}

// waitExit fails the test instead of hanging when WaitExit does not return.
func waitExit(t *testing.T, pid int) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- WaitExit(pid) }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("WaitExit(%d) did not return", pid)
		return nil
	}
}

func TestWaitExitLeavesTheChildUnreaped(t *testing.T) {
	cmd := start(t, "/bin/sh", "-c", "sleep 0.1; exit 7")
	if err := waitExit(t, cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	p, err := Lookup(cmd.Process.Pid)
	if err != nil || !p.Exiting || p.Parent != os.Getpid() {
		t.Fatalf("after WaitExit: %+v, %v; want our exiting child", p, err)
	}
	// Asking again finds a child that exited before the watch.
	if err := waitExit(t, cmd.Process.Pid); err != nil {
		t.Fatalf("second WaitExit: %v", err)
	}
	var ee *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("Wait = %v, want exit code 7", err)
	}
	if err := waitExit(t, cmd.Process.Pid); !errors.Is(err, unix.ECHILD) {
		t.Fatalf("WaitExit after the reap = %v, want ECHILD", err)
	}
}

// The reason waitid is not used: a stopped child has not exited.
func TestWaitExitIgnoresAStoppedChild(t *testing.T) {
	cmd := start(t, "/bin/sleep", "10")
	done := make(chan error, 1)
	go func() { done <- WaitExit(cmd.Process.Pid) }()
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("WaitExit returned %v for a stopped child", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitExit missed the exit")
	}
}

func TestWaitExitRefusesAStranger(t *testing.T) {
	if err := waitExit(t, os.Getppid()); !errors.Is(err, unix.ECHILD) && !errors.Is(err, unix.EACCES) {
		t.Fatalf("WaitExit(parent) = %v, want a refusal", err)
	}
}

func TestLookup(t *testing.T) {
	before := time.Now().Add(-time.Second)
	cmd := start(t, "/bin/sleep", "10")
	p, err := Lookup(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if p.Exiting || p.Parent != os.Getpid() || p.Started.Before(before) || p.Started.After(time.Now().Add(time.Second)) {
		t.Fatalf("%+v", p)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, err := Lookup(cmd.Process.Pid); !errors.Is(err, ErrNoProcess) {
		t.Fatalf("Lookup of a reaped process = %v, want ErrNoProcess", err)
	}
}

func TestKillGroup(t *testing.T) {
	// A live group is killed whole: the leader and the job it started.
	live := start(t, "/bin/sh", "-c", "sleep 10 & wait")
	if err := KillGroup(live.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := waitExit(t, live.Process.Pid); err != nil {
		t.Fatal(err)
	}
	_ = live.Wait()
	if live.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("leader ended with %v, want SIGKILL", live.ProcessState)
	}

	// Only the unreaped leader is left: macOS says EPERM, which must not read as a failure.
	done := start(t, "/usr/bin/true")
	if err := waitExit(t, done.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := KillGroup(done.Process.Pid); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("KillGroup of an exited leader = %v, want ESRCH", err)
	}
	_ = done.Wait()
	if err := KillGroup(done.Process.Pid); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("KillGroup of a reaped group = %v, want ESRCH", err)
	}
}
