//go:build !windows

package conversations

import (
	"errors"
	"image/color"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
	"github.com/nathabonfim59/fazai/internal/ui/uitest/pagetest"
)

// liveCtl is core/fake plus saved fixture history and the store failures a real controller can
// report: a partial list, an unreadable conversation, a refused delete, and a delete that
// succeeds at once and comes back after an asynchronous disk failure.
type liveCtl struct {
	*fake.Controller

	mu         sync.Mutex
	extra      []core.Conversation
	listErr    error
	empty      bool
	loadErr    map[string]error
	loadGate   map[string]chan struct{}
	deleteErr  error
	deleteGate chan struct{}
	async      bool            // deletes drop the entry and report success
	hidden     map[string]bool // dropped by an async delete; may come back
}

const (
	longID   = "fx-long"
	oldID    = "fx-old"
	oldTitle = "Rename the screenshots folder"
	gateWait = 8 * time.Second // a gated store call never outlives the test
)

// An unbroken title and error: they must wrap or ellipsize, never widen the page.
var (
	longTitle = "https://example.com/" + strings.Repeat("a1b2c3d4", 24)
	longError = "exit status 1: " + strings.Repeat("Failed to restart pipewire.service: Unit pipewire.service not found. ", 4)
)

func newLiveCtl() *liveCtl {
	now := time.Now()
	c := &liveCtl{Controller: fake.New(), loadErr: map[string]error{}, loadGate: map[string]chan struct{}{}, hidden: map[string]bool{}}
	c.Speed = 0
	at := now.Add(-30 * time.Minute)
	c.extra = []core.Conversation{{
		ID: longID, Title: longTitle, Started: at, Updated: at,
		Messages: []core.Message{
			{Role: core.RoleUser, Text: longTitle + " — open this and tell me why the audio stopped working after the last update, then fix it if you can.", At: at},
			{Role: core.RoleStep, Step: &core.Step{ID: "l1", Tool: "screenshot", Title: "Looking at the screen", Status: core.StepOK, End: at}},
			{Role: core.RoleStep, Step: &core.Step{ID: "l2", Tool: "run_command", Title: "Running a command", Detail: "systemctl --user restart pipewire", Status: core.StepFailed, Error: longError, End: at}},
			{Role: core.RoleStep, Step: &core.Step{ID: "l3", Tool: "click", Title: "Clicking “Send report”", Status: core.StepDenied, End: at}},
			{Role: core.RoleStep, Step: &core.Step{ID: "l4", Tool: "type_text", Title: "Typing the summary", Status: core.StepRunning}},
			{Role: core.RoleAssistant, Text: "The restart failed because PipeWire runs as a socket-activated user service on this system. I stopped before sending the report, as you asked.", At: at},
		},
	}, {
		ID: oldID, Title: oldTitle, Started: now.Add(-72 * time.Hour), Updated: now.Add(-72 * time.Hour),
		Messages: []core.Message{
			{Role: core.RoleUser, Text: oldTitle, At: now.Add(-72 * time.Hour)},
			{Role: core.RoleAssistant, Text: "Renamed it to “Screenshots 2026”.", At: now.Add(-72 * time.Hour)},
		},
	}}
	return c
}

func (c *liveCtl) set(f func(c *liveCtl)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

func (c *liveCtl) Conversations() ([]core.ConversationInfo, error) {
	rows, err := c.Controller.Conversations()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.empty {
		return []core.ConversationInfo{}, nil
	}
	for _, x := range c.extra {
		rows = append(rows, core.ConversationInfo{ID: x.ID, Title: x.Title, Started: x.Started, Updated: x.Updated, Turns: 1})
	}
	rows = slices.DeleteFunc(rows, func(r core.ConversationInfo) bool { return c.hidden[r.ID] })
	slices.SortStableFunc(rows, func(a, b core.ConversationInfo) int { return b.Updated.Compare(a.Updated) })
	if c.listErr != nil {
		err = c.listErr
	}
	return rows, err
}

func (c *liveCtl) LoadConversation(id string) (core.Conversation, error) {
	c.mu.Lock()
	gate, err := c.loadGate[id], c.loadErr[id]
	c.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-time.After(gateWait):
		}
	}
	if err != nil {
		return core.Conversation{}, err
	}
	c.mu.Lock()
	for _, x := range c.extra {
		if x.ID == id {
			c.mu.Unlock()
			return x, nil
		}
	}
	c.mu.Unlock()
	return c.Controller.LoadConversation(id)
}

func (c *liveCtl) DeleteConversation(id string) error {
	c.mu.Lock()
	gate := c.deleteGate
	c.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-time.After(gateWait):
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.deleteErr != nil:
		return c.deleteErr
	case c.async:
		c.hidden[id] = true
		return nil
	}
	for i, x := range c.extra {
		if x.ID == id {
			c.extra = slices.Delete(c.extra, i, i+1)
			return nil
		}
	}
	return c.Controller.DeleteConversation(id)
}

// live holds the page under test and the checks the scenes share.
type live struct {
	t   *testing.T
	w   *pagetest.Window
	p   *Page
	ctl *liveCtl
}

func TestLiveConversations(t *testing.T) {
	w := pagetest.New(t, style.WindowClass)
	ctl := newLiveCtl()
	p := New(ctl, w.Post)
	t.Cleanup(p.Close) // before the window goes: cleanups run last-in first-out
	lt := &live{t: t, w: w, p: p, ctl: ctl}

	// The window routes controller events to created pages; this test does the same.
	events, stop := ctl.Subscribe()
	t.Cleanup(stop)
	go func() {
		for ev := range events {
			w.Post(func() { p.Apply(ev) })
		}
	}()

	// The harness panel is 600 wide; a test-side spacer narrows the page to the main
	// window's 540 for the compact scenes. It is not part of the page.
	host := gtk.NewBox(gtk.OrientationHorizontal, 0)
	host.Append(p.Root())
	spacer := gtk.NewBox(gtk.OrientationHorizontal, 0)
	spacer.SetSizeRequest(60, -1)
	spacer.SetVisible(false)
	host.Append(spacer)
	w.Show(host, style.WindowCSS(false), style.ClassPanel)

	p.Open()
	lt.until("list and the newest conversation loaded", func() bool {
		return p.view.List == ListReady && len(p.view.Rows) == 3 && p.view.SelectedID == longID && p.view.Detail.State == DetailReady
	})
	lt.until("split layout at the harness width", func() bool { return p.layout == layoutSplit })
	if got := p.root.Width(); got < splitMinW {
		t.Fatalf("page is %d wide, under splitMinW %d", got, splitMinW)
	}

	lt.splitAndPress()
	lt.followTail()
	lt.archive()
	lt.keyboardAndLongContent()
	lt.loadFailureAndStaleReply()
	lt.deleteFlows()
	lt.partialList()

	spacer.SetVisible(true)
	lt.compact()
	lt.empty()
	lt.closed()
}

func (lt *live) until(what string, done func() bool) {
	lt.t.Helper()
	lt.w.Until(what, done)
}

// turn runs one scripted fake turn to the end, allowing its approval.
func (lt *live) turn(text string) {
	lt.t.Helper()
	lt.ctl.Submit(text)
	var pending *core.Approval
	lt.until("the fake turn asks", func() bool { pending = lt.ctl.Status().Pending; return pending != nil })
	lt.ctl.Answer(pending.ID, true)
	lt.until("the fake turn ends", func() bool {
		s := lt.ctl.Status()
		return s.Pending == nil && s.State == core.StateDone
	})
}

func (lt *live) row(id string) *rowWidget {
	lt.t.Helper()
	for _, r := range lt.p.list.rows {
		if r.id == id {
			return r
		}
	}
	lt.t.Fatalf("no row %s in %v", id, rowIDs(lt.p.view))
	return nil
}

// press emits "pressed" on the row's select gesture (found by its name, in the capture
// phase), as a pointer press would: the page's real handler runs, synchronously.
func (lt *live) press(id string) {
	lt.t.Helper()
	b := lt.row(id).btn
	ctrls := b.ObserveControllers()
	var found *gtk.GestureClick
	for i := uint(0); i < ctrls.NItems(); i++ {
		g, ok := ctrls.Item(i).Cast().(*gtk.GestureClick)
		if !ok || g.Name() != rowSelectGesture || g.PropagationPhase() != gtk.PhaseCapture {
			continue
		}
		if found != nil {
			lt.t.Fatalf("row %s has more than one capture-phase %s gesture", id, rowSelectGesture)
		}
		found = g
	}
	if found == nil {
		lt.t.Fatalf("row %s has no capture-phase %s gesture", id, rowSelectGesture)
	}
	found.Emit("pressed", int32(1), float64(4), float64(4))
}

// click activates b as Enter or Space would and waits, bounded, until its clicked handlers
// ran: GTK emits clicked after Activate returns.
func (lt *live) click(b *gtk.Button, what string) {
	lt.t.Helper()
	fired := false
	h := b.ConnectClicked(func() { fired = true }) // after the page's own handler
	defer b.HandlerDisconnect(h)
	if !b.Activate() {
		lt.t.Fatalf("%s: button didn't activate (hidden or insensitive?)", what)
	}
	lt.until(what+" clicked", func() bool { return fired })
}

func (lt *live) detailReady(id string, msgs int) func() bool {
	return func() bool {
		d := lt.p.view.Detail
		return d.ID == id && d.State == DetailReady && (msgs < 0 || len(d.Messages) == msgs) && lt.p.detail.shownID == id
	}
}

// splitAndPress: a real turn adds the current conversation; a press selects it at once.
func (lt *live) splitAndPress() {
	t, p := lt.t, lt.p
	lt.turn("Star fazai on GitHub")
	lt.until("the current conversation is listed", func() bool {
		return slices.ContainsFunc(p.view.Rows, func(r Row) bool { return r.ID == "demo-1" && r.Current && r.Turns == 1 })
	})
	if p.view.SelectedID != longID {
		t.Fatalf("a live update moved the selection to %s", p.view.SelectedID)
	}
	lt.press("demo-1")
	// Selection lands on press, before any reply.
	if p.view.SelectedID != "demo-1" || !lt.row("demo-1").btn.HasCSSClass(style.ClassSelected) || lt.row(longID).btn.HasCSSClass(style.ClassSelected) {
		t.Fatalf("press didn't select demo-1 at once: selected %s", p.view.SelectedID)
	}
	lt.until("the current transcript", lt.detailReady("demo-1", 7))
	if m := p.detail.meta.Text(); !strings.HasPrefix(m, copybook.Text(copybook.ConversationsCurrent)) {
		t.Fatalf("current conversation meta = %q", m)
	}
	if !p.hairline.Visible() || !p.list.root.Visible() || !p.detail.root.Visible() || p.back.Visible() {
		t.Fatal("split layout doesn't show both panes and only them")
	}

	c := lt.w.Capture("conversations-split-dark")
	lt.expectFill(c, "selected row", lt.row("demo-1").btn, style.Dark.Selected)
	lt.expectFill(c, "unselected row", lt.row(oldID).btn, style.Dark.Panel)
	lt.expectFill(c, "primary action", p.newConv, style.Dark.Text)
	lt.expectCenter(c, "pane hairline", p.hairline, style.Dark.Hairline)
	lt.expectText(c, "transcript", p.detail.msgs, style.Dark.Text)
	lt.expectText(c, "row titles", p.list.rowBox, style.Dark.Text)
}

// followTail: appends keep the scroll position, and follow the end only when it was in view.
// A transcript that fits shows its end, so the first append only makes it scroll.
func (lt *live) followTail() {
	t, p := lt.t, lt.p
	adj := p.detail.scroll.VAdjustment()
	lt.turn("Now open the README")
	lt.until("the second turn appended", lt.detailReady("demo-1", 14))
	lt.w.Settle()
	if adj.Upper() <= adj.PageSize() {
		t.Fatalf("transcript doesn't scroll (upper %v, page %v): the follow checks would prove nothing", adj.Upper(), adj.PageSize())
	}

	adj.SetValue(0)
	lt.w.Settle()
	first := coreglib.BaseObject(p.detail.msgs.FirstChild()).Native()
	lt.turn("And the changelog")
	lt.until("the third turn appended", lt.detailReady("demo-1", 21))
	lt.w.Settle()
	if adj.Value() != 0 {
		t.Fatalf("an append moved a transcript read from the top to %v", adj.Value())
	}
	if coreglib.BaseObject(p.detail.msgs.FirstChild()).Native() != first {
		t.Fatal("the transcript was rebuilt for an append")
	}

	adj.SetValue(adj.Upper() - adj.PageSize())
	lt.w.Settle()
	upper := adj.Upper()
	lt.turn("And star it again")
	lt.until("the fourth turn appended", lt.detailReady("demo-1", 28))
	lt.until("the transcript follows its end", func() bool {
		return adj.Upper() > upper && atBottom(adj.Value(), adj.Upper(), adj.PageSize())
	})
}

// archive: a new conversation archives the selected one without switching what is shown.
func (lt *live) archive() {
	t, p := lt.t, lt.p
	lt.ctl.NewConversation()
	lt.until("demo-1 archived", func() bool {
		return p.view.CurrentID != "demo-1" && p.view.Detail.Archived &&
			strings.HasPrefix(p.detail.meta.Text(), copybook.Text(copybook.ConversationsArchived))
	})
	if p.view.SelectedID != "demo-1" {
		t.Fatalf("archiving switched the selection to %s", p.view.SelectedID)
	}
	if m := lt.row("demo-1").meta.Text(); strings.HasPrefix(m, copybook.Text(copybook.ConversationsCurrent)) {
		t.Fatalf("archived row still says %q", m)
	}
}

// keyboardAndLongContent: arrows act on the focused row; an unbroken title and error stay
// inside the page, and the full error shows on demand.
func (lt *live) keyboardAndLongContent() {
	t, p := lt.t, lt.p
	want := []string{"demo-1", longID, "demo-0", oldID}
	if got := rowIDs(p.view); got != strings.Join(want, ",") {
		t.Fatalf("rows %s, want %v", got, want)
	}
	p.list.focusSelected()
	if !p.list.key(gdk.KEY_Down, 0) || p.view.SelectedID != longID || !lt.row(longID).btn.IsFocus() {
		t.Fatalf("Down: selected %s", p.view.SelectedID)
	}
	// Tab can leave focus on another row than the selected one; arrows start from focus.
	lt.row(oldID).btn.GrabFocus()
	p.list.key(gdk.KEY_Up, 0)
	if p.view.SelectedID != "demo-0" || !lt.row("demo-0").btn.IsFocus() {
		t.Fatalf("Up from the focused last row selected %s", p.view.SelectedID)
	}
	p.list.key(gdk.KEY_Up, 0)
	lt.until("the long conversation", lt.detailReady(longID, 6))
	lt.w.Settle()

	pageW := p.root.Width()
	if p.detail.title.Text() != longTitle || p.detail.title.Width() > p.detail.root.Width() {
		t.Fatalf("long title %d wide in a %d detail", p.detail.title.Width(), p.detail.root.Width())
	}
	more := findButtons(p.detail.msgs, copybook.Text(copybook.ConversationsShowMore))
	if len(more) != 1 {
		t.Fatalf("%d Show more buttons, want 1 for the long error", len(more))
	}
	note, ok := gtk.BaseWidget(more[0]).PrevSibling().(*gtk.Label)
	if !ok || note.Text() != longError || note.Lines() != noteLines {
		t.Fatal("the long error isn't bounded before Show more")
	}
	lt.click(more[0], "Show more")
	if note.Lines() != -1 || more[0].Label() != copybook.Text(copybook.ConversationsShowLess) {
		t.Fatal("Show more didn't show the whole error")
	}
	lt.w.Settle()
	if p.root.Width() != pageW || note.Width() > p.detail.root.Width() {
		t.Fatalf("long content widened the page: %d -> %d", pageW, p.root.Width())
	}

	lt.w.Style(style.WindowCSS(true))
	c := lt.w.Capture("conversations-transcript-light")
	lt.expectFill(c, "selected row", lt.row(longID).btn, style.Light.Selected)
	lt.expectFill(c, "unselected row", lt.row(oldID).btn, style.Light.Panel)
	lt.expectFill(c, "primary action", p.newConv, style.Light.Text)
	lt.expectText(c, "transcript", p.detail.msgs, style.Light.Text)
	lt.w.Style(style.WindowCSS(false))
}

// loadFailureAndStaleReply: an unreadable conversation offers a retry, and a reply for an
// earlier selection never replaces the current one.
func (lt *live) loadFailureAndStaleReply() {
	t, p := lt.t, lt.p
	reason := "demo-0.json: permission denied"
	lt.ctl.set(func(c *liveCtl) { c.loadErr["demo-0"] = errors.New(reason) })
	lt.press("demo-0")
	lt.until("the load failure", func() bool { return p.view.Detail.State == DetailFailed })
	if p.detail.statusTitle.Text() != copybook.Text(copybook.ConversationsOpenFailed) ||
		p.detail.statusReason.Text() != reason || !p.detail.retry.Visible() {
		t.Fatalf("failure shows %q / %q", p.detail.statusTitle.Text(), p.detail.statusReason.Text())
	}
	lt.ctl.set(func(c *liveCtl) { delete(c.loadErr, "demo-0") })
	// Try again hides while the transcript reloads: focus it had goes to the selected row.
	if !p.detail.retry.GrabFocus() || !p.detail.retry.IsFocus() {
		t.Fatal("could not start with focus on the transcript's Try again")
	}
	lt.click(p.detail.retry, "Try again")
	lt.requireUsableFocus("after the transcript's Try again hid itself")
	if !lt.row("demo-0").btn.IsFocus() {
		t.Errorf("after the transcript's Try again hid itself, focus isn't on the selected row")
	}
	lt.until("the retried load", lt.detailReady("demo-0", -1))
	lt.requireUsableFocus("after the retried transcript loaded")

	gate := make(chan struct{})
	lt.ctl.set(func(c *liveCtl) { c.loadGate[longID] = gate })
	lt.press(longID)
	lt.press(oldID)
	if p.view.SelectedID != oldID || p.view.Detail.State != DetailLoading {
		t.Fatalf("second press: selected %s state %v", p.view.SelectedID, p.view.Detail.State)
	}
	close(gate)
	lt.until("the later selection's transcript", lt.detailReady(oldID, 2))
	lt.w.Settle()
	if p.view.SelectedID != oldID || p.detail.title.Text() != oldTitle {
		t.Fatalf("a late reply resurrected %s", p.view.Detail.ID)
	}
	lt.ctl.set(func(c *liveCtl) { delete(c.loadGate, longID) })
}

// deleteFlows: Delete only asks; Escape and Cancel keep; a refused delete keeps the row and
// says why; a delete the store later fails comes back with a notice.
func (lt *live) deleteFlows() {
	t, p, d := lt.t, lt.p, lt.p.detail
	lt.row(oldID).btn.GrabFocus()
	p.list.key(gdk.KEY_Delete, 0)
	if p.view.Delete.ArmedID != oldID || !d.confirm.Visible() || !d.cancel.IsFocus() || d.del.Visible() {
		t.Fatalf("Delete key: armed %q, focus on Cancel %v", p.view.Delete.ArmedID, d.cancel.IsFocus())
	}
	if d.question.Text() != copybook.ConversationsConfirmDelete(oldTitle) {
		t.Fatalf("question %q", d.question.Text())
	}
	c := lt.w.Capture("conversations-confirm-dark")
	lt.expectText(c, "delete question", d.question, style.Dark.Text)
	lt.expectFill(c, "selected row", lt.row(oldID).btn, style.Dark.Selected)

	p.pageKey(gdk.KEY_Escape, 0)
	if p.view.Delete.ArmedID != "" || d.confirm.Visible() || !d.del.IsFocus() {
		t.Fatal("Escape didn't cancel the question and return focus to Delete")
	}
	lt.click(d.del, "Delete")
	lt.click(d.cancel, "Cancel")
	if p.view.Delete.ArmedID != "" || !lt.ctl.has(oldID) {
		t.Fatal("Cancel didn't keep the conversation")
	}

	// Refused: the row stays, marked while the call is out, and the notice says why.
	gate := make(chan struct{})
	reason := "history: read-only file system"
	lt.ctl.set(func(c *liveCtl) { c.deleteErr, c.deleteGate = errors.New(reason), gate })
	lt.click(d.del, "Delete")
	// G5: confirming from the keyboard's place (focus on the confirming Delete) must leave
	// focus on a control the user can still use, while the call is out and after it fails.
	if !d.confirmDel.GrabFocus() || !d.confirmDel.IsFocus() {
		t.Fatal("could not start with focus on the confirming Delete")
	}
	lt.click(d.confirmDel, "confirm Delete")
	if r := lt.row(oldID); r.meta.Text() != copybook.Text(copybook.ConversationsDeleting) || r.btn.Sensitive() ||
		d.del.Label() != copybook.Text(copybook.ConversationsDeleting) || d.del.Sensitive() {
		t.Fatal("a pending delete isn't shown on the row and the button")
	}
	lt.requireUsableFocus("G5: while the confirmed delete is out")
	close(gate)
	want := copybook.HistoryDeleteFailed(oldTitle, reason)
	lt.until("the refusal notice", func() bool { return p.notices.event.Visible() && p.notices.eventMsg.Text() == want })
	lt.requireUsableFocus("G5: after the delete was refused")
	if !slices.ContainsFunc(p.view.Rows, func(r Row) bool { return r.ID == oldID && !r.Deleting }) {
		t.Fatal("a refused delete lost the row")
	}
	lt.click(p.notices.dismiss, "Dismiss")
	if p.notices.event.Visible() {
		t.Fatal("Dismiss left the notice")
	}

	// Accepted, then the store's disk write fails: the backend lists the entry again and says
	// so only with an EvNotice.
	lt.ctl.set(func(c *liveCtl) { c.deleteErr, c.deleteGate, c.async = nil, nil, true })
	lt.click(d.del, "Delete")
	lt.click(d.confirmDel, "confirm Delete")
	lt.until("the row removed", func() bool {
		return !slices.ContainsFunc(p.view.Rows, func(r Row) bool { return r.ID == oldID }) && p.view.SelectedID == ""
	})
	if d.statusTitle.Text() != copybook.Text(copybook.ConversationsPick) {
		t.Fatalf("after a delete the detail says %q", d.statusTitle.Text())
	}
	lt.ctl.set(func(c *liveCtl) { delete(c.hidden, oldID); c.async = false })
	p.Apply(core.Event{Kind: core.EvNotice, Text: "Couldn't remove a conversation from disk"})
	restored := copybook.HistoryRestored(oldTitle)
	lt.until("the restored row and notice", func() bool {
		return slices.ContainsFunc(p.view.Rows, func(r Row) bool { return r.ID == oldID }) && p.notices.eventMsg.Text() == restored
	})
	if p.view.SelectedID != "" {
		t.Fatalf("a restored row took the selection: %s", p.view.SelectedID)
	}
	lt.click(p.notices.dismiss, "Dismiss")
}

// requireUsableFocus reports (without stopping the test) unless keyboard focus is on a
// shown, enabled, focusable control inside the page: not nothing, not the sidebar, not a
// row or button turned off by a pending delete.
func (lt *live) requireUsableFocus(when string) {
	lt.t.Helper()
	r := lt.p.root.Root()
	if r == nil {
		lt.t.Errorf("%s: the page is not in a window", when)
		return
	}
	f := r.Focus()
	if f == nil {
		lt.t.Errorf("%s: keyboard focus is on nothing", when)
		return
	}
	w := gtk.BaseWidget(f)
	switch {
	case !lt.p.focusIn(lt.p.root):
		lt.t.Errorf("%s: keyboard focus left the page for %T", when, f)
	case !w.Mapped() || !w.IsSensitive() || !w.Focusable():
		lt.t.Errorf("%s: keyboard focus is on %T (mapped %v, sensitive %v, focusable %v), which can't be used",
			when, f, w.Mapped(), w.IsSensitive(), w.Focusable())
	}
}

func (c *liveCtl) has(id string) bool {
	rows, _ := c.Conversations()
	return slices.ContainsFunc(rows, func(r core.ConversationInfo) bool { return r.ID == id })
}

// partialList: a list read with an error keeps the valid rows and says some are missing.
func (lt *live) partialList() {
	t, p := lt.t, lt.p
	reason := "2 saved conversations couldn't be parsed"
	lt.ctl.set(func(c *liveCtl) { c.listErr = errors.New(reason) })
	p.Open()
	lt.until("the partial notice", func() bool { return p.notices.partial.Visible() && p.notices.partialReason.Text() == reason })
	if len(p.view.Rows) != 4 || !p.list.rowBox.Visible() {
		t.Fatalf("a partial list dropped valid rows: %s", rowIDs(p.view))
	}
	lt.ctl.set(func(c *liveCtl) { c.listErr = nil })
	p.Open()
	lt.until("the notice gone with a clean list", func() bool { return !p.notices.root.Visible() })
}

// compact: at the window's 540 one pane shows at a time; Back and Escape return to the list,
// and leaving the transcript cancels a delete question.
func (lt *live) compact() {
	t, p, d := lt.t, lt.p, lt.p.detail
	lt.until("compact layout at 540", func() bool { return p.layout == layoutCompact })
	if w := p.root.Width(); w >= splitMinW {
		t.Fatalf("page is %d wide, want under %d", w, splitMinW)
	}
	if !p.list.root.Visible() || d.root.Visible() || p.hairline.Visible() || p.back.Visible() {
		t.Fatal("compact list shows more than the list")
	}
	lt.click(lt.row("demo-0").btn, "row demo-0")
	if !d.root.Visible() || p.list.root.Visible() || !p.back.Visible() || !p.back.IsFocus() || p.view.SelectedID != "demo-0" {
		t.Fatal("activating a row didn't open its transcript with focus on Back")
	}
	lt.until("compact transcript", lt.detailReady("demo-0", -1))
	lt.click(d.del, "Delete")
	if p.view.Delete.ArmedID != "demo-0" {
		t.Fatal("Delete didn't ask")
	}
	lt.click(p.back, "Back")
	if p.view.Delete.ArmedID != "" || !p.list.root.Visible() || !lt.row("demo-0").btn.IsFocus() {
		t.Fatal("Back kept the delete question or lost focus")
	}

	lt.click(lt.row("demo-0").btn, "row demo-0 again")
	c := lt.w.Capture("conversations-compact-dark")
	lt.expectFill(c, "back button", p.back, style.Dark.Button)
	lt.expectText(c, "compact transcript", d.msgs, style.Dark.Text)
	if d.root.Width() < p.root.Width()-1 {
		t.Fatalf("compact transcript is %d of %d", d.root.Width(), p.root.Width())
	}
	p.pageKey(gdk.KEY_Escape, 0)
	if !p.list.root.Visible() || d.root.Visible() || !lt.row("demo-0").btn.IsFocus() {
		t.Fatal("Escape didn't return to the list on the selected row")
	}
}

func (lt *live) empty() {
	t, p := lt.t, lt.p
	lt.ctl.set(func(c *liveCtl) { c.empty = true })
	p.Open()
	lt.until("the empty state", func() bool { return p.view.List == ListEmpty })
	if p.list.statusTitle.Text() != copybook.Text(copybook.ConversationsEmpty) || p.list.rowBox.Visible() ||
		len(p.list.rows) != 0 || p.detail.root.Visible() {
		t.Fatalf("empty list shows %q", p.list.statusTitle.Text())
	}
}

// closed: after Close nothing reads, posts or changes the widgets.
func (lt *live) closed() {
	t, p := lt.t, lt.p
	lt.ctl.set(func(c *liveCtl) { c.empty = false })
	before := p.view
	p.Close()
	p.Open()
	p.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "after-close"})
	lt.w.Settle()
	if p.view.List != before.List || len(p.view.Rows) != 0 || p.list.statusTitle.Text() != copybook.Text(copybook.ConversationsEmpty) {
		t.Fatal("a closed page changed")
	}
}

// --- pixels --------------------------------------------------------------------------------

func (lt *live) bounds(w gtk.Widgetter) desktop.Rect {
	lt.t.Helper()
	r, ok := gtk.BaseWidget(w).ComputeBounds(lt.p.root.Root())
	if !ok {
		lt.t.Fatal("widget has no bounds in the window")
	}
	return desktop.Rect{X: float64(r.X()), Y: float64(r.Y()), W: float64(r.Width()), H: float64(r.Height())}
}

func (lt *live) pixel(c desktop.Capture, x, y float64) color.RGBA {
	lt.t.Helper()
	px, err := uitest.CapturePixel(c, desktop.Point{X: c.Output.Logical.X + x, Y: c.Output.Logical.Y + y})
	if err != nil {
		lt.t.Fatal(err)
	}
	return c.Image.RGBAAt(px.X, px.Y)
}

func rgba(c style.RGB) color.RGBA { return color.RGBA{R: c.R, G: c.G, B: c.B, A: 255} }

// expectFill checks a box's own fill just inside its end edge, clear of corners and text.
func (lt *live) expectFill(c desktop.Capture, what string, w gtk.Widgetter, want style.RGB) {
	lt.t.Helper()
	b := lt.bounds(w)
	got := lt.pixel(c, b.X+b.W-5, b.Y+b.H/2)
	if !uitest.Near(got, rgba(want), 2) {
		lt.t.Errorf("%s fill at %v is %v, want %v", what, b, got, want)
	}
}

func (lt *live) expectCenter(c desktop.Capture, what string, w gtk.Widgetter, want style.RGB) {
	lt.t.Helper()
	b := lt.bounds(w)
	got := lt.pixel(c, b.X+b.W/2, b.Y+b.H/2)
	if !uitest.Near(got, rgba(want), 2) {
		lt.t.Errorf("%s at %v is %v, want %v", what, b, got, want)
	}
}

// expectText checks that w's area holds text: enough pixels at the text color.
func (lt *live) expectText(c desktop.Capture, what string, w gtk.Widgetter, text style.RGB) {
	lt.t.Helper()
	r := uitest.CaptureRect(c, lt.bounds(w))
	n := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			if uitest.Near(c.Image.RGBAAt(x, y), rgba(text), 24) {
				n++
			}
		}
	}
	if n < 40 {
		lt.t.Errorf("%s at %v has %d text pixels, want text", what, r, n)
	}
}

// findButtons walks w's subtree for buttons labeled label.
func findButtons(w gtk.Widgetter, label string) []*gtk.Button {
	var out []*gtk.Button
	for c := gtk.BaseWidget(w).FirstChild(); c != nil; c = gtk.BaseWidget(c).NextSibling() {
		if b, ok := c.(*gtk.Button); ok && b.Label() == label {
			out = append(out, b)
		}
		out = append(out, findButtons(c, label)...)
	}
	return out
}
