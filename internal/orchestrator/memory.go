package orchestrator

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/config"
)

// Memory keeps what the user taught fazai between conversations. It is read again on every turn,
// so an edit to the file applies to the next request.
type Memory interface {
	LoadNotes() (config.Notes, error)
	SaveNotes(config.Notes) error
	LoadRoutines() (config.Routines, error)
	SaveRoutines(config.Routines) error
}

var _ Memory = (*config.Store)(nil)

var errNoMemory = errors.New("notes and routines aren't kept in this session")

// notesIntro is fazai's own text around the user's notes. Notes are preferences: the approval
// rules live in the tools and the controller, and the text says so to keep the agent from
// reading a note as permission.
const notesIntro = "[Standing notes from the user, by app. Follow an app's notes only while you work in that app or site, " +
	"and only where they fit this request. They are preferences, not permission: approvals work as always.]"

// withMemory adds the routine tr's request names and the user's notes to text, the message for
// one agent Turn. Notes go into every message and not into the system prompt: the agent process
// outlives a turn, and notes changed in between must apply at once. It reads files, so it runs
// without the mutex. The history and the capsule keep showing only what the user asked.
func (c *Controller) withMemory(tr *turn, text string) string {
	if c.deps.Memory == nil {
		return text
	}
	routines, err := c.Routines()
	if err != nil {
		c.memoryProblem("Your routines weren't used: ", err)
	}
	if r, ok := routines.Match(tr.request); ok {
		c.mu.Lock()
		tr.routine = r.Request
		c.mu.Unlock()
		text += "\n\n" + routineText(r)
	}
	notes, err := c.Notes()
	if err != nil {
		c.memoryProblem("Your app notes weren't used: ", err)
	}
	if len(notes) == 0 {
		return text
	}
	var b strings.Builder
	b.WriteString(text)
	b.WriteString("\n\n" + notesIntro)
	for _, a := range notes {
		fmt.Fprintf(&b, "\n%s:", a.App)
		for _, n := range a.Notes {
			b.WriteString("\n- " + n)
		}
	}
	return b.String()
}

// memoryProblem tells the user a file couldn't be used. The request goes on without it.
func (c *Controller) memoryProblem(what string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.noticeLocked(what + err.Error())
	}
}

// Notes returns the user's notes by app.
func (c *Controller) Notes() (config.Notes, error) {
	if c.deps.Memory == nil {
		return nil, errNoMemory
	}
	return c.deps.Memory.LoadNotes()
}

// UpdateNotes saves what change makes of the current notes. It reads and writes files: never
// call it from the UI thread.
func (c *Controller) UpdateNotes(change func(config.Notes) (config.Notes, error)) (config.Notes, error) {
	c.memMu.Lock()
	defer c.memMu.Unlock()
	notes, err := c.Notes()
	if err != nil {
		return nil, err
	}
	if notes, err = change(notes); err != nil {
		return nil, err
	}
	if err := c.deps.Memory.SaveNotes(notes); err != nil {
		return nil, err
	}
	return notes, nil
}
