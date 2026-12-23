//go:build !darwin

package macos

import "github.com/nathabonfim59/fazai/internal/macinput"

// inputState allows nothing: the package only compiles here, for its tests.
func inputState() macinput.State { return macinput.State{} }
