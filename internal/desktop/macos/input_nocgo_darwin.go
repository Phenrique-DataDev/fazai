//go:build darwin && !cgo

package macos

import (
	"errors"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/macinput"
)

var errInputNoCgo = errors.New("this build can't send input (built without cgo)")

// NewInput returns an Input that refuses every action.
func NewInput(ready func() error) *Input { return newInput(inputNone{}, ready) }

type inputNone struct{}

func (inputNone) state() macinput.State              { return macinput.State{} }
func (inputNone) postAllowed() bool                  { return false }
func (inputNone) post([]inputEvent) (int, error)     { return 0, errInputNoCgo }
func (inputNone) pointer() (float64, float64, error) { return 0, 0, errInputNoCgo }
func (inputNone) displays() ([]desktop.Rect, error)  { return nil, errInputNoCgo }
func (inputNone) layout() (*keyTable, error)         { return nil, errInputNoCgo }
