//go:build !windows

package main

// Opt-in end-to-end test on a private headless sway: the real daemon core, the real agent session,
// the real `fazai mcp` child, the real Wayland screen capture and virtual input, with only Claude
// (a helper mode of this test binary, "claude-live"), Hex (fakeVoice), the physical-input watcher
// (fakeWatcher) and run_command's process runner (liveRunner) faked. The controlled targets are
// real `wev` windows whose stdout is parsed, so every claim ("the button was pressed here", "these
// keys arrived") is what a Wayland client actually received.
//
// Run it remotely only (a Boat VM with sway, swaymsg, wev and stdbuf, as a non-root user):
//
//	FAZAI_LIVE_SWAY=1 go test -count=1 -v -timeout 4m -run '^TestLiveSway$' ./cmd/fazai/
//
// Safety: sway gets a private 0700 XDG_RUNTIME_DIR and an environment built from scratch (no
// NIRI_SOCKET, DISPLAY or WAYLAND_DISPLAY of the user's session); this process's own Wayland
// variables are pointed at that private compositor before any desktop service is built. Screenshots
// stay in memory (the screencopy shm file is unlinked at once and lives in the private dir), no
// audio exists, and every started process is killed and reaped, even when the test fails.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// The live fake model is selected by its own helper name from init, so it never touches
// TestMain's switch or the scenario switch of the vertical test's fake.
func init() {
	if os.Getenv("FAZAI_TEST_HELPER") == "claude-live" {
		os.Exit(runLiveClaude())
	}
}

// ---- fake claude with a step script ----

const (
	// liveFollowUp is the prefix the controller puts on a Resume follow-up (orchestrator.followUpPrefix).
	liveFollowUp   = "The user is done; continue the task if it still makes sense: "
	liveResumeMark = "resume:"
)

// liveReplySeq numbers the replies this helper process saved for the test to read.
var liveReplySeq int

func runLiveClaude() int {
	fc, err := startFakeClaude(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude (live):", err)
		return 1
	}
	defer fc.close()
	names, err := fc.handshake()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude (live):", err)
		return 1
	}
	for _, n := range names {
		fc.tools = append(fc.tools, "mcp__fazai__"+n)
	}
	for {
		line, err := fc.stdin.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			fc.liveHandle(line)
		}
		if err != nil {
			return 0
		}
	}
}

func (fc *fakeClaudeProc) liveHandle(line []byte) {
	var ctl struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(line, &ctl)
	if ctl.Type == "control_request" {
		fc.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": ctl.RequestID}})
		return
	}
	text, ok := userText(line)
	if !ok {
		return
	}
	fc.ensureInit()
	// ASCII only: streamReply splits the text in the middle, which must not cut a rune.
	reply := strings.Map(func(r rune) rune {
		if r > 126 {
			return '?'
		}
		return r
	}, fc.liveSteps(text))
	fc.saveReply(reply)
	fc.streamReply(reply)
}

// saveReply leaves the reply in the signals dir, so the test can read a turn's outcome even when
// the controller holds that turn's text back (a paused turn shows its text only on Resume).
func (fc *fakeClaudeProc) saveReply(reply string) {
	if fc.signal == "" {
		return
	}
	liveReplySeq++
	path := filepath.Join(fc.signal, fmt.Sprintf("reply-%06d", liveReplySeq))
	if os.WriteFile(path+".tmp", []byte(reply), 0o600) == nil {
		_ = os.Rename(path+".tmp", path)
	}
}

// liveSteps runs the user's text as a script of ";"-separated steps and returns one outcome per
// step joined by " | ": "<verb> <outcome> ms=<elapsed>". Steps:
//
//	shot [output]            screenshot
//	click X Y [output]       click at image pixels of the last screenshot
//	drag X1 Y1 X2 Y2         press at 1, glide, release at 2
//	type TEXT                type_text
//	keys K1 K2 …             press_keys
//	cmd COMMAND              run_command
//	wait-signal NAME         wait for a signal file the test drops
//
// A script may contain "resume:". The first message runs what precedes it; the Resume follow-up
// (which carries the same text after a fixed prefix) runs what follows it.
func (fc *fakeClaudeProc) liveSteps(text string) string {
	script := text
	if rest, ok := strings.CutPrefix(text, liveFollowUp); ok {
		_, after, found := strings.Cut(rest, liveResumeMark)
		if !found {
			return "nothing to resume"
		}
		script = after
	} else {
		script, _, _ = strings.Cut(script, liveResumeMark)
	}
	var out []string
	for i, raw := range strings.Split(script, ";") {
		verb, args, _ := strings.Cut(strings.TrimSpace(raw), " ")
		args = strings.TrimSpace(args)
		f := strings.Fields(args)
		id := fmt.Sprintf("toolu_live_%d_%d", time.Now().UnixNano(), i)
		var o toolOutcome
		start := time.Now()
		call := func(name string, in any) {
			fc.emitToolUse(id, name, in)
			o = fc.callTool(name, in)
		}
		switch verb {
		case "shot":
			in := map[string]any{}
			if args != "" {
				in["output"] = args
			}
			call("screenshot", in)
		case "click":
			nums, ok := liveNumbers(f, 2)
			if !ok {
				out = append(out, "click failed: bad script ms=0.0")
				continue
			}
			in := map[string]any{"x": nums[0], "y": nums[1]}
			if len(f) > 2 {
				in["output"] = f[2]
			}
			call("click", in)
		case "drag":
			nums, ok := liveNumbers(f, 4)
			if !ok {
				out = append(out, "drag failed: bad script ms=0.0")
				continue
			}
			call("drag", map[string]any{"x1": nums[0], "y1": nums[1], "x2": nums[2], "y2": nums[3]})
		case "type":
			// A script is one line, so "\n" in it stands for a real line break.
			call("type_text", map[string]any{"text": strings.ReplaceAll(args, `\n`, "\n")})
		case "keys":
			call("press_keys", map[string]any{"keys": f})
		case "cmd":
			call("run_command", map[string]any{"command": args})
		case "wait-signal":
			if !fc.waitSignal(args) {
				out = append(out, "wait-signal failed: never signalled ms=0.0")
			}
			continue
		default:
			continue
		}
		body := strings.Join(strings.Fields(o.String()), " ")
		out = append(out, fmt.Sprintf("%s %s ms=%.1f", verb, body, float64(time.Since(start).Microseconds())/1000))
	}
	if len(out) == 0 {
		return "ok"
	}
	return strings.Join(out, " | ")
}

func liveNumbers(f []string, n int) ([]float64, bool) {
	if len(f) < n {
		return nil, false
	}
	nums := make([]float64, n)
	for i := range nums {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return nil, false
		}
		nums[i] = v
	}
	return nums, true
}

// liveStep is one parsed step outcome of a fake reply.
type liveStep struct {
	verb, body string
	failed     bool
	ms         float64
}

var reLiveStepMS = regexp.MustCompile(` ms=([0-9.]+)$`)

func parseSteps(t *testing.T, reply string) []liveStep {
	t.Helper()
	var out []liveStep
	for _, part := range strings.Split(reply, " | ") {
		m := reLiveStepMS.FindStringSubmatchIndex(part)
		if m == nil {
			t.Fatalf("reply %q has a part that is not a step outcome: %q", reply, part)
		}
		ms, _ := strconv.ParseFloat(part[m[2]:m[3]], 64)
		verb, body, _ := strings.Cut(part[:m[0]], " ")
		out = append(out, liveStep{verb: verb, body: body, failed: strings.HasPrefix(body, "failed:"), ms: ms})
	}
	return out
}

// wantSteps checks the verbs in order and that none failed.
func wantSteps(t *testing.T, reply string, verbs ...string) []liveStep {
	t.Helper()
	steps := parseSteps(t, reply)
	if len(steps) != len(verbs) {
		t.Fatalf("steps = %q, want verbs %v", reply, verbs)
	}
	for i, s := range steps {
		if s.verb != verbs[i] || s.failed {
			t.Errorf("step %d = %s %q, want %s ok (reply %q)", i, s.verb, s.body, verbs[i], reply)
		}
	}
	return steps
}

var reLiveDims = regexp.MustCompile(`(\d+)x(\d+)$`)

func wantDims(t *testing.T, s liveStep, w, h int) {
	t.Helper()
	m := reLiveDims.FindStringSubmatch(s.body)
	if m == nil || m[1] != strconv.Itoa(w) || m[2] != strconv.Itoa(h) {
		t.Errorf("screenshot result = %q, want an image of %dx%d", s.body, w, h)
	}
}

// ---- processes ----

// liveTail keeps the last bytes written, for failure messages.
type liveTail struct {
	mu sync.Mutex
	b  []byte
}

func (t *liveTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 8192 {
		t.b = t.b[len(t.b)-8192:]
	}
	return len(p), nil
}

func (t *liveTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

// liveProc is a process this test started: its own process group, killed and reaped at cleanup.
//
// The group is only ever signalled while the leader is still unreaped, so its pid (the group id)
// cannot have been reused: the monitor observes the leader's exit with waitid(WNOWAIT), which
// leaves it reapable, kills what remains of the group, and only then (under the same mutex that
// every signal takes) marks the reap and calls Wait. Nothing signals after that, the same pattern
// as internal/tools/command_exec.go.
type liveProc struct {
	name  string
	pid   int
	start string
	done  chan struct{} // closed once the leader is reaped
	log   *liveTail

	mu      sync.Mutex
	reaping bool
}

func startLiveProc(t *testing.T, name string, cmd *exec.Cmd) *liveProc {
	t.Helper()
	p := &liveProc{name: name, done: make(chan struct{}), log: &liveTail{}}
	if cmd.Stderr == nil {
		cmd.Stderr = p.log
	}
	// Pdeathsig is a net for a test binary that dies without running cleanups (a panic on timeout).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.WaitDelay = 2 * time.Second // a straggler holding stderr must not block the reap forever
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	p.pid = cmd.Process.Pid
	p.start, _ = procStart(p.pid)
	// Registered before anything else can fail, so the process never outlives a failing test.
	t.Cleanup(func() { p.stop(t) })
	go func() {
		defer close(p.done)
		var info unix.Siginfo
		var werr error
		for {
			werr = unix.Waitid(unix.P_PID, p.pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if werr != unix.EINTR {
				break
			}
		}
		p.mu.Lock()
		if werr == nil {
			// The leader is a zombie, not yet reaped: its group id is still ours.
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		}
		p.reaping = true
		p.mu.Unlock()
		if werr != nil && werr != unix.ECHILD {
			_ = cmd.Process.Kill() // group ownership is unproven: only the process we hold
		}
		_ = cmd.Wait()
	}()
	return p
}

// signal sends sig to the process group unless the leader is being reaped.
func (p *liveProc) signal(sig syscall.Signal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.reaping {
		_ = syscall.Kill(-p.pid, sig)
	}
}

func (p *liveProc) alive() bool {
	start, zombie, ok := procStat(p.pid)
	return ok && !zombie && start == p.start
}

// stop ends the process group (TERM, then KILL) and fails the test if the process outlives it.
func (p *liveProc) stop(t *testing.T) {
	select {
	case <-p.done:
	default:
		p.signal(syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
			p.signal(syscall.SIGKILL)
			select {
			case <-p.done:
			case <-time.After(5 * time.Second):
				t.Errorf("%s (pid %d) did not die after SIGKILL", p.name, p.pid)
			}
		}
	}
	if p.alive() {
		t.Errorf("%s (pid %d) outlived the test", p.name, p.pid)
	}
}

// ---- the private compositor ----

// swayConfig: tiled windows fill their output exactly (no borders, bars or gaps), so a wev surface
// coordinate is the desktop logical coordinate minus the output origin. 1600x1000 is scaled by the
// screenshot tool to 1280x800 (factor 1.25); 1024x768 is not scaled.
//
// Fixture choices follow internal/ui/testdata/live-focus.sh, which is proven on Boat: no Xwayland
// (the image ships none), a private copy of the sway binary (the distro file carries cap_sys_nice,
// which containers refuse to exec) and outputs sized with `mode --custom` through swaymsg once
// they exist. The ci.sh container already runs as an unprivileged user.
const swayConfig = `xwayland disable
default_border none
default_floating_border none
hide_edge_borders both
focus_follows_mouse no
`

// swayOutputs is applied through swaymsg once both headless outputs exist.
var swayOutputs = []string{
	"output HEADLESS-1 mode --custom 1600x1000 pos 0 0 scale 1",
	"output HEADLESS-2 mode --custom 1024x768 pos 1600 0 scale 1",
	"focus output HEADLESS-1",
}

// copyPrivateExe copies a binary without its file capabilities (os file copy keeps no xattrs).
func copyPrivateExe(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o700)
}

type swayRig struct {
	dir, display, ipc string
	env               []string
	proc              *liveProc
}

func startSway(t *testing.T) *swayRig {
	t.Helper()
	for _, bin := range []string{"sway", "swaymsg", "wev", "stdbuf"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("FAZAI_LIVE_SWAY=1 needs %s in PATH: %v", bin, err)
		}
	}
	if os.Geteuid() == 0 {
		t.Fatal("sway must not run as root: run this test as the unprivileged runtime user of the VM")
	}
	dir, err := os.MkdirTemp("", "fzsway") // 0700, short enough for the sockets inside
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // registered first, so it runs after every process stopped
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "sway.conf")
	if err := os.WriteFile(cfg, []byte(swayConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &swayRig{dir: dir, env: []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_RUNTIME_DIR=" + dir,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "LANG=C.UTF-8",
		"WLR_BACKENDS=headless", "WLR_RENDERER=pixman", "WLR_HEADLESS_OUTPUTS=2", "WLR_LIBINPUT_NO_DEVICES=1",
	}}
	swayBin, err := exec.LookPath("sway")
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(dir, "sway")
	if err := copyPrivateExe(swayBin, private); err != nil {
		t.Fatalf("copying sway: %v", err)
	}
	cmd := exec.Command(private, "--config", cfg)
	cmd.Env = r.env
	cmd.Dir = dir
	r.proc = startLiveProc(t, "sway", cmd)
	r.waitReady(t)
	return r
}

func (r *swayRig) waitReady(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-r.proc.done:
			t.Fatalf("sway exited early:\n%s", r.proc.log)
		default:
		}
		if r.display == "" {
			socks, _ := filepath.Glob(filepath.Join(r.dir, "wayland-*"))
			for _, s := range socks {
				if !strings.HasSuffix(s, ".lock") {
					r.display = filepath.Base(s)
				}
			}
		}
		if r.ipc == "" {
			socks, _ := filepath.Glob(filepath.Join(r.dir, "sway-ipc.*.sock"))
			if len(socks) > 0 {
				r.ipc = socks[0]
			}
		}
		if r.display != "" && r.ipc != "" {
			var outs []struct {
				Name string `json:"name"`
			}
			if out, err := r.msg("-t", "get_outputs"); err == nil && json.Unmarshal([]byte(out), &outs) == nil && len(outs) >= 2 {
				for _, c := range swayOutputs {
					if _, err := r.msg(c); err != nil {
						t.Fatalf("swaymsg %q: %v", c, err)
					}
				}
				time.Sleep(500 * time.Millisecond) // let the outputs finish configuring before anything maps
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("sway never became ready (display %q, ipc %q):\n%s", r.display, r.ipc, r.proc.log)
}

func (r *swayRig) msg(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "swaymsg", append([]string{"-s", r.ipc}, args...)...)
	cmd.Env = r.env
	out, err := cmd.Output()
	return string(out), err
}

// diag is what to read when something did not arrive: sway's own log, its inputs and its seats.
func (r *swayRig) diag() string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- sway log (tail)\n%s\n", r.proc.log)
	for _, q := range []string{"get_inputs", "get_seats"} {
		out, err := r.msg("-t", q)
		fmt.Fprintf(&b, "--- swaymsg -t %s (err %v)\n%s\n", q, err, out)
	}
	return b.String()
}

func (r *swayRig) clientEnv() []string {
	return append(append([]string{}, r.env...), "WAYLAND_DISPLAY="+r.display)
}

type swayRect struct{ X, Y, Width, Height int }

type swayNode struct {
	Type       string     `json:"type"`
	Name       string     `json:"name"`
	PID        int        `json:"pid"`
	Rect       swayRect   `json:"rect"`
	WindowRect swayRect   `json:"window_rect"`
	Nodes      []swayNode `json:"nodes"`
	Floating   []swayNode `json:"floating_nodes"`
}

// winInfo is where a client's content sits in the desktop layout.
type winInfo struct {
	output string
	x, y   int
	w, h   int
}

func findWindow(n swayNode, pid int, output string) (winInfo, bool) {
	if n.Type == "output" {
		output = n.Name
	}
	if pid != 0 && n.PID == pid {
		return winInfo{output: output, x: n.Rect.X + n.WindowRect.X, y: n.Rect.Y + n.WindowRect.Y,
			w: n.WindowRect.Width, h: n.WindowRect.Height}, true
	}
	for _, c := range append(append([]swayNode{}, n.Nodes...), n.Floating...) {
		if w, ok := findWindow(c, pid, output); ok {
			return w, true
		}
	}
	return winInfo{}, false
}

// ---- wev, the controlled target ----

// wevEvent is one thing a Wayland client received, parsed from wev's output.
type wevEvent struct {
	Kind          string // motion, button, key, sym
	X, Y          float64
	Button, State int
	Sym, UTF8     string
	At            time.Time
}

var (
	// A pointer enter carries the position too (the first "motion" a window sees is its enter):
	//   enter: serial: 25; surface: 3, x, y: 512.000000, 384.000000
	// and motion reads "motion: time: N; x, y: A, B". The older "x: A; y: B" spelling is kept
	// as a fallback.
	reWevPointerPos = regexp.MustCompile(`wl_pointer\]\s+(?:motion|enter):`)
	reWevXY         = regexp.MustCompile(`\bx, y: (-?[0-9.]+), (-?[0-9.]+)`)
	reWevXYOld      = regexp.MustCompile(`\b(?:surface_)?x: (-?[0-9.]+);\s*(?:surface_)?y: (-?[0-9.]+)`)
	reWevButtonLine = regexp.MustCompile(`wl_pointer\]\s+button:`)
	reWevKeyLine    = regexp.MustCompile(`wl_keyboard\]\s+key:`)
	reWevNumField   = regexp.MustCompile(`\bbutton: (\d+)`)
	reWevState      = regexp.MustCompile(`\bstate: (\d+)`)
	// The symbol of a key is a continuation line with no interface prefix:
	//   "                              sym: f            (102), utf8: 'f'"
	// and Return's text is the two characters \r. The prefixed spelling is accepted too.
	reWevSym = regexp.MustCompile(`^\s*(?:\[[^\]]*\]\s*)?sym: (\S+)\s+\((\d+)\)(?:, utf8: '(.*)')?\s*$`)
)

func parseWev(line string, keyState *int) (wevEvent, bool) {
	if reWevPointerPos.MatchString(line) {
		m := reWevXY.FindStringSubmatch(line)
		if m == nil {
			m = reWevXYOld.FindStringSubmatch(line)
		}
		if m != nil {
			x, _ := strconv.ParseFloat(m[1], 64)
			y, _ := strconv.ParseFloat(m[2], 64)
			return wevEvent{Kind: "motion", X: x, Y: y}, true
		}
		return wevEvent{}, false
	}
	if reWevButtonLine.MatchString(line) {
		// The button code is the last "button: N" on the line (the line itself starts with one).
		all := reWevNumField.FindAllStringSubmatch(line, -1)
		st := reWevState.FindStringSubmatch(line)
		if len(all) > 0 && st != nil {
			b, _ := strconv.Atoi(all[len(all)-1][1])
			s, _ := strconv.Atoi(st[1])
			return wevEvent{Kind: "button", Button: b, State: s}, true
		}
		return wevEvent{}, false
	}
	if reWevKeyLine.MatchString(line) {
		if st := reWevState.FindStringSubmatch(line); st != nil {
			s, _ := strconv.Atoi(st[1])
			*keyState = s
			return wevEvent{Kind: "key", State: s}, true
		}
		return wevEvent{}, false
	}
	// A symbol belongs to the key line before it: without one (or with no valid state) it is noise.
	if m := reWevSym.FindStringSubmatch(line); m != nil && *keyState >= 0 {
		return wevEvent{Kind: "sym", Sym: m[1], UTF8: m[3], State: *keyState}, true
	}
	return wevEvent{}, false
}

const btnLeftCode = 272 // BTN_LEFT

type wevWindow struct {
	proc     *liveProc
	info     winInfo
	readDone chan struct{}
	diag     func() string // sway's side of the story, for failure messages

	mu     sync.Mutex
	events []wevEvent
	raw    []string
}

// startWev opens a wev window on the named output and waits until sway has mapped it. The window
// must fill its output: the test's coordinate arithmetic rests on that, so it is checked.
func (r *swayRig) startWev(t *testing.T, output string, outW, outH int) *wevWindow {
	t.Helper()
	if _, err := r.msg("focus", "output", output); err != nil {
		t.Fatalf("focus output %s: %v", output, err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// The write end is ours to close even if the start fails; the reader ends at EOF or when the
	// read end is closed at cleanup, which registers before the process's own and so runs after
	// it has stopped.
	closeWrite := sync.OnceFunc(func() { _ = pw.Close() })
	defer closeWrite()
	w := &wevWindow{readDone: make(chan struct{}), diag: r.diag}
	go w.read(pr)
	t.Cleanup(func() {
		_ = pr.Close()
		select {
		case <-w.readDone:
		case <-time.After(5 * time.Second):
			t.Errorf("the wev reader (%s) did not stop", output)
		}
	})
	// stdbuf keeps wev's stdout line-buffered on a pipe.
	cmd := exec.Command("stdbuf", "-oL", "-eL", "wev")
	cmd.Env = r.clientEnv()
	cmd.Dir = r.dir
	cmd.Stdout = pw
	w.proc = startLiveProc(t, "wev@"+output, cmd)
	closeWrite()

	deadline := time.Now().Add(20 * time.Second)
	for {
		select {
		case <-w.proc.done:
			t.Fatalf("wev exited early:\n%s", w.proc.log)
		default:
		}
		if out, err := r.msg("-t", "get_tree"); err == nil {
			var root swayNode
			if json.Unmarshal([]byte(out), &root) == nil {
				if info, ok := findWindow(root, w.proc.pid, ""); ok && info.w > 0 {
					w.info = info
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("wev window never mapped on %s:\n%s\n%s", output, w.proc.log, r.diag())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if w.info.output != output || w.info.w != outW || w.info.h != outH {
		t.Fatalf("wev window = %+v, want it to fill %s (%dx%d): coordinates would not line up", w.info, output, outW, outH)
	}
	return w
}

func (w *wevWindow) read(r io.ReadCloser) {
	defer close(w.readDone)
	defer r.Close()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	keyState := -1
	for sc.Scan() {
		line := sc.Text()
		ev, ok := parseWev(line, &keyState)
		w.mu.Lock()
		w.raw = append(w.raw, line)
		if len(w.raw) > 120 {
			w.raw = w.raw[len(w.raw)-120:]
		}
		if ok {
			ev.At = time.Now()
			w.events = append(w.events, ev)
		}
		w.mu.Unlock()
	}
}

func (w *wevWindow) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.events)
}

func (w *wevWindow) since(mark int) []wevEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]wevEvent(nil), w.events[mark:]...)
}

func (w *wevWindow) dump() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Join(w.raw, "\n")
}

// surface maps desktop logical coordinates to this window's surface coordinates.
func (w *wevWindow) surface(x, y float64) (float64, float64) {
	return x - float64(w.info.x), y - float64(w.info.y)
}

func (w *wevWindow) await(t *testing.T, what string, mark int, pred func([]wevEvent) bool) []wevEvent {
	t.Helper()
	deadline := time.Now().Add(waitFor)
	for {
		evs := w.since(mark)
		if pred(evs) {
			return evs
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s in wev; its last lines:\n%s\n%s", what, w.dump(), w.diag())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func countButton(evs []wevEvent, state int) int {
	n := 0
	for _, e := range evs {
		if e.Kind == "button" && e.Button == btnLeftCode && e.State == state {
			n++
		}
	}
	return n
}

func motionNear(evs []wevEvent, x, y, tol float64) bool {
	for _, e := range evs {
		if e.Kind == "motion" && absFloat(e.X-x) <= tol && absFloat(e.Y-y) <= tol {
			return true
		}
	}
	return false
}

func absFloat(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// typedText is the text of the keys that went down, as the client's keymap resolved them. Return
// is left out (wev prints its text as the escape \r): it is checked by its keysym (symPressed).
func typedText(evs []wevEvent) string {
	var b strings.Builder
	for _, e := range evs {
		if e.Kind == "sym" && e.State == 1 && e.Sym != "Return" {
			b.WriteString(e.UTF8)
		}
	}
	return b.String()
}

func symPressed(evs []wevEvent, sym string) bool {
	for _, e := range evs {
		if e.Kind == "sym" && e.State == 1 && e.Sym == sym {
			return true
		}
	}
	return false
}

// primeSeat gives the headless seat its devices before any client binds it: a virtual pointer
// per output and a virtual keyboard with a keymap, from the seat keeper Input that the whole test
// keeps connected. A headless sway starts with no input devices, so a client that binds the seat
// earlier would see capabilities "none" and a keymap of format 0 (no keymap) and then never get
// focus or events.
func primeSeat(t *testing.T, in *wayland.Input) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, p := range []desktop.Point{{X: 800, Y: 500}, {X: 2112, Y: 384}} {
		if err := in.Move(ctx, p); err != nil {
			t.Fatalf("priming the pointer at %+v: %v", p, err)
		}
	}
	if err := in.Keys(ctx, []string{"enter"}); err != nil {
		t.Fatalf("priming the keyboard: %v", err)
	}
}

// primeDelivery pokes the window with inert input (pointer wiggles, a Shift tap) until wev has
// actually logged a pointer event and, when asked, a key event: only then are the real
// assertions meaningful. It is only for the seat keeper, before a baseline mark is taken: the
// events it sends never fall inside a measured turn.
func primeDelivery(t *testing.T, in *wayland.Input, w *wevWindow, keyboard bool) {
	t.Helper()
	cx, cy := float64(w.info.x+w.info.w/2), float64(w.info.y+w.info.h/2)
	mark := w.mark()
	deadline := time.Now().Add(20 * time.Second)
	for i := 0; ; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := in.Move(ctx, desktop.Point{X: cx + float64(10*(i%2)), Y: cy})
		if err == nil && keyboard {
			err = in.Keys(ctx, []string{"shift"})
		}
		cancel()
		if err != nil {
			t.Fatalf("priming input: %v", err)
		}
		time.Sleep(150 * time.Millisecond)
		ptr, key := false, !keyboard
		for _, e := range w.since(mark) {
			ptr = ptr || e.Kind == "motion"
			key = key || e.Kind == "key"
		}
		if ptr && key {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("wev never received the inert input (pointer %v, key %v); its last lines:\n%s\n%s", ptr, key, w.dump(), w.diag())
		}
	}
}

// ---- the daemon under test ----

type liveRunner struct {
	mu   sync.Mutex
	cmds []tools.Cmd
}

func (r *liveRunner) Run(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, c)
	return tools.CmdResult{Stdout: []byte("fazai-live\n")}, nil
}

func (r *liveRunner) calls() []tools.Cmd {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]tools.Cmd(nil), r.cmds...)
}

type liveDaemon struct {
	h      *harness
	e      fakeEnv
	screen *wayland.Screen
	input  *wayland.Input
	runner *liveRunner
	cols   []*collector
}

// sub subscribes to the controller's events. At the end of the test every event seen must marshal
// to JSON: the IPC and the UI send them that way, and an unmarshalable one (a NaN level, a bad
// time) would otherwise be dropped without a trace.
func (d *liveDaemon) sub() *collector {
	c := d.h.subscribe()
	d.cols = append(d.cols, c)
	return c
}

func (d *liveDaemon) wantEventsMarshal(t *testing.T) {
	t.Helper()
	total := 0
	for _, c := range d.cols {
		for drained := false; !drained; {
			select {
			case ev, ok := <-c.ch:
				// The collector's stop has usually closed the channel already; its buffered
				// events are still delivered before the receive reports !ok.
				if !ok {
					drained = true
					break
				}
				c.seen = append(c.seen, ev)
			default:
				drained = true
			}
		}
		for _, ev := range c.seen {
			total++
			if _, err := json.Marshal(ev); err != nil {
				t.Errorf("event %s does not marshal to JSON: %v", ev.Kind, err)
			}
		}
	}
	if total == 0 {
		t.Error("no events were collected, so nothing was checked")
	}
}

type liveOpts struct {
	input           *wayland.Input // shared by the whole test; nil makes a private one
	settings        *core.Settings
	approvalTimeout time.Duration
	onActive        func(active bool)
	stepDelay       time.Duration
}

// newLiveDaemon builds the real core on the private compositor (the process environment must
// already point at it) with the fake claude wrapper. It is torn down with the test.
func newLiveDaemon(t *testing.T, o liveOpts) *liveDaemon {
	t.Helper()
	e := newFakeEnv(t, "")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// exec replaces the shell, so the wrapper's pid is the fake's and there is nothing to trap.
	script := fmt.Sprintf("#!/bin/sh\nFAZAI_TEST_HELPER=claude-live FAZAI_FAKE_SCENARIO= FAZAI_FAKE_PIDS=%s FAZAI_FAKE_SIGNALS=%s exec %s \"$@\"\n",
		shellQuote(e.pids), shellQuote(e.signals), shellQuote(self))
	if err := os.WriteFile(e.claude, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// Pin "focused" to the first output: registry order is the compositor's business.
	screen := &wayland.Screen{FocusedOutput: func(context.Context) (string, error) { return "HEADLESS-1", nil }}
	in := o.input
	if in == nil {
		in = wayland.NewInput()
	}
	d := &liveDaemon{e: e, screen: screen, input: in, runner: &liveRunner{}}
	// The Input outlives the daemon (the seat keeps its devices): put its test hooks back at
	// cleanup, which runs after the daemon closed.
	t.Cleanup(func() { in.OnActive, in.StepDelay = nil, 0 })
	in.OnActive = o.onActive
	if o.stepDelay > 0 {
		in.StepDelay = o.stepDelay
	}
	d.h = newHarness(t, harnessOpts{settings: o.settings, mod: func(c *coreDeps, sock string) {
		c.Screen, c.Input = d.screen, d.input
		c.Exec = tools.Exec{Runner: d.runner, Dir: e.dir, Environ: func() []string { return []string{"PATH=/usr/bin:/bin"} }}
		c.NewAgent = orchestrator.Claude
		c.Agent = agent.Options{
			Executable: e.claude, MCPExecutable: e.mcp, Socket: sock,
			InterruptTimeout: 2 * time.Second, ShutdownTimeout: 2 * time.Second,
		}
		if o.approvalTimeout > 0 {
			c.Timing.ApprovalTimeout = o.approvalTimeout
		}
	}})
	t.Cleanup(func() { d.wantEventsMarshal(t) })
	return d
}

// waitReply returns the n-th reply (1-based) the fake model produced in this daemon.
func (d *liveDaemon) waitReply(t *testing.T, n int) string {
	t.Helper()
	path := filepath.Join(d.e.signals, fmt.Sprintf("reply-%06d", n))
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			return string(b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the fake model never produced reply %d", n)
	return ""
}

func (d *liveDaemon) replyCount() int {
	m, _ := filepath.Glob(filepath.Join(d.e.signals, "reply-??????"))
	return len(m)
}

func logLatency(t *testing.T, name string, d time.Duration) {
	t.Helper()
	t.Logf("LATENCY %-40s %8.1f ms", name, float64(d.Microseconds())/1000)
}

// The parser against the wev lines seen on Boat (the sym lines and the enter line verbatim) and
// the key/button/motion spellings of wev's source. Pure: no compositor needed.
func TestParseWevLines(t *testing.T) {
	ks := -1
	if _, ok := parseWev("                              sym: f            (102), utf8: 'f'", &ks); ok {
		t.Error("a sym line before any key line was taken as an event")
	}
	ev, ok := parseWev("[14:      wl_pointer] enter: serial: 25; surface: 3, x, y: 512.000000, 384.000000", &ks)
	if !ok || ev.Kind != "motion" || ev.X != 512 || ev.Y != 384 {
		t.Errorf("enter = %+v ok=%v", ev, ok)
	}
	ev, ok = parseWev("[14:      wl_pointer] motion: time: 91279; x, y: 750.500000, 500.000000", &ks)
	if !ok || ev.Kind != "motion" || ev.X != 750.5 || ev.Y != 500 {
		t.Errorf("motion = %+v ok=%v", ev, ok)
	}
	ev, ok = parseWev("[14:      wl_pointer] button: serial: 26; time: 91300; button: 272 (left); state: 1 (pressed)", &ks)
	if !ok || ev.Kind != "button" || ev.Button != 272 || ev.State != 1 {
		t.Errorf("button = %+v ok=%v", ev, ok)
	}
	ev, ok = parseWev("[ 9:     wl_keyboard] key: serial: 73; time: 6838310; key: 30; state: 1 (pressed)", &ks)
	if !ok || ev.Kind != "key" || ev.State != 1 || ks != 1 {
		t.Errorf("key = %+v ok=%v state=%d", ev, ok, ks)
	}
	ev, ok = parseWev("                              sym: f            (102), utf8: 'f'", &ks)
	if !ok || ev.Kind != "sym" || ev.Sym != "f" || ev.UTF8 != "f" || ev.State != 1 {
		t.Errorf("sym = %+v ok=%v", ev, ok)
	}
	ev, ok = parseWev("                              sym: Return       (65293), utf8: '\\r'", &ks)
	if !ok || ev.Sym != "Return" || ev.UTF8 != `\r` {
		t.Errorf("Return sym = %+v ok=%v", ev, ok)
	}
	if got := typedText([]wevEvent{
		{Kind: "sym", Sym: "f", UTF8: "f", State: 1}, {Kind: "sym", Sym: "Return", UTF8: `\r`, State: 1},
		{Kind: "sym", Sym: "g", UTF8: "g", State: 0}, {Kind: "sym", Sym: "space", UTF8: " ", State: 1},
	}); got != "f " {
		t.Errorf("typedText = %q, want only pressed non-Return keys", got)
	}
}

// ---- the test ----

func TestLiveSway(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_SWAY") != "1" {
		t.Skip("set FAZAI_LIVE_SWAY=1 (headless sway with wev; run on a Boat VM, never on the user's desktop)")
	}
	rig := startSway(t)
	// Every desktop service reads these at use: point them at the private compositor only.
	t.Setenv("XDG_RUNTIME_DIR", rig.dir)
	t.Setenv("WAYLAND_DISPLAY", rig.display)
	for _, k := range []string{"NIRI_SOCKET", "DISPLAY", "SWAYSOCK", "HYPRLAND_INSTANCE_SIGNATURE", "I3SOCK"} {
		t.Setenv(k, "")
	}
	// The seat keeper stands for the physical devices of a real desktop: it creates the virtual
	// pointers and keyboard before any client maps and stays connected until sway exits, so the
	// seat keeps its capabilities. It only gets the windows ready; it never sends input during a
	// turn, a pause or a resume. The Input the daemons drive is a separate one that may
	// disconnect (a takeover stop does that) without dropping the seat's capabilities.
	keeper := wayland.NewInput()
	primeSeat(t, keeper)
	shared := wayland.NewInput()
	a := rig.startWev(t, "HEADLESS-1", 1600, 1000)
	primeDelivery(t, keeper, a, true)

	t.Run("outputs", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s := &wayland.Screen{}
		outs, err := s.Outputs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]desktop.Rect{
			"HEADLESS-1": {X: 0, Y: 0, W: 1600, H: 1000},
			"HEADLESS-2": {X: 1600, Y: 0, W: 1024, H: 768},
		}
		seen := 0
		for _, o := range outs {
			w, ok := want[o.Name]
			if !ok {
				continue
			}
			seen++
			if o.Logical != w || o.Scale != 1 {
				t.Errorf("%s = %+v scale %v, want %+v scale 1", o.Name, o.Logical, o.Scale, w)
			}
		}
		if seen != len(want) {
			t.Fatalf("outputs = %+v, want %v", outs, want)
		}
		for i, name := range []string{"HEADLESS-1", "HEADLESS-1", "HEADLESS-2"} {
			start := time.Now()
			c, err := s.Capture(ctx, name)
			took := time.Since(start)
			if err != nil {
				t.Fatalf("capture %s: %v", name, err)
			}
			b := c.Image.Bounds()
			if b.Dx() != int(want[name].W) || b.Dy() != int(want[name].H) {
				t.Errorf("capture %s = %dx%d, want %vx%v", name, b.Dx(), b.Dy(), want[name].W, want[name].H)
			}
			if i < 2 {
				logLatency(t, fmt.Sprintf("raw Screen.Capture %s #%d", name, i+1), took)
			}
		}
	})

	t.Run("voice to click and typing", func(t *testing.T) {
		d := newLiveDaemon(t, liveOpts{input: shared})
		h := d.h
		h.voice.text = "shot; click 600 400; type faz aí; keys enter"
		c := d.sub()
		mark := a.mark()

		t0 := time.Now()
		h.mustCall("ctl.talk", map[string]string{"Action": "start"}, nil)
		c.untilState(core.StateListening)
		logLatency(t, "ctl talk start -> listening event", time.Since(t0))
		h.waitFor("dictation start", func() bool { return h.voice.last() != nil })
		dict := h.voice.last()
		select {
		case dict.partials <- hexapi.Partial{Stable: "shot click", Tentative: "type"}:
		case <-time.After(waitFor):
			t.Fatal("partials were not consumed")
		}
		if p := c.untilKind(core.EvPartial); p.Text != "shot click" || p.Tentative != "type" {
			t.Errorf("partial = %q + %q", p.Text, p.Tentative)
		}

		t1 := time.Now()
		h.mustCall("ctl.talk", map[string]string{"Action": "stop"}, nil)
		if um := c.untilKind(core.EvUserMessage); um.Text != h.voice.text {
			t.Errorf("user message = %q", um.Text)
		}
		logLatency(t, "ctl talk stop -> transcript", time.Since(t1))
		c.untilKind(core.EvAssistantDelta)
		logLatency(t, "stop -> first delta (cold claude, 4 tool calls)", time.Since(t1))
		c.untilState(core.StateDone)
		logLatency(t, "stop -> done", time.Since(t1))

		steps := wantSteps(t, c.reply(), "shot", "click", "type", "keys")
		wantDims(t, steps[0], 1280, 800) // the 1600x1000 output scaled to a long edge of 1280
		logLatency(t, "screenshot tool roundtrip (cold)", time.Duration(steps[0].ms*float64(time.Millisecond)))

		// Image (600,400) of a 1280x800 picture of a 1600x1000 output is logical (750,500): not
		// the centre the seat keeper left the pointer at, so the click must really move it.
		sx, sy := a.surface(750, 500)
		evs := a.await(t, "click and typing", mark, func(evs []wevEvent) bool {
			return countButton(evs, 0) >= 1 && symPressed(evs, "Return")
		})
		if !motionNear(evs, sx, sy, 2.5) {
			t.Errorf("the pointer never reached the mapped target (%.0f,%.0f): %+v", sx, sy, evs)
		}
		if p, r := countButton(evs, 1), countButton(evs, 0); p != 1 || r != 1 {
			t.Errorf("left button pressed %d and released %d times, want 1 and 1", p, r)
		}
		if got := typedText(evs); got != "faz aí" {
			t.Errorf("client received text %q, want %q", got, "faz aí")
		}

		// A typed follow-up on the warm session: two screenshots, cold-vs-warm.
		c2 := d.sub()
		h.ask("shot; shot")
		c2.untilState(core.StateDone)
		warm := wantSteps(t, c2.reply(), "shot", "shot")
		logLatency(t, "screenshot tool roundtrip (warm #1)", time.Duration(warm[0].ms*float64(time.Millisecond)))
		logLatency(t, "screenshot tool roundtrip (warm #2)", time.Duration(warm[1].ms*float64(time.Millisecond)))

		// A second dictation on the warm session whose reply is text only: stop -> first token.
		prev := h.voice.last()
		h.voice.text = "hello there"
		c3 := d.sub()
		h.mustCall("ctl.talk", map[string]string{"Action": "start"}, nil)
		c3.untilState(core.StateListening)
		h.waitFor("second dictation", func() bool { return h.voice.last() != prev })
		t2 := time.Now()
		h.mustCall("ctl.talk", map[string]string{"Action": "stop"}, nil)
		c3.untilKind(core.EvAssistantDelta)
		logLatency(t, "stop -> first delta (warm claude, text only)", time.Since(t2))
		c3.untilState(core.StateDone)

		h.closeNow()
		d.e.wantGone(t)
	})

	t.Run("multiline typing", func(t *testing.T) {
		d := newLiveDaemon(t, liveOpts{input: shared})
		c := d.sub()
		mark := a.mark()
		d.h.ask(`shot; click 600 400; type line one\nline two`)
		c.untilState(core.StateDone)
		wantSteps(t, c.reply(), "shot", "click", "type")

		// The step title is one line, with the break shown as ⏎; the text itself is typed with
		// a real Enter between the lines.
		title := ""
		for _, ev := range c.seen {
			if ev.Kind == core.EvStepStarted && ev.Step != nil && ev.Step.Tool == "type_text" {
				title = ev.Step.Title
			}
		}
		if title == "" || strings.ContainsAny(title, "\r\n\v\f\u0085\u2028\u2029") || !strings.Contains(title, "⏎") {
			t.Errorf("type_text step title = %q, want one line with ⏎", title)
		}
		evs := a.await(t, "the typed lines", mark, func(evs []wevEvent) bool {
			return strings.Contains(typedText(evs), "line two") && symPressed(evs, "Return")
		})
		if got := typedText(evs); got != "line oneline two" {
			t.Errorf("client received text %q, want the two lines without their break", got)
		}
		d.h.closeNow()
		d.e.wantGone(t)
	})

	t.Run("second output", func(t *testing.T) {
		b := rig.startWev(t, "HEADLESS-2", 1024, 768)
		primeDelivery(t, keeper, b, false)
		d := newLiveDaemon(t, liveOpts{input: shared})
		h := d.h
		c := d.sub()
		markA, markB := a.mark(), b.mark()
		h.ask("shot HEADLESS-2; click 512 384")
		c.untilState(core.StateDone)
		steps := wantSteps(t, c.reply(), "shot", "click")
		wantDims(t, steps[0], 1024, 768) // under the 1280 limit: not scaled

		// The click targets the output chosen by the screenshot: origin 1600, surface (512,384).
		evs := b.await(t, "click on the second output", markB, func(evs []wevEvent) bool { return countButton(evs, 0) >= 1 })
		if !motionNear(evs, 512, 384, 2.5) {
			t.Errorf("pointer never reached (512,384) of the second output: %+v", evs)
		}
		if p, r := countButton(evs, 1), countButton(evs, 0); p != 1 || r != 1 {
			t.Errorf("second output: pressed %d, released %d, want 1 and 1", p, r)
		}
		if n := countButton(a.since(markA), 1); n != 0 {
			t.Errorf("the first output's window got %d presses meant for the second", n)
		}
		h.closeNow()
		d.e.wantGone(t)
	})

	t.Run("approvals", func(t *testing.T) {
		clickScript := "shot; click 600 400"
		everything := func() *core.Settings {
			s := core.DefaultSettings()
			s.Approvals = core.ApproveEverything
			return &s
		}
		noInput := func(t *testing.T, mark int) {
			t.Helper()
			time.Sleep(400 * time.Millisecond) // a late event would land in this window
			if evs := a.since(mark); len(evs) != 0 {
				t.Errorf("the window received %d input events although the action was not approved: %+v", len(evs), evs)
			}
		}

		t.Run("deny", func(t *testing.T) {
			d := newLiveDaemon(t, liveOpts{input: shared, settings: everything()})
			c := d.sub()
			mark := a.mark()
			d.h.ask(clickScript)
			req := c.untilKind(core.EvApprovalRequested)
			if req.Approval == nil {
				t.Fatal("approval event without an approval")
			}
			d.h.ctl.Answer(req.Approval.ID, false)
			c.untilState(core.StateDone)
			steps := parseSteps(t, c.reply())
			if len(steps) != 2 || !steps[1].failed || !strings.Contains(steps[1].body, "denied") {
				t.Errorf("reply = %q, want a denied click", c.reply())
			}
			noInput(t, mark)
			d.h.closeNow()
			d.e.wantGone(t)
		})

		t.Run("expiry", func(t *testing.T) {
			d := newLiveDaemon(t, liveOpts{input: shared, settings: everything(), approvalTimeout: 300 * time.Millisecond})
			c := d.sub()
			mark := a.mark()
			d.h.ask(clickScript)
			c.untilKind(core.EvApprovalRequested)
			res := c.until("approval expiry", func(e core.Event) bool { return e.Kind == core.EvApprovalResolved })
			if res.Approval == nil || !res.Approval.Expired || res.Approval.Allowed == nil || *res.Approval.Allowed {
				t.Errorf("resolution = %+v, want expired and denied", res.Approval)
			}
			c.untilState(core.StateDone)
			steps := parseSteps(t, c.reply())
			if len(steps) != 2 || !steps[1].failed || !strings.Contains(steps[1].body, "in time") {
				t.Errorf("reply = %q, want an expired click", c.reply())
			}
			noInput(t, mark)
			d.h.closeNow()
			d.e.wantGone(t)
		})

		t.Run("allow", func(t *testing.T) {
			d := newLiveDaemon(t, liveOpts{input: shared, settings: everything()})
			c := d.sub()
			mark := a.mark()
			d.h.ask(clickScript)
			req := c.untilKind(core.EvApprovalRequested)
			if req.Approval == nil {
				t.Fatal("approval event without an approval")
			}
			if evs := a.since(mark); len(evs) != 0 {
				t.Errorf("input arrived before the answer: %+v", evs)
			}
			d.h.ctl.Answer(req.Approval.ID, true)
			c.untilState(core.StateDone)
			wantSteps(t, c.reply(), "shot", "click")
			sx, sy := a.surface(750, 500)
			evs := a.await(t, "the approved click", mark, func(evs []wevEvent) bool { return countButton(evs, 0) >= 1 })
			if !motionNear(evs, sx, sy, 2.5) || countButton(evs, 1) != 1 {
				t.Errorf("approved click: %+v", evs)
			}
			d.h.closeNow()
			d.e.wantGone(t)
		})

		// run_command asks even when approvals are off; only the fake runner ever "runs" anything.
		t.Run("run_command", func(t *testing.T) {
			s := core.DefaultSettings()
			s.Approvals = core.ApproveNothing
			d := newLiveDaemon(t, liveOpts{input: shared, settings: &s})
			c := d.sub()
			d.h.ask("cmd echo fazai-live")
			req := c.untilKind(core.EvApprovalRequested)
			if req.Approval == nil || !strings.Contains(req.Approval.Detail, "echo fazai-live") {
				t.Fatalf("approval = %+v, want the exact command line", req.Approval)
			}
			d.h.ctl.Answer(req.Approval.ID, false)
			c.untilState(core.StateDone)
			if n := len(d.runner.calls()); n != 0 {
				t.Errorf("a denied command ran %d time(s)", n)
			}
			if steps := parseSteps(t, c.reply()); len(steps) != 1 || !steps[0].failed || !strings.Contains(steps[0].body, "denied") {
				t.Errorf("reply = %q, want a denied command", c.reply())
			}

			c2 := d.sub()
			d.h.ask("cmd echo fazai-live")
			req2 := c2.untilKind(core.EvApprovalRequested)
			if req2.Approval == nil {
				t.Fatal("second approval event without an approval")
			}
			d.h.ctl.Answer(req2.Approval.ID, true)
			c2.untilState(core.StateDone)
			calls := d.runner.calls()
			if len(calls) != 1 || len(calls[0].Argv) != 3 || calls[0].Argv[0] != "/bin/sh" || calls[0].Argv[2] != "echo fazai-live" {
				t.Errorf("runner calls = %+v, want exactly /bin/sh -c 'echo fazai-live'", calls)
			}
			if steps := wantSteps(t, c2.reply(), "cmd"); !strings.Contains(steps[0].body, "fazai-live") {
				t.Errorf("command result = %q", steps[0].body)
			}
			d.h.closeNow()
			d.e.wantGone(t)
		})
	})

	// takeoverRun starts a turn whose drag is interrupted by a fake physical click, sent only
	// after wev has really received the button press (an event at the start of the action could
	// precede the press and prove nothing). The later steps of the same turn must fail at once.
	const takeoverScript = "shot; drag 200 200 1000 700; click 100 700; keys enter; resume: shot; click 100 700"
	takeoverRun := func(t *testing.T) (*liveDaemon, *collector, int) {
		t.Helper()
		var d *liveDaemon
		var armed atomic.Bool
		mark := a.mark()

		// The watcher goroutine is tracked and bounded: cleanup (registered before the daemon
		// and the turn exist, so it runs after them) stops it and waits for it, and its send
		// gives up when that happens.
		ctx, cancel := context.WithCancel(context.Background())
		var (
			wmu    sync.Mutex
			wclose bool
			wg     sync.WaitGroup
		)
		t.Cleanup(func() {
			wmu.Lock()
			wclose = true
			wmu.Unlock()
			cancel()
			wg.Wait()
		})
		spawn := func(f func()) {
			wmu.Lock()
			defer wmu.Unlock()
			if wclose {
				return
			}
			wg.Add(1)
			go func() { defer wg.Done(); f() }()
		}
		onActive := func(active bool) {
			if !active || !armed.CompareAndSwap(true, false) {
				return
			}
			spawn(func() {
				tick := time.NewTicker(5 * time.Millisecond)
				defer tick.Stop()
				deadline := time.After(10 * time.Second)
				for {
					select {
					case <-ctx.Done():
						return
					case <-deadline:
						return
					case <-tick.C:
					}
					if countButton(a.since(mark), 1) > 0 {
						select {
						case d.h.watcher.events <- takeover.Event{Kind: takeover.Click, At: time.Now()}:
						case <-ctx.Done():
						}
						return
					}
				}
			})
		}
		// A modest step delay keeps the glide after the press long enough to interrupt.
		d = newLiveDaemon(t, liveOpts{input: shared, onActive: onActive, stepDelay: 25 * time.Millisecond})
		armed.Store(true)
		c := d.sub()
		d.h.ask(takeoverScript)
		c.untilState(core.StatePaused)

		// The model's turn went on after the pause: in flight and later calls all got the exact text.
		steps := parseSteps(t, d.waitReply(t, 1))
		if len(steps) != 4 || steps[0].verb != "shot" || steps[0].failed {
			t.Fatalf("first turn = %+v, want shot ok then three refused actions", steps)
		}
		for _, s := range steps[1:] {
			if !s.failed || !strings.Contains(s.body, orchestrator.PausedText) {
				t.Errorf("%s = %q, want the exact paused text %q", s.verb, s.body, orchestrator.PausedText)
			}
		}
		for _, s := range steps[2:] {
			if s.ms > 1000 {
				t.Errorf("%s took %.0f ms after the pause, want an immediate refusal", s.verb, s.ms)
			}
		}

		// Held input is released: every press is matched, then nothing else happens.
		evs := a.await(t, "balanced release", mark, func(evs []wevEvent) bool {
			return countButton(evs, 1) >= 1 && countButton(evs, 1) == countButton(evs, 0)
		})
		n := len(evs)
		time.Sleep(500 * time.Millisecond)
		if got := a.since(mark); len(got) != n {
			t.Errorf("the window got %d more events after the pause: %+v", len(got)-n, got[n:])
		}
		if motionNear(evs, 125, 875, 3) {
			t.Errorf("the refused click at (125,875) moved the pointer: %+v", evs)
		}
		return d, c, mark
	}

	t.Run("takeover then resume", func(t *testing.T) {
		d, c, _ := takeoverRun(t)
		rmark := a.mark()
		d.h.ctl.Resume()
		c.untilState(core.StateDone)

		// Resume continues with fresh grounding; it does not replay the interrupted drag.
		steps := wantSteps(t, d.waitReply(t, 2), "shot", "click")
		wantDims(t, steps[0], 1280, 800)
		evs := a.await(t, "the resumed click", rmark, func(evs []wevEvent) bool { return countButton(evs, 0) >= 1 })
		if !motionNear(evs, 125, 875, 3) {
			t.Errorf("resumed click never reached (125,875): %+v", evs)
		}
		if motionNear(evs, 1250, 875, 3) {
			t.Errorf("the interrupted drag was replayed: %+v", evs)
		}
		if p, r := countButton(evs, 1), countButton(evs, 0); p != 1 || r != 1 {
			t.Errorf("after Resume: pressed %d, released %d, want exactly one click", p, r)
		}
		if n := d.replyCount(); n != 2 {
			t.Errorf("the model answered %d times, want the turn and one follow-up", n)
		}
		d.h.closeNow()
		d.e.wantGone(t)
	})

	t.Run("takeover then escape", func(t *testing.T) {
		d, c, mark := takeoverRun(t)
		select {
		case d.h.watcher.events <- takeover.Event{Kind: takeover.Escape, At: time.Now()}:
		case <-time.After(waitFor):
			t.Fatal("the fake watcher did not take the Escape event")
		}
		c.untilState(core.StateIdle)
		time.Sleep(500 * time.Millisecond)
		evs := a.since(mark)
		if p, r := countButton(evs, 1), countButton(evs, 0); p != r {
			t.Errorf("after Escape: pressed %d, released %d", p, r)
		}
		if n := d.replyCount(); n != 1 {
			t.Errorf("the model answered %d times, want only the interrupted turn", n)
		}
		d.h.closeNow()
		d.e.wantGone(t)
	})

	select {
	case <-rig.proc.done:
		t.Errorf("sway died during the test:\n%s", rig.proc.log)
	default:
	}
}
