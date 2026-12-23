package winhud

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/cocoa"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/settings"
	"github.com/nathabonfim59/fazai/internal/ui/setup"
)

// formOps is a cocoa.Form.
type formOps interface {
	Add(cocoa.Control) error
	Set(id int, s cocoa.ControlState) error
	SetRows(id int, rows []string, selected int) error
	Place(id int, r cocoa.Rect) error
	SetBody(top, content float64) error
	Size() (w, h float64)
	TextWidth(id int) float64
	TextHeight(id int, w float64) float64
	Metrics() (line, row float64)
	Focus(id int)
	Show(key, center bool) (visible bool, number int, err error)
	Hide() (visible, key bool, err error)
	Key() bool
	Close()
}

// formScale lays the window out in points; the window server does the rest.
var formScale = scale{dpi: baseDPI}

// macSettings is the settings and setup window, on the main thread. The rules are
// settings.Model's and setup.Model's, the controls and layout those of the Windows window.
//
// Nothing fazai does can use it: input fazai injected is dropped before a control sees it, a
// guard hides the window, and an action is checked again when it arrives, since tracking a click
// reads events past the first check. An action no click or key is behind, which is how assistive
// technology works a control and how a program could, counts only between turns, when the agent
// can't act, and never asks for a permission.
type macSettings struct {
	h     *HUD
	ctl   core.Controller
	model *settings.Model
	setup *setup.Model
	perms []Permission
	state []permState

	f    formOps
	ref  *surfaceRef
	win  *macWindow
	up   bool // the user wants it on screen; a guard may hide it meanwhile
	been bool // shown before, so it stays where the user left it

	specs    []ctlSpec
	states   map[ctlID]ctlState
	list     modelList
	filled   bool // the list has rows
	syncing  bool
	checking bool // the permissions are being read
	again    bool // and have to be read once more
}

func newMacSettings(h *HUD, ctl core.Controller, st core.Status) *macSettings {
	perms := h.opts.Permissions
	for i, p := range perms {
		if i >= maxPermissions || p.Granted == nil || p.Request == nil {
			slog.Warn("winhud: a permission can't be shown", "title", p.Title)
			perms = perms[:i]
			break
		}
	}
	m := &macSettings{h: h, ctl: ctl, setup: setup.NewModel(st), perms: perms, state: make([]permState, len(perms))}
	// The HUD's edge and the overlay follow a save at once, as on Linux.
	m.model = settings.NewModel(ctl, func(s core.Settings) {
		h.loop.applySettings(s)
		h.loop.dirty = true
		m.setup.SetAgent(s.Agent)
	})
	return m
}

// open shows the window, or brings it forward.
func (m *macSettings) open() {
	m.model.Open()
	if err := m.make(); err != nil {
		slog.Warn("winhud: open the settings window", "err", err)
		return
	}
	m.refresh()
	m.readPermissions()
	m.up = true
	if err := m.win.bringUp(m.ref); err != nil {
		slog.Warn("winhud: show the settings window", "err", err)
	}
}

// make builds the window, hidden and under the guards, the first time.
func (m *macSettings) make() (err error) {
	if m.f != nil {
		return nil
	}
	f, err := m.h.host.newForm(copybook.Text(copybook.SettingsWindowTitle), setWidth, setHeight, setMinWidth, setMinHeight, cocoa.FormEvents{
		Allow: func(in cocoa.Input) bool { return m.up && !in.Secondary && m.h.fromUser(in.At, in.Own) },
		Click: m.click, Edit: m.edit, Pick: m.pick, Key: m.keyed,
		Resized: m.relayout,
		Close:   func() { m.h.later("close the settings window", m.close) },
		Keyed:   m.readPermissions,
	})
	if err != nil {
		return fmt.Errorf("winhud: %w", err)
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	m.specs = macControls(m.perms)
	group := map[ctlID]int{}
	for i, g := range choiceGroups() {
		for j := range g.options {
			group[g.first+ctlID(j)] = i
		}
	}
	before := ""
	for _, s := range m.specs {
		c := cocoa.Control{
			ID: int(s.id), Kind: macKinds[s.kind], Text: plainLabel(s.text), Body: !s.id.header(),
			Muted: mutedText(s.id), Group: group[s.id],
		}
		switch s.kind {
		case kindEdit, kindList:
			c.Name = before
		case kindText:
			if !c.Muted {
				before = c.Text
			}
		}
		if i, ok := permissionOf(s.id, len(m.perms)); ok {
			c.Name = copybook.SetupPermissionButton(m.perms[i].Title)
		}
		if err := f.Add(c); err != nil {
			return fmt.Errorf("winhud: control %d: %w", s.id, err)
		}
	}
	m.win = &macWindow{
		name: "settings window", shown: m.h.plat.shown, hide: f.Hide, isKey: f.Key,
		show: func(key bool) (bool, int, error) {
			visible, number, err := f.Show(key, !m.been)
			m.been = m.been || visible
			return visible, number, err
		},
	}
	if m.ref, err = m.h.ov.register(roleWindow, m.win); err != nil {
		return err
	}
	m.f = f
	return nil
}

var macKinds = map[ctlKind]cocoa.ControlKind{
	kindText: cocoa.ControlText, kindHeading: cocoa.ControlHeading, kindButton: cocoa.ControlButton,
	kindRadio: cocoa.ControlRadio, kindCheck: cocoa.ControlCheck, kindEdit: cocoa.ControlEdit,
	kindList: cocoa.ControlList, kindMessage: cocoa.ControlMessage,
}

// mutedText reports the texts that explain the control beside them.
func mutedText(id ctlID) bool {
	switch id {
	case ctlApplied, ctlAgentHint, ctlEffortHint, ctlApprovalsHint, ctlTakeoverHint, ctlLanguageHint, ctlFollowUpHint,
		ctlOverlayHint, ctlEdgeHint, ctlSetupIntro, ctlPermissionHint:
		return true
	}
	return false
}

// refresh sets every control from the models and lays the window out.
func (m *macSettings) refresh() {
	if m.f == nil || m.syncing {
		return
	}
	m.syncing = true
	defer func() { m.syncing = false }()
	view := m.model.View()
	m.states = settingsStates(view)
	for id, s := range setupStates(m.setup.View(), m.perms, m.state) {
		m.states[id] = s
	}
	m.refuseAgents()
	if m.h.opts.TakeoverRequired {
		m.states[ctlTakeover] = ctlState{disabled: true, checked: true}
		m.states[ctlTakeoverHint] = ctlState{setText: true, text: copybook.Text(copybook.SettingsTakeoverHint) + " " + copybook.Text(copybook.SettingsTakeoverRequired)}
	}
	var errs []error
	for id, s := range m.states {
		errs = append(errs, m.f.Set(int(id), cocoa.ControlState{
			Text: s.text, SetText: s.setText, Hidden: s.hidden, Disabled: s.disabled, On: s.checked,
		}))
	}
	next := modelsOf(view)
	var rows []string
	if !m.filled || !m.list.sameRows(next) {
		rows = next.rows
	}
	errs = append(errs, m.f.SetRows(int(ctlModels), rows, next.selected))
	m.list, m.filled = next, true
	errs = append(errs, m.place())
	if err := errors.Join(errs...); err != nil {
		slog.Warn("winhud: update the settings window", "err", err)
	}
}

// refuseAgents turns off the agents that can't run on this Mac and says why. One that is chosen
// already, from an edited settings file, stays marked so that the text makes sense.
func (m *macSettings) refuseAgents() {
	if m.h.opts.AgentProblem == nil {
		return
	}
	hint := copybook.Text(copybook.SettingsAgentHint)
	for i, o := range settings.AgentOptions() {
		problem := m.h.opts.AgentProblem(core.AgentKind(o.Value))
		if problem == "" {
			continue
		}
		s := m.states[ctlAgent0+ctlID(i)]
		s.disabled = true
		m.states[ctlAgent0+ctlID(i)] = s
		hint += " " + problem
	}
	m.states[ctlAgentHint] = ctlState{text: hint, setText: true}
}

// relayout follows the window's size.
func (m *macSettings) relayout() {
	if m.f == nil || m.syncing {
		return
	}
	if err := m.place(); err != nil {
		slog.Warn("winhud: lay out the settings window", "err", err)
	}
}

type formMeasure struct{ f formOps }

func (m formMeasure) height(id ctlID, width int) int {
	return int(m.f.TextHeight(int(id), float64(width)))
}
func (m formMeasure) width(id ctlID) int { return int(m.f.TextWidth(int(id))) + 1 }

func (m *macSettings) place() error {
	w, _ := m.f.Size()
	line, row := m.f.Metrics()
	l := layoutForm(m.specs, int(w), formScale, int(line), int(row), func(id ctlID) bool { return m.states[id].hidden }, formMeasure{m.f})
	errs := []error{m.f.SetBody(float64(l.top), float64(l.content))}
	for id, r := range l.rects {
		errs = append(errs, m.f.Place(int(id), cocoa.Rect{X: float64(r.x0), Y: float64(r.y0), W: float64(r.w()), H: float64(r.h())}))
	}
	return errors.Join(errs...)
}

// allowed reports whether an action may count: see macSettings.
func (m *macSettings) allowed(by cocoa.Action) bool {
	switch {
	case !m.up || by.Own:
		return false
	case by.Real:
		return m.h.fromUser(by.At, by.Own)
	}
	return m.h.ov.inputAllowed() && !m.ctl.Status().State.Busy()
}

// act runs an action in the next pass, unless a guard came in between. A control changes before
// it reports, so a refused one is put back.
func (m *macSettings) act(what string, by cocoa.Action, fn func()) {
	gen, ok := m.h.ov.inputGeneration(), m.allowed(by)
	m.h.later(what, func() {
		if ok && m.up && m.h.ov.inputAllowed() && m.h.ov.inputGeneration() == gen {
			fn()
		}
		m.refresh()
	})
}

func (m *macSettings) click(id int, on bool, by cocoa.Action) {
	m.act("use a setting", by, func() {
		c := ctlID(id)
		if i, ok := permissionOf(c, len(m.perms)); ok {
			if by.Real {
				m.request(i)
			}
			return
		}
		if c == ctlSetupRecheck {
			m.ctl.Recheck()
			m.readPermissions()
			return
		}
		if m.states[c].disabled {
			return // refused while the click was on its way
		}
		settingsClick(m.model, c, on)
	})
}

// edit is text changing in a field. It counts at once: an update of the window in between would
// put the old text back. Text alone does nothing before Save, so an input method's, which has no
// key of its own behind it, is taken during a turn too.
func (m *macSettings) edit(id int, text string, by cocoa.Action) {
	if m.up && !by.Own && m.h.ov.inputAllowed() && (!by.Real || m.h.fromUser(by.At, by.Own)) {
		settingsText(m.model, ctlID(id), text)
	}
	m.refresh()
}

func (m *macSettings) pick(_, row int, by cocoa.Action) {
	ids := m.list.ids
	m.act("pick a model", by, func() {
		if row >= 0 && row < len(ids) {
			m.model.SetModel(ids[row])
		}
	})
}

// keyed is Return, which saves from a field and moves from the search to the list, or Esc, which
// clears the search or closes the window.
func (m *macSettings) keyed(id int, escape bool, by cocoa.Action) {
	m.act("use a key", by, func() {
		search := ctlID(id) == ctlSearch
		switch {
		case escape && search && m.model.View().Catalog.Query != "":
			m.model.SetQuery("")
		case escape:
			m.close()
		case search:
			m.f.Focus(int(ctlModels))
		case m.model.View().Dirty:
			m.model.Save()
		}
	})
}

// request has macOS ask for a permission, on the user's click only.
func (m *macSettings) request(i int) {
	s := &m.state[i]
	if s.asking || !s.known || s.granted {
		return
	}
	s.asking, s.failed = true, ""
	ask := m.perms[i].Request
	go func() {
		err := ask()
		m.h.later("take a permission's answer", func() {
			s.asking = false
			if err != nil {
				s.failed = err.Error()
			}
			m.refresh()
			m.readPermissions()
		})
	}()
}

// readPermissions reads whether each permission is granted, off the main thread since macOS may
// take its time, and has the checks run again when one changed.
func (m *macSettings) readPermissions() {
	if len(m.perms) == 0 {
		return
	}
	if m.checking {
		m.again = true
		return
	}
	m.checking = true
	perms := m.perms
	go func() {
		granted := make([]bool, len(perms))
		for i, p := range perms {
			granted[i] = p.Granted()
		}
		m.h.later("show the permissions", func() {
			changed := false // or read for the first time: the checks may be older
			for i, g := range granted {
				s := &m.state[i]
				changed = changed || !s.known || s.granted != g
				s.known, s.granted = true, g
			}
			m.checking = false
			if changed {
				m.ctl.Recheck()
			}
			if m.again {
				m.again = false
				m.readPermissions()
			}
			m.refresh()
		})
	}()
}

// follow hands the models the events the window shows.
func (m *macSettings) follow(ev core.Event) {
	switch ev.Kind {
	case core.EvNotice, core.EvHealth, core.EvModels, core.EvSettings:
		if ev.Kind == core.EvSettings {
			m.setup.SetAgent(m.ctl.Settings().Agent)
		}
		m.setup.Apply(ev)
		m.model.Apply(ev)
		m.refresh()
	}
}

// close hides the window; its draft stays for the next open.
func (m *macSettings) close() {
	if !m.up {
		return
	}
	m.up = false
	if err := m.ref.setIntended(false); err != nil {
		slog.Warn("winhud: close the settings window", "err", err)
	}
}

// free ends it, before the overlay closes.
func (m *macSettings) free() {
	if m.f == nil {
		return
	}
	m.close()
	if err := m.ref.unregister(); err != nil {
		slog.Debug("winhud: unregister the settings window", "err", err)
	}
	m.f.Close()
	m.f = nil
}
