//go:build linux

package settings

import (
	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// pickerListMaxH caps the model list at six plain rows. With pickerPageSize rows per page
// the scroller moves inside the cap instead of pushing the rest of Settings down.
const pickerListMaxH = 6 * style.RowH

// modelPickerRow is one bounded row widget. The CLI-default row has id ""; every other row
// is one returned vision model whose ID is the selection value.
type modelPickerRow struct {
	id        string
	titleText string
	metaText  string
	hint      string
	btn       *gtk.ToggleButton
	mark      *gtk.Label
	title     *gtk.Label
	meta      *gtk.Label
}

// modelPicker is the inline searchable model picker. Only the rows of one page exist at a
// time. Row widgets are reused while the page's IDs stay the same, so selecting, paging
// within a page and unrelated repaints never recreate a focused row. view is a shallow copy
// of the state view: its slices remain the read-only cached catalog slices.
type modelPicker struct {
	host *Page

	box           *gtk.Box
	setupStatus   *gtk.Label
	catalogStatus *gtk.Label
	retry         *gtk.Button
	selectionNote *gtk.Label
	search        *gtk.Entry
	matchNote     *gtk.Label
	scroll        *gtk.ScrolledWindow
	list          *gtk.Box
	defaultRow    *modelPickerRow
	rows          []*modelPickerRow
	prev          *gtk.Button
	next          *gtk.Button
	pageLabel     *gtk.Label
	pager         *gtk.Box

	page int
	view CatalogView

	setupText   string
	catalogText string
	retryShown  bool
	noteText    string
	noteShown   bool
	matchShown  bool

	pageText string
	prevOn   bool
	nextOn   bool
	pagerOn  bool
}

func newModelPicker(page *Page) *modelPicker {
	pk := &modelPicker{host: page}
	pk.box = gtk.NewBox(gtk.OrientationVertical, style.Space8)
	pk.box.AddCSSClass(style.ClassRow)

	pk.setupStatus = newWrapped("", style.ClassMeta)
	pk.box.Append(pk.setupStatus)

	catalogLine := gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	pk.catalogStatus = newWrapped("", style.ClassMeta)
	pk.catalogStatus.SetHExpand(true)
	pk.catalogStatus.SetVAlign(gtk.AlignCenter)
	catalogLine.Append(pk.catalogStatus)
	pk.retry = gtk.NewButtonWithLabel(copybook.Text(copybook.SettingsModelsRetry))
	pk.retry.SetVAlign(gtk.AlignCenter)
	describe(pk.retry, copybook.Text(copybook.SettingsModelsRetry), copybook.Text(copybook.SettingsModelsRetryHint))
	pk.retry.ConnectClicked(pk.onRetry)
	catalogLine.Append(pk.retry)
	pk.box.Append(catalogLine)

	pk.selectionNote = newWrapped("", style.ClassDescription)
	pk.box.Append(pk.selectionNote)

	pk.search = gtk.NewEntry()
	pk.search.SetHExpand(true)
	pk.search.SetPlaceholderText(copybook.Text(copybook.SettingsModelSearch))
	describe(pk.search, copybook.Text(copybook.SettingsModelSearch), copybook.Text(copybook.SettingsModelSearchHint))
	pk.search.ConnectChanged(pk.onSearch)
	pk.box.Append(pk.search)

	pk.matchNote = newWrapped(copybook.Text(copybook.SettingsModelsNoMatches), style.ClassDescription)
	pk.box.Append(pk.matchNote)

	pk.list = gtk.NewBox(gtk.OrientationVertical, 0)
	keys := gtk.NewEventControllerKey()
	keys.ConnectKeyPressed(func(keyval, _ uint, state gdk.ModifierType) bool {
		return pk.key(keyval, state)
	})
	pk.list.AddController(keys)
	pk.defaultRow = pk.newRow("", copybook.Text(copybook.SettingsModelDefault), "", copybook.Text(copybook.SettingsModelDefaultHint))
	pk.list.Append(pk.defaultRow.btn)

	pk.scroll = gtk.NewScrolledWindow()
	pk.scroll.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)
	pk.scroll.SetPropagateNaturalHeight(true)
	pk.scroll.SetMaxContentHeight(pickerListMaxH)
	pk.scroll.SetChild(pk.list)
	pk.box.Append(pk.scroll)

	pk.pager = gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	pager := pk.pager
	pk.prev = gtk.NewButtonWithLabel(copybook.Text(copybook.SettingsModelsPrevious))
	describe(pk.prev, copybook.Text(copybook.SettingsModelsPrevious), copybook.Text(copybook.SettingsModelsPreviousHint))
	pk.prev.ConnectClicked(pk.onPrev)
	pager.Append(pk.prev)
	pk.pageLabel = newLabel("", style.ClassMeta)
	pk.pageLabel.SetHExpand(true)
	pk.pageLabel.SetXAlign(0.5)
	pk.pageLabel.SetVAlign(gtk.AlignCenter)
	pager.Append(pk.pageLabel)
	pk.next = gtk.NewButtonWithLabel(copybook.Text(copybook.SettingsModelsNext))
	describe(pk.next, copybook.Text(copybook.SettingsModelsNext), copybook.Text(copybook.SettingsModelsNextHint))
	pk.next.ConnectClicked(pk.onNext)
	pager.Append(pk.next)
	pk.box.Append(pager)

	pk.refresh(CatalogView{})
	pk.syncRows()
	pk.apply()
	return pk
}

// newRow builds one row button. Visual text keeps the row compact; the accessible name
// always carries the unambiguous ID as well as the display name.
func (pk *modelPicker) newRow(id, title, meta, hint string) *modelPickerRow {
	r := &modelPickerRow{id: id, btn: gtk.NewToggleButton()}
	r.btn.AddCSSClass(style.ClassRow)
	inner := gtk.NewBox(gtk.OrientationHorizontal, style.Space12)
	// The check slot mirrors a segmented choice's mark: always present for a stable width,
	// hidden from assistive technology because the button's pressed state carries selection.
	r.mark = newLabel(copybook.Text(copybook.SettingsSelectedMark))
	r.mark.UpdateState([]gtk.AccessibleState{gtk.AccessibleStateHidden}, []coreglib.Value{*coreglib.NewValue(true)})
	r.mark.SetOpacity(0)
	inner.Append(r.mark)
	r.title = newLabel("", style.ClassRowTitle)
	r.title.SetHExpand(true)
	r.title.SetEllipsize(pango.EllipsizeEnd)
	r.title.SetVAlign(gtk.AlignCenter)
	inner.Append(r.title)
	r.meta = newLabel("", style.ClassMeta, style.ClassMono)
	r.meta.SetEllipsize(pango.EllipsizeEnd)
	r.meta.SetVAlign(gtk.AlignCenter)
	inner.Append(r.meta)
	r.btn.SetChild(inner)
	r.set(title, meta, hint)
	r.btn.ConnectClicked(func() {
		if pk.host.st.closed || pk.host.st.form == nil {
			return
		}
		if !pk.host.st.setModel(id) {
			// Clicking the already selected toggle would otherwise flip its visual state off
			// even though the selection cannot become empty by clicking it away.
			pk.syncSelection()
			return
		}
		pk.host.refresh()
		pk.host.render()
	})
	return r
}

// set updates one row's presentation. It does nothing when the text is unchanged, so an
// unrelated repaint touches neither the labels nor the button's accessible properties.
func (r *modelPickerRow) set(title, meta, hint string) {
	if r.titleText == title && r.metaText == meta && r.hint == hint {
		return
	}
	r.titleText, r.metaText, r.hint = title, meta, hint
	if r.title.Text() != title {
		r.title.SetText(title)
	}
	if r.meta.Text() != meta {
		r.meta.SetText(meta)
	}
	describe(r.btn, copybook.SettingsModelLabel(title, r.id), hint)
}

// onSearch reindexes the cached catalog once and starts paging over the new matches. It is
// not a model edit: the selected ID is deliberately left alone when it filters out.
func (pk *modelPicker) onSearch() {
	if pk.host.syncing || pk.host.st.closed || pk.host.st.form == nil {
		return
	}
	if pk.host.st.setModelQuery(pk.search.Text()) {
		pk.host.refresh()
		pk.host.render()
	}
}

func (pk *modelPicker) onRetry() {
	if pk.host.st.retryModels(pk.view.Agent) {
		pk.host.refresh()
		pk.host.render()
	}
}

func (pk *modelPicker) onPrev() {
	pk.turnPage(-1, pk.prev)
}

func (pk *modelPicker) onNext() {
	pk.turnPage(1, pk.next)
}

// turnPage moves one page. The button's focus is recorded before apply changes its
// sensitivity; if the activated boundary button becomes insensitive while focused, focus
// lands on the first row instead of vanishing with the button.
func (pk *modelPicker) turnPage(delta int, button *gtk.Button) {
	hadFocus := button.IsFocus()
	s := pickerSlice(len(pk.view.Matches), pk.page)
	page := s.page + delta
	if page < 0 || page >= s.pages {
		return
	}
	pk.page = page
	pk.syncRows()
	pk.apply()
	if !button.Sensitive() && hadFocus {
		pk.focusFirstRow()
	}
}

// refresh is the event-time state step. It compares v with the cached view using that prior
// view, derives paging and the selection note from one match lookup only when the agent,
// selection, catalog or filter changed, and caches every status string. Row reconciliation
// and page-label calculation happen here through syncRows, only when those inputs or the
// resulting page changed; refresh never touches widgets itself.
func (pk *modelPicker) refresh(v CatalogView) {
	old := pk.view
	oldPage := pk.page
	pk.view = v
	agentChanged := v.Agent != old.Agent
	selectedChanged := v.Selected != old.Selected
	modelsReplaced := len(v.Models) != len(old.Models) ||
		(len(v.Models) > 0 && &v.Models[0] != &old.Models[0])
	catalogChanged := v.Loaded != old.Loaded || v.Loading != old.Loading || v.Err != old.Err ||
		v.SelectedUnavailable != old.SelectedUnavailable || modelsReplaced
	matchesReplaced := len(v.Matches) != len(old.Matches) ||
		(len(v.Matches) > 0 && &v.Matches[0] != &old.Matches[0])
	filterChanged := v.Query != old.Query || matchesReplaced

	if agentChanged || selectedChanged || catalogChanged || filterChanged {
		page := pickerSelectionPage(v.Matches, v.Selected)
		switch {
		case agentChanged:
			pk.page = 0
			if page >= 0 {
				pk.page = page
			}
		case selectedChanged || catalogChanged:
			if page >= 0 {
				pk.page = page
			}
		case filterChanged:
			pk.page = 0
		}
		pk.noteText, pk.noteShown = pickerSelectionNote(v, page >= 0)
		pk.page = pickerSlice(len(v.Matches), pk.page).page
	}
	pk.setupText = pickerSetupStatus(v)
	pk.catalogText = pickerCatalogStatus(v)
	pk.retryShown = v.Loaded && v.Err != "" && !v.Loading
	pk.matchShown = v.Query != "" && v.Loaded && v.Err == "" && len(v.Models) > 0 && len(v.Matches) == 0

	if agentChanged || catalogChanged || filterChanged || pk.page != oldPage {
		pk.syncRows()
	}
}

// syncRows reconciles the bounded row widgets and caches the pager label and button states
// for the current page. It runs only on event-time changes (refresh, turnPage, key), never
// on a plain repaint.
func (pk *modelPicker) syncRows() {
	v := pk.view
	s := pickerSlice(len(v.Matches), pk.page)
	pk.pageText = copybook.SettingsModelsPage(s.page+1, s.pages)
	pk.prevOn = s.page > 0
	pk.nextOn = s.page+1 < s.pages
	pk.pagerOn = s.pages > 1

	desired := v.Matches[s.start:s.end]
	reuse := len(pk.rows) == len(desired)
	if reuse {
		for i, m := range desired {
			if pk.rows[i].id != m.ID {
				reuse = false
				break
			}
		}
	}
	if reuse {
		for i, m := range desired {
			title, meta, hint := modelRowDisplay(m)
			pk.rows[i].set(title, meta, hint)
		}
	} else {
		for _, r := range pk.rows {
			pk.list.Remove(r.btn)
		}
		pk.rows = pk.rows[:0]
		for _, m := range desired {
			title, meta, hint := modelRowDisplay(m)
			r := pk.newRow(m.ID, title, meta, hint)
			pk.rows = append(pk.rows, r)
			pk.list.Append(r.btn)
		}
	}
	// The settings page scrolls its content, so a GtkScrolledWindow inside it is allocated
	// its minimum height rather than its natural height. Raise min-content-height to the
	// list's measured natural height at event time, capped by the existing pickerListMaxH
	// token, so the viewport shows rows while scrolling only inside the cap.
	_, natural, _, _ := pk.list.Measure(gtk.OrientationVertical, -1)
	if natural > pickerListMaxH {
		natural = pickerListMaxH
	}
	if natural < 0 {
		natural = 0
	}
	if pk.scroll.MinContentHeight() != natural {
		pk.scroll.SetMinContentHeight(natural)
	}
}

// apply paints the cached view state onto widgets. It never changes the cached view, page,
// rows or focus, and never formats or wires a row widget.
func (pk *modelPicker) apply() {
	setLabelText(pk.setupStatus, pk.setupText)
	setLabelText(pk.catalogStatus, pk.catalogText)
	setShown(pk.retry, pk.retryShown)
	setLabelText(pk.selectionNote, pk.noteText)
	setShown(pk.selectionNote, pk.noteShown)
	setShown(pk.matchNote, pk.matchShown)

	pk.syncSelection()

	setLabelText(pk.pageLabel, pk.pageText)
	setSensitive(pk.prev, pk.prevOn)
	setSensitive(pk.next, pk.nextOn)
	setShown(pk.pager, pk.pagerOn)
}

// syncSelection presses exactly the visible row whose ID is the draft selection. A selected
// model on another page, or filtered out, presses nothing here but remains the draft.
func (pk *modelPicker) syncSelection() {
	setRowSelected(pk.defaultRow, pk.defaultRow.id == pk.view.Selected)
	for _, r := range pk.rows {
		setRowSelected(r, r.id == pk.view.Selected)
	}
}

func setRowSelected(r *modelPickerRow, on bool) {
	if r.btn.Active() != on {
		r.btn.SetActive(on)
	}
	if r.btn.HasCSSClass(style.ClassSelected) != on {
		if on {
			r.btn.AddCSSClass(style.ClassSelected)
		} else {
			r.btn.RemoveCSSClass(style.ClassSelected)
		}
	}
	if on {
		if r.mark.Opacity() != 1 {
			r.mark.SetOpacity(1)
		}
	} else if r.mark.Opacity() != 0 {
		r.mark.SetOpacity(0)
	}
}

// key handles only the unmodified picker keymap pinned by picker_test. Movement is over the
// filtered catalog as one logical list: arrows cross page edges, Home/End cover the whole
// list and Page Up/Down preserve the row position where possible.
func (pk *modelPicker) key(keyval uint, mods gdk.ModifierType) bool {
	k := pickerKeyOf(keyval, mods)
	if k == pickerKeyUnknown {
		return false
	}
	total := len(pk.view.Matches)
	if total == 0 {
		return true
	}
	s := pickerSlice(total, pk.page)
	focused := -1
	for i, r := range pk.rows {
		if r.btn.IsFocus() {
			focused = i
			break
		}
	}
	onDefault := pk.defaultRow.btn.IsFocus()

	page, index := s.page, focused
	focusDefault := false
	switch k {
	case pickerKeyHome:
		page, index = 0, 0
	case pickerKeyEnd:
		page = s.pages - 1
		end := pickerSlice(total, page)
		index = end.end - end.start - 1
	case pickerKeyPageDown, pickerKeyPageUp:
		if focused < 0 {
			index = 0
		}
		if k == pickerKeyPageDown {
			if page+1 == s.pages {
				return true
			}
			page++
		} else {
			if page == 0 {
				return true
			}
			page--
		}
		end := pickerSlice(total, page)
		if count := end.end - end.start; index >= count {
			index = count - 1
		}
	case pickerKeyDown:
		switch {
		case onDefault || focused < 0:
			index = 0
		case focused+1 < s.end-s.start:
			index = focused + 1
		case page+1 < s.pages:
			page, index = page+1, 0
		default:
			return true
		}
	case pickerKeyUp:
		switch {
		case onDefault:
			return true
		case focused > 0:
			index = focused - 1
		case focused == 0 && page > 0:
			page--
			end := pickerSlice(total, page)
			index = end.end - end.start - 1
		case focused == 0:
			focusDefault = true
		default:
			page = s.pages - 1
			end := pickerSlice(total, page)
			index = end.end - end.start - 1
		}
	}

	pageChanged := page != pk.page
	pk.page = page
	if pageChanged {
		pk.syncRows()
		pk.apply()
	}
	if focusDefault {
		pk.defaultRow.btn.GrabFocus()
		return true
	}
	if index >= 0 && index < len(pk.rows) {
		pk.rows[index].btn.GrabFocus()
	}
	return true
}

func (pk *modelPicker) focusFirstRow() {
	if len(pk.rows) > 0 {
		pk.rows[0].btn.GrabFocus()
		return
	}
	pk.defaultRow.btn.GrabFocus()
}

// Widget property helpers: only touch GTK when the value really changes, so a repaint that
// changes nothing leaves focus and row widgets alone.
type labelText interface {
	Text() string
	SetText(string)
}

func setLabelText(l labelText, text string) {
	if l.Text() != text {
		l.SetText(text)
	}
}

type visibility interface {
	Visible() bool
	SetVisible(bool)
}

func setShown(w visibility, show bool) {
	if w.Visible() != show {
		w.SetVisible(show)
	}
}

type sensitivity interface {
	Sensitive() bool
	SetSensitive(bool)
}

func setSensitive(w sensitivity, on bool) {
	if w.Sensitive() != on {
		w.SetSensitive(on)
	}
}
