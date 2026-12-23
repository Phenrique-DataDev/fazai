package ax

import "strings"

// Attribute, action and role names fazai decides on (AXAttributeConstants.h, AXRoleConstants.h).
const (
	attrChildren        = "AXChildren"
	attrVisibleRows     = "AXVisibleRows"
	attrVisibleChildren = "AXVisibleChildren"
	attrValue           = "AXValue"
	attrFocused         = "AXFocused"
	attrSelected        = "AXSelected"
	attrDisclosing      = "AXDisclosing"
	attrExpanded        = "AXExpanded"
	attrMinimized       = "AXMinimized"
	attrMain            = "AXMain"
	attrFrontmost       = "AXFrontmost"
	attrHidden          = "AXHidden"

	actionRaise = "AXRaise"

	roleSecure = "AXSecureTextField" // a subrole; some toolkits report it as the role

	roleStaticText  = "AXStaticText"
	roleRow         = "AXRow"
	roleMenu        = "AXMenu"
	roleMenuBarItem = "AXMenuBarItem"
	roleScrollArea  = "AXScrollArea"
)

// roleNames names AX roles with the AT-SPI vocabulary the model already sees on Linux, so the
// elements output reads the same on every system.
var roleNames = map[string]string{
	"AXApplication":        "application",
	"AXBrowser":            "table",
	"AXButton":             "push button",
	"AXCell":               "table cell",
	"AXCheckBox":           "check box",
	"AXColorWell":          "push button",
	"AXColumn":             "table column",
	"AXComboBox":           "combo box",
	"AXDateField":          "entry",
	"AXDisclosureTriangle": "toggle button",
	"AXDrawer":             "panel",
	"AXGrid":               "table",
	"AXGroup":              "grouping",
	"AXHeading":            "heading",
	"AXHelpTag":            "tool tip",
	"AXImage":              "image",
	"AXIncrementor":        "spin button",
	"AXLevelIndicator":     "level bar",
	"AXLink":               "link",
	"AXList":               "list",
	"AXMenu":               "menu",
	"AXMenuBar":            "menu bar",
	"AXMenuBarItem":        "menu item",
	"AXMenuButton":         "push button menu",
	"AXMenuItem":           "menu item",
	"AXOutline":            "tree",
	"AXPopUpButton":        "combo box",
	"AXPopover":            "panel",
	"AXProgressIndicator":  "progress bar",
	"AXRadioButton":        "radio button",
	"AXRadioGroup":         "grouping",
	"AXRow":                "table row",
	"AXSecureTextField":    "password text",
	"AXScrollArea":         "scroll pane",
	"AXScrollBar":          "scroll bar",
	"AXSheet":              "dialog",
	"AXSlider":             "slider",
	"AXSplitGroup":         "split pane",
	"AXSplitter":           "separator",
	"AXStaticText":         "label",
	"AXTabGroup":           "page tab list",
	"AXTable":              "table",
	"AXTextArea":           "entry",
	"AXTextField":          "entry",
	"AXTimeField":          "entry",
	"AXToolbar":            "tool bar",
	"AXWebArea":            "document",
	"AXWindow":             "frame",
}

// subroleNames win over the role.
var subroleNames = map[string]string{
	"AXDialog":            "dialog",
	"AXSystemDialog":      "dialog",
	"AXOutlineRow":        "tree item",
	"AXSecureTextField":   "password text",
	"AXSwitch":            "switch",
	"AXTabButton":         "page tab",
	"AXToggle":            "toggle button",
	"AXApplicationDialog": "dialog",
}

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

var (
	// interactiveRoles are always shown; contentRoles only when they carry text.
	interactiveRoles = set("AXButton", "AXCheckBox", "AXColorWell", "AXComboBox", "AXDateField",
		"AXDisclosureTriangle", "AXIncrementor", "AXLink", "AXMenuBarItem", "AXMenuButton", "AXMenuItem",
		"AXPopUpButton", "AXRadioButton", "AXSecureTextField", "AXSlider", "AXTextArea", "AXTextField", "AXTimeField")
	contentRoles = set("AXHeading", "AXHelpTag", "AXImage", "AXLevelIndicator", "AXProgressIndicator",
		"AXStaticText", "AXWebArea")
	// textRoles hold text a user types into.
	textRoles = set("AXComboBox", "AXSecureTextField", "AXTextArea", "AXTextField")
	// valueRoles have a value worth reading. Others are never asked for one.
	valueRoles = set("AXCheckBox", "AXComboBox", "AXDateField", "AXDisclosureTriangle", "AXIncrementor",
		"AXLevelIndicator", "AXPopUpButton", "AXProgressIndicator", "AXRadioButton", "AXSlider",
		"AXStaticText", "AXTextArea", "AXTextField", "AXTimeField")
	// inertRoles offer nothing worth another call to the application: layout, and plain text,
	// where WebKit repeats the actions of whatever contains it.
	inertRoles = set("AXApplication", "AXMenuBar", "AXScrollArea", "AXSheet", "AXSplitGroup",
		"AXStaticText", "AXToolbar", "AXUnknown", "AXWebArea", "AXWindow")
	focusRoles  = set("AXComboBox", "AXList", "AXOutline", "AXSecureTextField", "AXTable", "AXTextArea", "AXTextField", "AXWebArea")
	selectRoles = set("AXCell", "AXRow")
	expandRoles = set("AXButton", "AXComboBox", "AXDisclosureTriangle", "AXGroup", "AXPopUpButton")
)

// checkable reports whether the value is an on/off state and not text to show.
func checkable(role, subrole string) bool {
	switch role {
	case "AXCheckBox", "AXRadioButton", "AXDisclosureTriangle":
		return true
	}
	return subrole == "AXSwitch" || subrole == "AXToggle"
}

func (n *info) roleName() string {
	if r, ok := subroleNames[n.subrole]; ok {
		return r
	}
	if r, ok := roleNames[n.role]; ok {
		return r
	}
	if l := strings.ToLower(clean(n.roleDesc, 40)); l != "" {
		return l
	}
	return "unknown"
}

// childAttrs are the attributes to list children with, best first. A long table or list hands out
// only what is scrolled into view, so its first hundred rows don't hide the ones on screen.
func childAttrs(role string) []string {
	switch role {
	case "AXTable", "AXOutline":
		return []string{attrVisibleRows, attrChildren}
	case "AXList":
		return []string{attrVisibleChildren, attrChildren}
	}
	return []string{attrChildren}
}
