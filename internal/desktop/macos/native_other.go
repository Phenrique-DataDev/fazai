//go:build !darwin || !cgo

package macos

import (
	"context"
	"errors"
	"image"
)

// nativeDesktop allows and finds nothing where macOS can't be asked.
type nativeDesktop struct{}

var _ system = nativeDesktop{}

var errNoCgo = errors.New("macos: this build of fazai can't talk to macOS (built without cgo)")

func (nativeDesktop) session() sessionState                   { return sessionState{} }
func (nativeDesktop) allows(permission) bool                  { return false }
func (nativeDesktop) displays() ([]display, error)            { return nil, errNoCgo }
func (nativeDesktop) mainFacts() mainFacts                    { return mainFacts{} }
func (nativeDesktop) axFront() int                            { return 0 }
func (nativeDesktop) app(int) appInfo                         { return appInfo{} }
func (nativeDesktop) windowList(bool) ([]windowRecord, error) { return nil, errNoCgo }
func (nativeDesktop) capture(context.Context, screenOutput) (*image.RGBA, error) {
	return nil, errNoCgo
}

func requestScreenRecording() {}
func requestAccessibility()   {}
func requestInputMonitoring() {}
