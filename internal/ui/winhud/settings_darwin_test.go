package winhud

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/setup"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// testPermission is a permission macOS grants when the test says.
type testPermission struct {
	granted atomic.Bool
	asked   atomic.Int32
	answer  chan error // what Request returns, once it does
}

func newTestPermission() *testPermission { return &testPermission{answer: make(chan error, 4)} }

func (p *testPermission) as(title string) Permission {
	return Permission{Title: title, Why: "Lets fazai see the screen.", Granted: p.granted.Load, Request: func() error {
		p.asked.Add(1)
		return <-p.answer
	}}
}

// real is a click of the user's now.
func (r *macRig) real() cocoa.Action {
	return cocoa.Action{Real: true, Input: cocoa.Input{At: r.m.uptime()}}
}

func newSettingsRig(t *testing.T, perms ...Permission) (*macRig, *fakeForm) {
	t.Helper()
	m := newFakeMac()
	r := startMacRig(t, m, newHUD(m, Options{Permissions: perms}), newMacCtl())
	r.h.Show("window")
	r.until("the settings window", func() bool { return len(m.forms) == 1 && m.forms[0].visible })
	return r, m.forms[0]
}

// use clicks a control as the user, and lets the HUD act on it.
func (r *macRig) use(f *fakeForm, id ctlID) {
	r.t.Helper()
	time.Sleep(3 * time.Millisecond)
	r.main(func() {
		if !f.use(id, r.real()) {
			r.t.Errorf("control %d can't be used", id)
		}
	})
	r.idle()
}

func TestMacSettingsSave(t *testing.T) {
	r, f := newSettingsRig(t)
	r.main(func() {
		if !f.key || f.states[int(ctlSave)].Disabled != true {
			t.Errorf("opened with key %t, Save %+v", f.key, f.states[int(ctlSave)])
		}
		for id, c := range f.ctls {
			if strings.Contains(c.Text, "&") {
				t.Errorf("control %d keeps its Alt mnemonic: %q", id, c.Text)
			}
			if (c.Kind == cocoa.ControlEdit || c.Kind == cocoa.ControlList) && c.Name == "" {
				t.Errorf("control %d has no name for assistive technology", id)
			}
			if _, ok := f.at[id]; !ok && !f.states[id].Hidden {
				t.Errorf("control %d is shown but was never placed", id)
			}
		}
	})
	r.use(f, ctlEdge1)
	time.Sleep(3 * time.Millisecond)
	r.main(func() { f.types(ctlLanguage, "pt-BR", r.real()) })
	r.main(func() {
		if f.states[int(ctlSave)].Disabled || !f.states[int(ctlEdge1)].On || f.states[int(ctlEdge0)].On {
			t.Error("the draft is not shown")
		}
	})
	if r.ctl.Settings().Language != "" {
		t.Error("saved before Save")
	}
	r.use(f, ctlSave)
	if s := r.ctl.Settings(); s.Language != "pt-BR" || s.HUDEdge != "bottom" {
		t.Errorf("saved %+v", s)
	}
	// The capsule follows at once.
	r.ctl.state(core.StateThinking)
	r.until("the capsule at the bottom", func() bool { return r.capsule().visible && r.capsule().at.Y > 700 })

	r.ctl.set(func(*core.Status) { r.ctl.refuse = errors.New("a turn is running") })
	r.use(f, ctlEdge0)
	r.use(f, ctlSave)
	r.main(func() {
		if s := f.states[int(ctlFailure)]; s.Hidden || !strings.Contains(s.Text, "a turn is running") {
			t.Errorf("a refusal shows as %+v", s)
		}
		f.ev.Close()
	})
	r.until("the window closed", func() bool { return !f.visible })
	r.h.Show("settings")
	r.until("the window again", func() bool { return f.visible && f.key })
	r.main(func() {
		if !f.states[int(ctlEdge0)].On || len(r.m.forms) != 1 {
			t.Error("the draft is gone")
		}
	})
	if err := r.stop(); err != nil {
		t.Error(err)
	}
	if !f.closed {
		t.Error("the window was not freed")
	}
}

func TestMacSettingsThatAreFixed(t *testing.T) {
	m := newFakeMac()
	r := startMacRig(t, m, newHUD(m, Options{TakeoverRequired: true, AgentProblem: func(k core.AgentKind) string {
		if k == core.AgentOpenCode {
			return "OpenCode can't run here."
		}
		return ""
	}}), newMacCtl())
	r.h.Show("settings")
	r.until("the settings window", func() bool { return len(m.forms) == 1 && m.forms[0].visible })
	f := m.forms[0]
	r.main(func() {
		if f.states[int(ctlAgent0)].Disabled || f.states[int(ctlAgent1)].Disabled || !f.states[int(ctlAgent2)].Disabled {
			t.Error("only OpenCode must be turned off")
		}
		if s := f.states[int(ctlAgentHint)]; !strings.HasSuffix(s.Text, "OpenCode can't run here.") {
			t.Errorf("the hint is %q", s.Text)
		}
		if s := f.states[int(ctlTakeover)]; !s.On || !s.Disabled || !strings.Contains(f.states[int(ctlTakeoverHint)].Text, "can't be turned off") {
			t.Errorf("takeover detection shows as %+v", s)
		}
		f.ev.Click(int(ctlAgent2), true, r.real())
		f.ev.Click(int(ctlTakeover), false, r.real())
	})
	r.idle()
	r.main(func() {
		if f.states[int(ctlAgent2)].On || !f.states[int(ctlSave)].Disabled {
			t.Error("a control that is turned off changed the draft")
		}
	})
}

func TestMacSettingsKeys(t *testing.T) {
	r, f := newSettingsRig(t)
	key := func(id ctlID, esc bool) {
		time.Sleep(3 * time.Millisecond)
		r.main(func() { f.ev.Key(int(id), esc, r.real()) })
		r.idle()
	}
	r.main(func() { f.types(ctlSearch, "opus", cocoa.Action{}) }) // an input method's
	key(ctlSearch, false)
	r.main(func() {
		if f.focus != int(ctlModels) {
			t.Errorf("Return in the search went to %d", f.focus)
		}
	})
	key(ctlSearch, true)
	r.main(func() {
		if f.states[int(ctlSearch)].Text != "" || !f.visible {
			t.Error("Esc in a search closed the window or kept the search")
		}
		f.types(ctlLanguage, "en", cocoa.Action{})
	})
	key(ctlLanguage, false)
	if got := r.ctl.Settings().Language; got != "en" {
		t.Errorf("Return in a field saved %q", got)
	}
	key(0, true)
	r.until("the window closed by Esc", func() bool { return !f.visible })
}

func TestMacSettingsModels(t *testing.T) {
	r, f := newSettingsRig(t)
	r.ctl.events <- core.Event{Kind: core.EvModels, Models: &core.ModelList{
		Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "one", Name: "One"}, {ID: "two", Name: "Two"}},
	}}
	r.until("the models", func() bool { return len(f.rows) == 3 && f.selected == 0 })
	time.Sleep(3 * time.Millisecond)
	r.main(func() { f.ev.Pick(int(ctlModels), 2, r.real()) })
	r.until("the choice", func() bool { return f.selected == 2 })
	r.main(func() {
		f.ev.Pick(int(ctlModels), 1, cocoa.Action{Real: true, Input: cocoa.Input{At: r.m.uptime(), Own: true}})
	})
	r.idle()
	if f.selected != 2 {
		t.Error("fazai picked a model")
	}
}

func TestMacPermissionsOnTheUsersClickOnly(t *testing.T) {
	screen, a11y := newTestPermission(), newTestPermission()
	a11y.granted.Store(true)
	r, f := newSettingsRig(t, screen.as("Screen recording"), a11y.as("Accessibility"))
	r.until("the permissions read", func() bool { return !f.states[int(permissionButton(0))].Hidden })
	r.main(func() {
		if s := f.states[int(permissionLine(0))].Text; !strings.Contains(s, "Screen recording: Not allowed yet") {
			t.Errorf("missing: %q", s)
		}
		if s := f.states[int(permissionLine(1))].Text; !strings.Contains(s, "Accessibility: Allowed") || !f.states[int(permissionButton(1))].Hidden {
			t.Errorf("granted: %q", s)
		}
		if c := f.ctls[int(permissionButton(0))]; c.Name != "Allow Screen recording" {
			t.Errorf("the button is named %q", c.Name)
		}
	})
	before := r.m.uptime()
	button := permissionButton(0)
	try := func(what string, by cocoa.Action) {
		t.Helper()
		r.main(func() { f.use(button, by) })
		r.idle()
		if n := screen.asked.Load(); n != 0 {
			t.Fatalf("%s asked for a permission", what)
		}
	}
	try("a program without input", cocoa.Action{})
	try("fazai's own click", cocoa.Action{Real: true, Input: cocoa.Input{At: before + 5, Own: true}})
	err := r.h.Overlay().PassThrough(context.Background(), func() error {
		try("a click under a guard", r.real())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r.until("the window back", func() bool { return f.visible })
	try("a click from before a guard", cocoa.Action{Real: true, Input: cocoa.Input{At: before}})

	r.use(f, button)
	r.until("the question to macOS", func() bool { return screen.asked.Load() == 1 })
	r.main(func() {
		if !f.states[int(button)].Disabled || f.use(button, r.real()) {
			t.Error("it can be asked for twice at once")
		}
	})
	screen.answer <- errors.New("no answer")
	r.until("the failure", func() bool {
		return strings.Contains(f.states[int(permissionLine(0))].Text, "Couldn't ask for it: no answer")
	})
	r.use(f, button)
	r.until("the second question", func() bool { return screen.asked.Load() == 2 })
	screen.granted.Store(true)
	screen.answer <- nil
	r.until("the permission", func() bool {
		return strings.Contains(f.states[int(permissionLine(0))].Text, "Allowed") && f.states[int(button)].Hidden
	})
	if !slices.Contains(r.ctl.calls(), "recheck") {
		t.Error("the checks did not run again with a new permission")
	}
	if a11y.asked.Load() != 0 {
		t.Error("asked for the wrong permission")
	}
}

// The checks may be older than the window, and a permission can be taken away: both must run them
// again, or the window says that everything works when nothing does.
func TestMacPermissionChangesRunTheChecks(t *testing.T) {
	p := newTestPermission()
	p.granted.Store(true)
	r, f := newSettingsRig(t, p.as("Accessibility"))
	checks := func(n int) func() bool {
		return func() bool {
			got := 0
			for _, c := range r.ctl.calls() {
				if c == "recheck" {
					got++
				}
			}
			return got == n
		}
	}
	r.until("the checks after the first read", checks(1))
	r.main(func() { f.ev.Keyed() })
	r.idle()
	p.granted.Store(false)
	r.main(func() { f.ev.Keyed() })
	r.until("the checks after it was taken away, and none without a change", checks(2))
}

// Assistive technology uses a control with no click behind it. So could the agent, so that only
// counts while no turn runs.
func TestMacSettingsWithoutInput(t *testing.T) {
	r, f := newSettingsRig(t)
	r.main(func() { f.use(ctlApprove3, cocoa.Action{}) })
	r.until("the choice between turns", func() bool { return !f.states[int(ctlSave)].Disabled })
	r.use(f, ctlDiscard)
	r.ctl.state(core.StateActing)
	r.idle()
	r.main(func() { f.use(ctlApprove3, cocoa.Action{}) })
	r.idle()
	r.main(func() {
		if !f.states[int(ctlSave)].Disabled || f.states[int(ctlApprove3)].On {
			t.Error("Yolo was chosen during a turn with no input behind it")
		}
	})
	r.use(f, ctlApprove2)
	r.main(func() {
		if !f.states[int(ctlApprove2)].On {
			t.Error("the user can't use the window during a turn")
		}
	})
}

func TestMacSettingsUnderGuards(t *testing.T) {
	r, f := newSettingsRig(t)
	ov := r.h.Overlay()
	hidden := func() error {
		r.main(func() {
			if f.visible || f.key {
				t.Error("the window stayed")
			}
			if f.ev.Allow(cocoa.Input{At: r.m.uptime()}) {
				t.Error("the window takes input")
			}
		})
		return nil
	}
	if err := ov.HideForCapture(context.Background(), hidden); err != nil {
		t.Fatal(err)
	}
	r.until("the window back with the keyboard", func() bool { return f.visible && f.key })
	// The app fazai clicked in has the keyboard now, and keeps it.
	if err := ov.PassThrough(context.Background(), hidden); err != nil {
		t.Fatal(err)
	}
	r.until("the window back", func() bool { return f.visible })
	r.main(func() {
		if f.key {
			t.Error("the window took the keyboard from the app fazai works in")
		}
	})
	if err := ov.HideForCapture(context.Background(), hidden); err != nil {
		t.Fatal(err)
	}
	r.until("the window back", func() bool { return f.visible })
	r.main(func() {
		if f.key {
			t.Error("a capture gave the window the keyboard")
		}
		if !f.ev.Allow(cocoa.Input{At: r.m.uptime() + 1}) || f.ev.Allow(cocoa.Input{At: r.m.uptime() + 1, Own: true}) ||
			f.ev.Allow(cocoa.Input{At: r.m.uptime() + 1, Secondary: true}) {
			t.Error("the filter lets the wrong input in")
		}
	})
	r.h.Show("window")
	r.until("the window brought forward", func() bool { return f.key })
	r.main(func() { f.keeps = true })
	if err := ov.PassThrough(context.Background(), func() error { t.Error("clicked"); return nil }); !errors.Is(err, errKeepsKeys) {
		t.Errorf("a window that keeps the keyboard: %v", err)
	}
	r.main(func() { f.keeps = false })
}

func TestMacSetupFollowsHealth(t *testing.T) {
	r, f := newSettingsRig(t)
	line := func(c setup.CheckID) string { return f.states[int(ctlSetupCheck0)+int(c)].Text }
	r.ctl.events <- core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: "Hex isn't running", A11y: "No access"}}
	r.until("the new report", func() bool { return strings.Contains(line(setup.CheckHex), "Hex isn't running") })
	r.main(func() {
		if got := line(setup.CheckA11y); got != "Accessibility (optional): Not working. No access" {
			t.Errorf("accessibility: %q", got)
		}
		if got := line(setup.CheckInput); got != "Virtual input: Working" {
			t.Errorf("input: %q", got)
		}
		if got := f.states[int(ctlSetupSummary)].Text; got != "1 problem to fix" {
			t.Errorf("summary: %q", got)
		}
	})
	r.use(f, ctlSetupRecheck)
	if got := r.ctl.calls(); !slices.Equal(got, []string{"recheck"}) {
		t.Errorf("Check again did %v", got)
	}
	// "Open fazai" in the menu bar brings the same window.
	r.main(func() { f.ev.Close() })
	r.until("closed", func() bool { return !f.visible })
	r.openMenu()
	r.main(func() { r.m.status.choose(tray.Open, false) })
	r.until("opened from the menu", func() bool { return f.visible })
}

func TestPlainLabel(t *testing.T) {
	for in, want := range map[string]string{
		"&Save": "Save", "D&ismiss": "Dismiss", "Privacy & Security": "Privacy & Security", "": "", "&": "&",
	} {
		if got := plainLabel(in); got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
	}
}

func TestMacControlsAreUnique(t *testing.T) {
	p := newTestPermission()
	perms := []Permission{p.as("One"), p.as("Two")}
	seen := map[ctlID]bool{}
	for _, s := range macControls(perms) {
		if seen[s.id] {
			t.Errorf("control %d twice", s.id)
		}
		seen[s.id] = true
	}
	for _, s := range settingsControls() {
		if !seen[s.id] {
			t.Errorf("control %d is missing", s.id)
		}
	}
	for id := range setupStates(setup.NewModel(core.Status{}).View(), perms, make([]permState, 2)) {
		if !seen[id] {
			t.Errorf("state for control %d, which isn't there", id)
		}
	}
	if _, ok := setupStates(setup.NewModel(core.Status{}).View(), nil, nil)[ctlPermissionHint]; ok {
		t.Error("a hint about no permissions")
	}
	if _, ok := permissionOf(permissionLine(1), 2); ok {
		t.Error("a permission's text is a button")
	}
	if i, ok := permissionOf(permissionButton(1), 2); !ok || i != 1 {
		t.Error("a permission's button is not found")
	}
	if _, ok := permissionOf(ctlSetupCheck0, 2); ok {
		t.Error("a check is a permission's button")
	}
}
