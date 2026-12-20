package uia

// UI Automation control type IDs (UIA_*ControlTypeId).
const (
	ctButton       = 50000
	ctCalendar     = 50001
	ctCheckBox     = 50002
	ctComboBox     = 50003
	ctEdit         = 50004
	ctHyperlink    = 50005
	ctImage        = 50006
	ctListItem     = 50007
	ctList         = 50008
	ctMenu         = 50009
	ctMenuBar      = 50010
	ctMenuItem     = 50011
	ctProgressBar  = 50012
	ctRadioButton  = 50013
	ctScrollBar    = 50014
	ctSlider       = 50015
	ctSpinner      = 50016
	ctStatusBar    = 50017
	ctTab          = 50018
	ctTabItem      = 50019
	ctText         = 50020
	ctToolBar      = 50021
	ctToolTip      = 50022
	ctTree         = 50023
	ctTreeItem     = 50024
	ctCustom       = 50025
	ctGroup        = 50026
	ctThumb        = 50027
	ctDataGrid     = 50028
	ctDataItem     = 50029
	ctDocument     = 50030
	ctSplitButton  = 50031
	ctWindow       = 50032
	ctPane         = 50033
	ctHeader       = 50034
	ctHeaderItem   = 50035
	ctTable        = 50036
	ctTitleBar     = 50037
	ctSeparator    = 50038
	ctSemanticZoom = 50039
	ctAppBar       = 50040
)

// roles names control types with the AT-SPI role vocabulary the model already sees on Linux, so
// the elements output reads the same on both systems.
var roles = map[int32]string{
	ctButton:       "push button",
	ctCalendar:     "calendar",
	ctCheckBox:     "check box",
	ctComboBox:     "combo box",
	ctEdit:         "entry",
	ctHyperlink:    "link",
	ctImage:        "image",
	ctListItem:     "list item",
	ctList:         "list",
	ctMenu:         "menu",
	ctMenuBar:      "menu bar",
	ctMenuItem:     "menu item",
	ctProgressBar:  "progress bar",
	ctRadioButton:  "radio button",
	ctScrollBar:    "scroll bar",
	ctSlider:       "slider",
	ctSpinner:      "spin button",
	ctStatusBar:    "status bar",
	ctTab:          "page tab list",
	ctTabItem:      "page tab",
	ctText:         "label",
	ctToolBar:      "tool bar",
	ctToolTip:      "tool tip",
	ctTree:         "tree",
	ctTreeItem:     "tree item",
	ctGroup:        "grouping",
	ctThumb:        "thumb",
	ctDataGrid:     "table",
	ctDataItem:     "table row",
	ctDocument:     "document",
	ctSplitButton:  "push button menu",
	ctWindow:       "frame",
	ctPane:         "panel",
	ctHeader:       "header",
	ctHeaderItem:   "column header",
	ctTable:        "table",
	ctTitleBar:     "title bar",
	ctSeparator:    "separator",
	ctSemanticZoom: "semantic zoom",
	ctAppBar:       "tool bar",
}

func setOf(ids ...int32) map[int32]bool {
	m := make(map[int32]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// interactiveControls are always shown; contentControls only when they carry text.
var (
	interactiveControls = setOf(ctButton, ctCheckBox, ctComboBox, ctEdit, ctHyperlink, ctMenuItem,
		ctRadioButton, ctSlider, ctSpinner, ctTabItem, ctTreeItem, ctSplitButton, ctListItem, ctDataItem)
	contentControls = setOf(ctText, ctImage, ctStatusBar, ctProgressBar, ctToolTip, ctTitleBar,
		ctHeaderItem, ctDocument, ctCalendar)
	// textControls hold text a user types into: their Value is shown as "editable" (and
	// "read-only" when locked) the way AT-SPI marks entries.
	textControls = setOf(ctEdit, ctDocument, ctComboBox, ctSpinner)
)
