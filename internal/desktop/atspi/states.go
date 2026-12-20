//go:build !windows

package atspi

// AtspiStateType numbers from atspi-constants.h; the bus sends them as bit positions in two
// uint32 words.
const (
	stActive         = 1
	stBusy           = 3
	stChecked        = 4
	stCollapsed      = 5
	stDefunct        = 6
	stEditable       = 7
	stEnabled        = 8
	stExpanded       = 10
	stFocusable      = 11
	stFocused        = 12
	stModal          = 16
	stMultiLine      = 17
	stPressed        = 20
	stSelectable     = 22
	stSelected       = 23
	stSensitive      = 24
	stShowing        = 25
	stStale          = 27
	stIndeterminate  = 32
	stRequired       = 33
	stReadOnly       = 43
	stVisible        = 30
	stManagesDescend = 31
)

type states uint64

func (s states) has(bit uint) bool { return s&(1<<bit) != 0 }

// stateLabels is the fixed order and spelling of A11yNode.States.
var stateLabels = []struct {
	bit   uint
	label string
}{
	{stFocused, "focused"},
	{stFocusable, "focusable"}, // click_element's explicit focus checks for it
	{stActive, "active"},
	{stChecked, "checked"},
	{stIndeterminate, "indeterminate"},
	{stPressed, "pressed"},
	{stSelectable, "selectable"},
	{stSelected, "selected"},
	{stExpanded, "expanded"},
	{stCollapsed, "collapsed"},
	{stEditable, "editable"},
	{stReadOnly, "read-only"},
	{stRequired, "required"},
	{stModal, "modal"},
	{stBusy, "busy"},
}

// labels converts the bit set to the contract's state names. "disabled" is reported when the node
// is neither enabled nor sensitive (toolkits set one or both for a live widget).
func (s states) labels() []string {
	var out []string
	for _, l := range stateLabels {
		if s.has(l.bit) {
			out = append(out, l.label)
		}
	}
	if s.disabled() {
		out = append(out, "disabled")
	}
	return out
}

// disabled is the one definition behind the "disabled" label and the refusal to act: a live widget
// has enabled, sensitive or both.
func (s states) disabled() bool { return !s.has(stEnabled) && !s.has(stSensitive) }

// onScreen reports whether the node is rendered: showing, not dead.
func (s states) onScreen() bool {
	return s.has(stShowing) && !s.has(stDefunct) && !s.has(stStale)
}
