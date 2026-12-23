//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// POSIX-only RPC process tests: they prove process-group signalling. The handle on a
// process and its start time come from rpc_process_{linux,darwin}_test.go.
// The Windows counterparts are in rpc_process_windows_test.go.

// rpcStragglerRecord is what the straggler fake writes to its pidfile: the pid and its kernel
// start time, so cleanup never signals a recycled pid.
func rpcStragglerRecord(pid int) string {
	st, _ := rpcProcStartTime(pid)
	return fmt.Sprintf("%d %s", pid, st)
}

// rpcKillOwnedPID kills the process recorded in pidfile through an rpcHandle, after checking that
// its start time still matches, so a recycled numeric pid is never signalled.
func rpcKillOwnedPID(pidfile string) {
	b, err := os.ReadFile(pidfile)
	if err != nil {
		return
	}
	fields := strings.Fields(string(b))
	if len(fields) != 2 {
		return
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return
	}
	h, err := openRPCHandle(pid)
	if err != nil {
		return
	}
	defer h.close()
	st, err := rpcProcStartTime(pid)
	if err != nil || st != fields[1] {
		return
	}
	h.kill()
}

// waitRPCPIDDead accepts ESRCH or a zombie entry: a reparented grandchild may wait for init to
// reap it even though it is no longer running.
func waitRPCPIDDead(t *testing.T, pid int, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		if dead, err := rpcProcDead(pid); err == nil && dead {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d still running", pid)
}

func TestRPCNaturalExitStragglerCleanup(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "straggler.pid")
	p, cleanups := startRPCTest(t, context.Background(), "straggler", func(l *rpcLaunch) {
		l.env = append(l.env, rpcPidfileEnv+"="+pidfile)
	})
	var stragglerPID int
	t.Cleanup(func() { rpcKillOwnedPID(pidfile) })

	m := rpcRecv(t, p)
	if m.Method != "straggler" {
		t.Fatalf("notification = %+v", m)
	}
	var params struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(m.Params, &params); err != nil || params.PID <= 0 {
		t.Fatalf("params = %q (%v)", string(m.Params), err)
	}
	stragglerPID = params.PID
	if stragglerPID == p.cmd.Process.Pid {
		t.Fatal("straggler reported the leader pid")
	}
	start := time.Now()
	waitRPCDone(t, p, drainTimeout)
	if elapsed := time.Since(start); elapsed >= drainTimeout {
		t.Fatalf("Done waited for the drain timeout (%v): straggler was not killed", elapsed)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitRPCPIDDead(t, stragglerPID, 5*time.Second)
}

func TestRPCNoSignalAfterReap(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "finalexit", nil)
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}

	decoy := exec.Command("sleep", "30")
	decoy.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	decoyPID := decoy.Process.Pid
	h, err := openRPCHandle(decoyPID)
	if err != nil {
		_ = decoy.Process.Kill()
		_ = decoy.Wait()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		h.close()
		_ = decoy.Process.Kill()
		_ = decoy.Wait()
	})

	// Pretend the reaped leader's pid was reused by the decoy's process group: signals after
	// the reap must never target it. The handle sees exit even when the decoy is a zombie,
	// unlike kill(pid, 0).
	p.cmd.Process.Pid = decoyPID
	p.group.pid = decoyPID
	p.kill()
	if !h.alive(200 * time.Millisecond) {
		t.Fatal("post-reap kill signalled a reused pid: decoy exited")
	}
	if dead, err := rpcProcDead(decoyPID); err != nil || dead {
		t.Fatalf("decoy is not live after post-reap kill: dead %v, %v", dead, err)
	}
}

func TestRPCGroupKillFailurePropagates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		afterFirst error
	}{
		{"persistent EPERM", syscall.EPERM},
		{"first EPERM then ESRCH", syscall.ESRCH},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cleanups atomic.Int32
			var kills atomic.Int32
			launch := rpcTestLaunch(t, "sleeper", &cleanups)
			p, err := startRPCProcessWithKill(context.Background(), launch, func(*procGroup) error {
				if kills.Add(1) == 1 {
					return syscall.EPERM
				}
				return tc.afterFirst
			})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			var h *rpcHandle
			t.Cleanup(func() {
				// Even when a broken fallback leaves the sleeper alive, cleanup uses only the owned
				// handle, never the numeric pid.
				if h != nil {
					h.kill()
					h.close()
				} else {
					_ = p.cmd.Process.Kill()
				}
				_ = p.Close()
			})
			h, err = openRPCHandle(p.cmd.Process.Pid)
			if err != nil {
				t.Fatalf("open leader handle: %v", err)
			}

			// The sleeper ignores stdin EOF, so only the direct leader fallback can reap it promptly.
			p.kill()
			waitRPCDone(t, p, 2*time.Second)
			if h.alive(100 * time.Millisecond) {
				t.Fatal("leader is still running after Done reported it reaped")
			}
			if got := cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
			if got := kills.Load(); got < 2 {
				t.Fatalf("fake group kill called %d times, want both kill() and waitLoop straggler paths", got)
			}
			_, err = recvRPCTimeout(t, p, time.Second)
			if !errors.Is(err, ErrClosed) || !errors.Is(err, errRPCClosed) {
				t.Fatalf("recv error = %v, want ErrClosed+errRPCClosed", err)
			}
			var ke *tools.GroupKillError
			if !errors.As(err, &ke) || !errors.Is(err, syscall.EPERM) {
				t.Fatalf("recv error = %v, want *tools.GroupKillError wrapping EPERM", err)
			}
			if !strings.Contains(err.Error(), "signal agent process group") || !strings.Contains(err.Error(), "operation not permitted") {
				t.Fatalf("recv error does not preserve the original group-signal cause: %v", err)
			}
			closeErr := p.Close()
			if closeErr == nil || !errors.As(closeErr, &ke) || !errors.Is(closeErr, syscall.EPERM) ||
				!strings.Contains(closeErr.Error(), "operation not permitted") {
				t.Fatalf("Close error = %v, want *tools.GroupKillError preserving EPERM", closeErr)
			}

			afterReap := kills.Load()
			p.kill()
			if got := kills.Load(); got != afterReap {
				t.Fatalf("post-reap kill signalled the numeric group id: calls %d, want %d", got, afterReap)
			}
		})
	}
}
