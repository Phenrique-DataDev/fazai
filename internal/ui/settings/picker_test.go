//go:build linux

package settings

import (
	"fmt"
	"strings"
	"testing"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// TestPickerSetupStatus keeps the saved agent's setup check apart from the draft agent's
// catalog availability, and shows the backend's health reason literally whether it is a
// diagnosis or an in-progress notice.
func TestPickerSetupStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		view CatalogView
		want string
	}{
		{"unsaved draft agent", CatalogView{Saved: false}, copybook.Text(copybook.SettingsSetupSavedOnly)},
		{"unchecked saved agent", CatalogView{Saved: true}, copybook.Text(copybook.SettingsSetupUnchecked)},
		{"passed saved agent", CatalogView{Saved: true, HealthChecked: true}, copybook.Text(copybook.SettingsSetupPassed)},
		{
			"failed saved agent",
			CatalogView{Saved: true, HealthChecked: true, Health: "Claude Code isn't logged in"},
			"Claude Code isn't logged in",
		},
		{
			// Part A publishes a literal in-progress reason under Health.Claude as soon as
			// the agent changes; it must not be reworded into a failed check.
			"checking saved agent",
			CatalogView{Saved: true, HealthChecked: true, Health: "Checking Claude Code…"},
			"Checking Claude Code…",
		},
	} {
		if got := pickerSetupStatus(tc.view); got != tc.want {
			t.Errorf("%s: pickerSetupStatus() = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := pickerSetupStatus(CatalogView{Saved: true, HealthChecked: true}); strings.Contains(strings.ToLower(got), "logged in") {
		t.Errorf("an empty health reason was turned into a login claim: %q", got)
	}
}

func TestPickerCatalogStatus(t *testing.T) {
	errView := CatalogView{Loaded: true, Err: "opencode isn't installed"}
	for _, tc := range []struct {
		name string
		view CatalogView
		want string
	}{
		{"loading", CatalogView{Loading: true}, copybook.Text(copybook.SettingsModelsLoading)},
		{"failure", errView, copybook.SettingsModelsFailed("opencode isn't installed")},
		{"unchecked", CatalogView{}, copybook.Text(copybook.SettingsModelsUnchecked)},
		{"empty", CatalogView{Loaded: true}, copybook.Text(copybook.SettingsModelsNone)},
		{"one", CatalogView{Loaded: true, Models: pickerModels(1)}, copybook.SettingsModelsCount(1)},
		{"many", CatalogView{Loaded: true, Models: pickerModels(3)}, copybook.SettingsModelsCount(3)},
	} {
		if got := pickerCatalogStatus(tc.view); got != tc.want {
			t.Errorf("%s: pickerCatalogStatus() = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := pickerCatalogStatus(errView); got != "Model list: opencode isn't installed" {
		t.Errorf("catalog failure = %q, want the backend text verbatim after the prefix", got)
	}
}

func TestPickerSliceBoundsHugeLists(t *testing.T) {
	for _, tc := range []struct {
		total, page int
		want        pickerPageSlice
	}{
		{0, 0, pickerPageSlice{page: 0, pages: 1, start: 0, end: 0}},
		{1, 0, pickerPageSlice{page: 0, pages: 1, start: 0, end: 1}},
		{pickerPageSize, 0, pickerPageSlice{page: 0, pages: 1, start: 0, end: pickerPageSize}},
		{pickerPageSize + 1, 0, pickerPageSlice{page: 0, pages: 2, start: 0, end: pickerPageSize}},
		{pickerPageSize + 1, 1, pickerPageSlice{page: 1, pages: 2, start: pickerPageSize, end: pickerPageSize + 1}},
		{10_000, 1_000_000, pickerPageSlice{page: 1249, pages: 1250, start: 9992, end: 10_000}},
		{10_000, -3, pickerPageSlice{page: 0, pages: 1250, start: 0, end: pickerPageSize}},
	} {
		if got := pickerSlice(tc.total, tc.page); got != tc.want {
			t.Errorf("pickerSlice(%d, %d) = %+v, want %+v", tc.total, tc.page, got, tc.want)
		}
	}
}

func TestPickerSelectionPageByID(t *testing.T) {
	models := pickerModels(3*pickerPageSize + 1)
	if got, want := pickerSelectionPage(models, "vision-00"), 0; got != want {
		t.Errorf("first selection page = %d, want %d", got, want)
	}
	last := models[len(models)-1].ID
	if got, want := pickerSelectionPage(models, last), 3; got != want {
		t.Errorf("last selection page = %d, want %d", got, want)
	}
	if got := pickerSelectionPage(models, "missing"); got != -1 {
		t.Errorf("missing selection page = %d, want -1", got)
	}
	if got := pickerSelectionPage(models, ""); got != -1 {
		t.Errorf("CLI default selection page = %d, want no model page (-1)", got)
	}
}

// TestPickerKeymapConformance pins every key the picker handles itself, in both the main
// and keypad spellings, and proves modified keys stay with their usual GTK meaning. Enter
// and Space are deliberately absent: focused buttons keep GTK's native activation.
func TestPickerKeymapConformance(t *testing.T) {
	for _, tc := range []struct {
		keyval uint
		want   pickerKey
	}{
		{gdk.KEY_Up, pickerKeyUp},
		{gdk.KEY_KP_Up, pickerKeyUp},
		{gdk.KEY_Down, pickerKeyDown},
		{gdk.KEY_KP_Down, pickerKeyDown},
		{gdk.KEY_Home, pickerKeyHome},
		{gdk.KEY_KP_Home, pickerKeyHome},
		{gdk.KEY_End, pickerKeyEnd},
		{gdk.KEY_KP_End, pickerKeyEnd},
		{gdk.KEY_Page_Up, pickerKeyPageUp},
		{gdk.KEY_KP_Page_Up, pickerKeyPageUp},
		{gdk.KEY_Page_Down, pickerKeyPageDown},
		{gdk.KEY_KP_Page_Down, pickerKeyPageDown},
	} {
		if got := pickerKeyOf(tc.keyval, 0); got != tc.want {
			t.Errorf("pickerKeyOf(%s) = %v, want %v", gdk.KeyvalName(tc.keyval), got, tc.want)
		}
		if got := pickerKeyOf(tc.keyval, gdk.ShiftMask); got != pickerKeyUnknown {
			t.Errorf("Shift+%s mapped to %v, want unchanged GTK behavior", gdk.KeyvalName(tc.keyval), got)
		}
	}
	for _, keyval := range []uint{gdk.KEY_Return, gdk.KEY_KP_Enter, gdk.KEY_space, gdk.KEY_a, gdk.KEY_Escape} {
		if got := pickerKeyOf(keyval, 0); got != pickerKeyUnknown {
			t.Errorf("%s mapped to %v, want no picker override", gdk.KeyvalName(keyval), got)
		}
	}
}

func TestPickerSelectionNote(t *testing.T) {
	models := pickerModels(3)
	for _, tc := range []struct {
		name string
		view CatalogView
		want string
	}{
		{"CLI default", CatalogView{Loaded: true, Models: models, Matches: models, DefaultSelected: true}, ""},
		{"listed selection", CatalogView{Loaded: true, Models: models, Matches: models, Selected: "vision-01"}, ""},
		{
			"unavailable selection",
			CatalogView{Loaded: true, Models: models, Matches: models, Selected: "missing", SelectedUnavailable: true},
			copybook.SettingsModelUnavailable("missing"),
		},
		{
			"selection hidden by search",
			CatalogView{Loaded: true, Models: models, Matches: models[:1], Selected: "vision-01"},
			copybook.Text(copybook.SettingsModelHiddenBySearch),
		},
		{"still loading", CatalogView{Loading: true, Selected: "missing"}, ""},
		{"failed catalog", CatalogView{Loaded: true, Err: "missing CLI", Selected: "missing"}, ""},
	} {
		listed := pickerSelectionPage(tc.view.Matches, tc.view.Selected) >= 0
		if got, shown := pickerSelectionNote(tc.view, listed); got != tc.want || shown != (tc.want != "") {
			t.Errorf("%s: pickerSelectionNote() = %q, %v; want %q, %v", tc.name, got, shown, tc.want, tc.want != "")
		}
	}
}

func TestPickerCopy(t *testing.T) {
	keys := []copybook.Key{
		copybook.SettingsGroupAgent, copybook.SettingsAgent, copybook.SettingsAgentHint,
		copybook.SettingsSetupPassed, copybook.SettingsSetupUnchecked,
		copybook.SettingsSetupSavedOnly, copybook.SettingsModelsUnchecked, copybook.SettingsModelsLoading,
		copybook.SettingsModelsNone, copybook.SettingsModelsNoMatches, copybook.SettingsModelHiddenBySearch,
		copybook.SettingsModelDefault, copybook.SettingsModelDefaultHint, copybook.SettingsModelAgentDefault,
		copybook.SettingsModelSearch, copybook.SettingsModelSearchHint, copybook.SettingsModelsPrevious,
		copybook.SettingsModelsNext, copybook.SettingsModelsPreviousHint, copybook.SettingsModelsNextHint,
		copybook.SettingsModelsRetry, copybook.SettingsModelsRetryHint,
	}
	for _, k := range keys {
		s := copybook.Text(k)
		if s == "" || strings.Contains(s, "!") || strings.Contains(s, "...") || strings.Contains(s, "CLI") {
			t.Errorf("copy %q breaks the rules (empty, exclamation, three dots or CLI jargon)", s)
		}
	}
	if got := copybook.SettingsModelsCount(1); got != "1 vision model returned" {
		t.Errorf("one model count = %q", got)
	}
	if got := copybook.SettingsModelsCount(42); got != "42 vision models returned" {
		t.Errorf("many model count = %q", got)
	}
	if got := copybook.SettingsModelsPage(2, 5); got != "Page 2 of 5" {
		t.Errorf("page label = %q", got)
	}
	if got := copybook.SettingsModelUnavailable("openai/gpt-x"); got != "The selected model isn't in the returned vision models: openai/gpt-x. It stays selected until you choose another." {
		t.Errorf("unavailable copy = %q", got)
	}
	if got := copybook.SettingsModelLabel("GPT-6 Astra", "openai/gpt-6-astra"); got != "GPT-6 Astra, openai/gpt-6-astra" {
		t.Errorf("model accessible label = %q", got)
	}
	if got := copybook.SettingsModelLabel(copybook.Text(copybook.SettingsModelDefault), ""); got != copybook.Text(copybook.SettingsModelDefault) {
		t.Errorf("CLI default accessible label = %q", got)
	}
	if got := copybook.SettingsModelDefaultMeta("openai/gpt-6-astra"); got != copybook.Text(copybook.SettingsModelAgentDefault)+" · openai/gpt-6-astra" {
		t.Errorf("default model meta = %q", got)
	}
}

// pickerModels makes distinct vision models for the picker tests. IDs sort in creation order.
func pickerModels(n int) []core.ModelInfo {
	models := make([]core.ModelInfo, n)
	for i := range models {
		models[i] = core.ModelInfo{
			ID:      fmt.Sprintf("vision-%02d", i),
			Name:    fmt.Sprintf("Vision %02d", i),
			Default: i == 0,
		}
	}
	return models
}
