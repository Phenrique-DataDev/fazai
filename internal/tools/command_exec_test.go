//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests start real processes: run them on a Boat VM, never on the laptop. Rules they keep:
//   - the only background process is an idle `sleep 10`, so a leak ends by itself;
//   - the shell arms an EXIT trap before it spawns anything, and disarms it only for the tests
//     whose point is that the job outlives the shell, after its pid and start time are on disk;
//   - every test registers its cleanup before the first Run, and cleanup only kills a process
//     whose /proc start time still matches what the shell recorded (never a recycled pid);
//   - every Run is bound by a context deadline.

const testPath = "/usr/local/bin:/usr/bin:/bin"

// boundedCtx is the context of every real Run: a hung test fails by itself.
func boundedCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func realCmd(dir string, argv ...string) Cmd {
	return Cmd{Argv: argv, Dir: dir, Env: []string{"PATH=" + testPath}, MaxOutput: 1 << 16}
}

func sh(dir, script string) Cmd { return realCmd(dir, "/bin/sh", "-c", script) }

// idleJob arms the EXIT trap, then starts an idle bounded job and records "pid starttime" in
// ./pid (atomically). Append `wait` to keep the shell alive, or `trap - EXIT` to let the job
// outlive it.
const idleJob = `trap 'kill "$p" 2>/dev/null' EXIT
sleep 10 &
p=$!
echo "$p $(sed 's/.*) //' /proc/$p/stat | cut -d' ' -f20)" > pid.tmp
mv pid.tmp pid
`

// procID names one process incarnation: a pid alone could be recycled.
type procID struct {
	pid   int
	start string // field 22 of /proc/<pid>/stat
}

// procStat returns the start time and state of pid.
func procStat(pid int) (start string, state byte, ok bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 || i+2 >= len(s) {
		return "", 0, false
	}
	f := strings.Fields(s[i+2:]) // f[0] is the state (field 3), so starttime (field 22) is f[19]
	if len(f) < 20 || f[0] == "" {
		return "", 0, false
	}
	return f[19], f[0][0], true
}

// alive reports whether this very process is still running (a zombie nobody reaped is not).
func (p procID) alive() bool {
	start, state, ok := procStat(p.pid)
	return ok && start == p.start && state != 'Z'
}

func readProcFile(path string) (procID, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return procID{}, false
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return procID{}, false
	}
	pid, err := strconv.Atoi(f[0])
	if err != nil || pid <= 1 {
		return procID{}, false
	}
	return procID{pid: pid, start: f[1]}, true
}

// trackProc registers, before anything runs, the cleanup of the job that will record itself in
// path. It kills only a still-running process with the recorded start time.
func trackProc(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		if id, ok := readProcFile(path); ok && id.alive() {
			_ = syscall.Kill(id.pid, syscall.SIGKILL)
		}
	})
}

// waitProc waits for the job to record itself.
func waitProc(t *testing.T, path string) procID {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if id, ok := readProcFile(path); ok {
			return id
		}
		if time.Now().After(deadline) {
			t.Fatalf("no process recorded in %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitGone(t *testing.T, id procID) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for id.alive() {
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still running", id.pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestExecRunnerOutputAndExit(t *testing.T) {
	res, err := execRunner{}.Run(boundedCtx(t), sh(t.TempDir(), `echo out; echo err >&2; exit 3`))
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "out\n" || string(res.Stderr) != "err\n" || res.ExitCode != 3 || res.OutputIncomplete {
		t.Fatalf("result %+v", res)
	}
}

func TestExecRunnerEnvIsExactlyWhatWasPassed(t *testing.T) {
	t.Setenv("FAZAI_TEST_SECRET", "leak")
	c := sh(t.TempDir(), `echo "[${FAZAI_TEST_SECRET}][${HOME}]"`)
	c.Env = []string{"PATH=" + testPath, "HOME=/h"}
	res, err := execRunner{}.Run(boundedCtx(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "[][/h]\n" {
		t.Fatalf("stdout %q", res.Stdout)
	}
	// An empty Env must not fall back to inheriting the daemon's.
	c.Env = nil
	res, err = execRunner{}.Run(boundedCtx(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "[][]\n" {
		t.Fatalf("stdout with nil env %q", res.Stdout)
	}
}

func TestExecRunnerOutputBounded(t *testing.T) {
	// A finite fixture instead of a shell loop: 5500 bytes on stdout, a short line on stderr.
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fixture")
	if err := os.WriteFile(fixture, []byte(strings.Repeat("0123456789\n", 500)), 0o600); err != nil {
		t.Fatal(err)
	}
	c := realCmd(dir, "/bin/sh", "-c", `cat "$1"; echo done >&2`, "sh", fixture)
	c.MaxOutput = 100
	res, err := execRunner{}.Run(boundedCtx(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stdout) != 100 || res.StdoutDropped != 5500-100 || res.ExitCode != 0 {
		t.Fatalf("stdout %d bytes, dropped %d, exit %d", len(res.Stdout), res.StdoutDropped, res.ExitCode)
	}
	if string(res.Stderr) != "done\n" || res.StderrDropped != 0 {
		t.Fatalf("stderr %q dropped %d", res.Stderr, res.StderrDropped)
	}
}

func TestExecRunnerStdin(t *testing.T) {
	c := realCmd(t.TempDir(), "cat")
	c.Stdin = []byte("hello")
	res, err := execRunner{}.Run(boundedCtx(t), c)
	if err != nil || string(res.Stdout) != "hello" {
		t.Fatalf("stdout %q err %v", res.Stdout, err)
	}
	// No stdin means /dev/null: cat ends at once instead of waiting on a terminal.
	c.Stdin = nil
	ctx, cancel := context.WithTimeout(boundedCtx(t), 5*time.Second)
	defer cancel()
	res, err = execRunner{}.Run(ctx, c)
	if err != nil || len(res.Stdout) != 0 {
		t.Fatalf("stdout %q err %v", res.Stdout, err)
	}
}

func TestExecRunnerStartError(t *testing.T) {
	_, err := execRunner{}.Run(boundedCtx(t), realCmd(t.TempDir(), "fazai-no-such-binary"))
	if err == nil || !strings.Contains(err.Error(), "start fazai-no-such-binary") {
		t.Fatalf("err %v", err)
	}
	if _, err := (execRunner{}).Run(boundedCtx(t), Cmd{}); err == nil {
		t.Fatal("want an error for an empty argv")
	}
	bad := realCmd(t.TempDir(), "true")
	bad.Detached, bad.ReapGroup = true, true
	if _, err := (execRunner{}).Run(boundedCtx(t), bad); err == nil {
		t.Fatal("want an error for Detached with ReapGroup")
	}
}

func TestLookPathUsesTheGivenEnvironment(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "fazai-tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "not-exec"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "a-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=/h", "PATH=/nonexistent:" + dir}
	if got, err := lookPath("fazai-tool", env); err != nil || got != tool {
		t.Fatalf("lookPath = %q, %v", got, err)
	}
	for _, name := range []string{"not-exec", "a-dir", "missing"} {
		if got, err := lookPath(name, env); err == nil {
			t.Fatalf("lookPath(%q) = %q, want not found", name, got)
		}
	}
	// A name with a slash is used as is; relative and empty PATH entries are never searched.
	if got, err := lookPath("/bin/sh", nil); err != nil || got != "/bin/sh" {
		t.Fatalf("lookPath(/bin/sh) = %q, %v", got, err)
	}
	if _, err := lookPath("fazai-tool", []string{"PATH=:.:relative"}); err == nil {
		t.Fatal("a relative PATH entry was searched")
	}
	if _, err := lookPath("fazai-tool", nil); err == nil {
		t.Fatal("found a program without a PATH")
	}
}

func TestExecRunnerResolvesProgramsInTheInjectedPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fazai-tool"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The daemon's own PATH does not contain dir: only the injected environment can resolve it.
	c := realCmd(t.TempDir(), "fazai-tool")
	c.Env = []string{"PATH=" + dir + ":" + testPath}
	res, err := execRunner{}.Run(boundedCtx(t), c)
	if err != nil || string(res.Stdout) != "ok\n" {
		t.Fatalf("stdout %q err %v", res.Stdout, err)
	}
	c.Env = []string{"PATH=" + testPath}
	if _, err := (execRunner{}).Run(boundedCtx(t), c); err == nil || !strings.Contains(err.Error(), "start fazai-tool") {
		t.Fatalf("err %v", err)
	}
}

func TestExecRunnerPreCanceled(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	ctx, cancel := context.WithCancel(boundedCtx(t))
	cancel()
	if _, err := (execRunner{}).Run(ctx, sh(dir, "touch "+marker)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the command ran although the context was already canceled")
	}
}

func TestExecRunnerTimeoutKillsWholeGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	trackProc(t, pidFile)
	ctx, cancel := context.WithTimeout(boundedCtx(t), 400*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := execRunner{}.Run(ctx, sh(dir, idleJob+"wait"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want DeadlineExceeded", err)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("took %s to stop a timed-out command", el)
	}
	if res.ExitCode != -1 {
		t.Fatalf("exit code %d, want -1", res.ExitCode)
	}
	waitGone(t, waitProc(t, pidFile))
}

func TestExecRunnerCancelKillsWholeGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	trackProc(t, pidFile)
	ctx, cancel := context.WithCancel(boundedCtx(t))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := execRunner{}.Run(ctx, sh(dir, idleJob+"wait"))
		done <- err
	}()
	id := waitProc(t, pidFile)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v, want Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	waitGone(t, id)
}

func TestExecRunnerReapGroupKillsBackgroundJobs(t *testing.T) {
	// The shell leaves its job behind (trap disarmed after the job is recorded): only the
	// runner's group kill can stop it.
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	trackProc(t, pidFile)
	c := sh(dir, idleJob+"trap - EXIT\n")
	c.ReapGroup = true
	start := time.Now()
	res, err := execRunner{}.Run(boundedCtx(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.OutputIncomplete {
		t.Fatalf("result %+v", res)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("took %s: the job held the output open", el)
	}
	waitGone(t, waitProc(t, pidFile))
}

func TestExecRunnerWithoutReapKeepsJobsAndFlagsIncompleteOutput(t *testing.T) {
	// Not reaped: the job outlives the shell and keeps stdout open, so the output may be
	// incomplete. That must be reported, not swallowed as plain success.
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	trackProc(t, pidFile)
	res, err := execRunner{}.Run(boundedCtx(t), sh(dir, idleJob+"trap - EXIT\n"))
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || !res.OutputIncomplete {
		t.Fatalf("result %+v, want exit 0 with incomplete output", res)
	}
	if !waitProc(t, pidFile).alive() {
		t.Fatal("a command that was not reaped lost its background job")
	}
}

func TestExecRunnerDetachedLeavesSurvivorAlone(t *testing.T) {
	// A detached helper (gtk-launch, xdg-open, wl-copy) may leave a long-lived child: nothing is
	// killed on its exit and it holds no pipe of ours.
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	trackProc(t, pidFile)
	c := sh(dir, idleJob+"trap - EXIT\n")
	c.Detached = true
	start := time.Now()
	res, err := execRunner{}.Run(boundedCtx(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.OutputIncomplete || len(res.Stdout) != 0 || len(res.Stderr) != 0 {
		t.Fatalf("result %+v", res)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("took %s: a detached helper waited on its child", el)
	}
	if !waitProc(t, pidFile).alive() {
		t.Fatal("the detached helper's child was killed")
	}
}

func TestRunCommandRealRunner(t *testing.T) {
	r, err := New(Dependencies{Exec: Exec{Dir: t.TempDir(), Environ: func() []string {
		return []string{"PATH=" + testPath, "FAZAI_TEST_SECRET=leak"}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.Prepare(boundedCtx(t), "run_command",
		json.RawMessage(`{"command":"echo hi; echo oops >&2; echo \"[$FAZAI_TEST_SECRET]\"; exit 2"}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(boundedCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	txt := resText(t, res)
	if !res.IsError || !strings.HasPrefix(txt, "Exit code 2.\n") ||
		!strings.Contains(txt, "hi\n[]\n") || !strings.Contains(txt, "--- stderr ---\noops\n") {
		t.Fatalf("result %q (error=%v)", txt, res.IsError)
	}
}

func TestRunCommandRealTimeout(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	trackProc(t, pidFile)
	r, err := New(Dependencies{Exec: Exec{Dir: dir, Environ: func() []string { return nil }}})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := json.Marshal(map[string]any{"command": idleJob + "echo started\nwait", "timeout_seconds": 1})
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.Prepare(boundedCtx(t), "run_command", cmd)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	res, err := p.Run(boundedCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	txt := resText(t, res)
	if !res.IsError || !strings.HasPrefix(txt, "Timed out after 1s and was killed.\n") || !strings.Contains(txt, "started") {
		t.Fatalf("result %q", txt)
	}
	if el := time.Since(start); el > 6*time.Second {
		t.Fatalf("took %s for a 1s timeout", el)
	}
	waitGone(t, waitProc(t, pidFile))
}
