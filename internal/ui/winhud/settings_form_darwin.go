package winhud

import (
	"strings"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/setup"
)

// Permission is one the user has to grant fazai in macOS, as the settings window shows it.
type Permission struct {
	Title string // as System Settings names it, such as "Screen & System Audio Recording"
	Why   string // one sentence: what fazai does with it
	// Granted reports whether fazai has it, without asking for it. It runs off the main thread,
	// one call at a time.
	Granted func() bool
	// Request has macOS ask the user. Only the user's own click on this permission's button runs
	// it, off the main thread and never twice at once. It may return before the user answered.
	Request func() error
}

// The controls only the macOS window has. They are past the settings' ids, so in the scrolled
// part.
const (
	ctlSetupHeading ctlID = iota + 1000
	ctlSetupIntro
	ctlSetupSummary
	ctlSetupRecheck
	ctlPermissionHint

	ctlSetupCheck0 ctlID = 1100 // one per check
	ctlPermission0 ctlID = 1200 // two per permission: its line, then its button

	maxPermissions = 50
)

func permissionLine(i int) ctlID   { return ctlPermission0 + ctlID(2*i) }
func permissionButton(i int) ctlID { return permissionLine(i) + 1 }

// permissionOf is the permission whose button id is.
func permissionOf(id ctlID, n int) (int, bool) {
	i := int(id - ctlPermission0)
	return i / 2, i >= 0 && i%2 == 1 && i/2 < n
}

// macControls is the settings window with the setup in front of the settings: on macOS nothing
// works before the permissions are given.
func macControls(perms []Permission) []ctlSpec {
	text := copybook.Text
	settings := settingsControls()
	at := 0
	for at < len(settings) && settings[at].id.header() {
		at++
	}
	out := append([]ctlSpec(nil), settings[:at]...)
	add := func(id ctlID, k ctlKind, s string) { out = append(out, ctlSpec{id, k, s}) }
	add(ctlSetupHeading, kindHeading, text(copybook.SetupHeadline))
	add(ctlSetupIntro, kindText, text(copybook.SetupIntro))
	for i := range perms {
		add(permissionLine(i), kindText, "")
		add(permissionButton(i), kindButton, text(copybook.SetupPermissionAsk))
	}
	if len(perms) > 0 {
		add(ctlPermissionHint, kindText, text(copybook.SetupPermissionHint))
	}
	for i := range len(setup.View{}.Rows) {
		add(ctlSetupCheck0+ctlID(i), kindText, "")
	}
	add(ctlSetupSummary, kindText, "")
	add(ctlSetupRecheck, kindButton, text(copybook.SetupRecheck))
	return append(out, settings[at:]...)
}

// plainLabel is a label without its Alt mnemonic, which macOS does not have. A mnemonic's "&" is
// right before its letter; one between spaces is text.
func plainLabel(s string) string {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '&' && s[i+1] != ' ' {
			return s[:i] + s[i+1:]
		}
	}
	return s
}

// permState is what the window knows of one permission.
type permState struct {
	known, granted bool
	asking         bool
	failed         string // why the last request could not be made
}

// setupStates is what the setup part shows.
func setupStates(v setup.View, perms []Permission, ps []permState) map[ctlID]ctlState {
	text := copybook.Text
	m := map[ctlID]ctlState{}
	missing := false
	for i, p := range perms {
		s := ps[i]
		state, detail := text(copybook.SetupPermissionUnchecked), p.Why
		switch {
		case s.known && s.granted:
			state = text(copybook.SetupPermissionAllowed)
		case s.known:
			state, missing = text(copybook.SetupPermissionMissing), true
		}
		if s.failed != "" && !s.granted {
			detail = strings.TrimSpace(detail + " " + copybook.SetupPermissionFailed(s.failed))
		}
		m[permissionLine(i)] = ctlState{text: copybook.SetupLine(p.Title, state, detail), setText: true}
		m[permissionButton(i)] = ctlState{hidden: !s.known || s.granted, disabled: s.asking}
	}
	if len(perms) > 0 {
		m[ctlPermissionHint] = ctlState{hidden: !missing}
	}
	for i, r := range v.Rows {
		title := text(r.Title)
		if r.ID == setup.CheckA11y {
			title = text(copybook.SetupCheckMacA11y)
		}
		if r.Optional {
			title += " (" + strings.ToLower(text(copybook.SetupOptional)) + ")"
		}
		state := text(copybook.SetupMarkFailed)
		switch {
		case r.Pending:
			state = text(copybook.SetupMarkUnchecked)
		case r.OK:
			state = text(copybook.SetupMarkOK)
		}
		m[ctlSetupCheck0+ctlID(i)] = ctlState{text: copybook.SetupLine(title, state, r.Detail), setText: true}
	}
	summary := copybook.SetupProblems(v.Problems)
	switch {
	case v.Healthy:
		summary = text(copybook.SetupHealthy)
	case v.Checking:
		summary = text(copybook.SetupChecking)
	}
	m[ctlSetupSummary] = ctlState{text: summary, setText: true}
	return m
}
