//go:build !darwin || !cgo

package ax

// element stands in for an AXUIElementRef where the Accessibility API can't be called.
type element uintptr

// native grants nothing: every request stops at the permission check.
type native struct{}

var _ client[element] = native{}

func (native) trusted() bool                                    { return false }
func (native) attrs(element) (attrs, error)                     { return attrs{}, ErrPermission }
func (native) titleElement(element) (element, bool, error)      { return 0, false, ErrPermission }
func (native) actions(element) ([]string, error)                { return nil, ErrPermission }
func (native) settable(element, string) (bool, error)           { return false, ErrPermission }
func (native) value(element) (value, error)                     { return value{}, ErrPermission }
func (native) children(element, string, int) ([]element, error) { return nil, ErrPermission }
func (native) release(element)                                  {}
func (native) windows(int) ([]axWindow[element], error)         { return nil, ErrPermission }
func (native) menuBar(int) (element, bool, error)               { return 0, false, ErrPermission }
func (native) appFlag(int, string) (bool, error)                { return false, ErrPermission }
func (native) perform(element, string) error                    { return ErrPermission }
func (native) setBool(element, string, bool) error              { return ErrPermission }
func (native) setText(element, string) error                    { return ErrPermission }
func (native) setAppFlag(int, string, bool) error               { return ErrPermission }
func (native) activate(int) error                               { return ErrPermission }

func frontmostPID() int { return 0 }
