package ax

import (
	"errors"
	"fmt"
)

// errNoActCheck refuses every change of a backend that can't tell whether it may act.
var errNoActCheck = errors.New("no check of whether fazai may act was given")

// AXError codes (AXError.h).
const (
	axSuccess              = 0
	axFailure              = -25200
	axIllegalArgument      = -25201
	axInvalidElement       = -25202
	axCannotComplete       = -25204
	axAttributeUnsupported = -25205
	axActionUnsupported    = -25206
	axNotImplemented       = -25208
	axAPIDisabled          = -25211
	axNoValue              = -25212
	axParamUnsupported     = -25213

	axException = 1 // FZ_AX_EXCEPTION
)

// axError names what an AXError means to fazai. "Not implemented" and "failure" are not taken for
// a refusal: applications also answer them after doing what was asked.
func axError(code int) error {
	switch code {
	case axSuccess:
		return nil
	case axInvalidElement:
		return errGone
	case axCannotComplete:
		return errBusy
	case axAttributeUnsupported, axActionUnsupported, axNoValue, axParamUnsupported:
		return errUnsupported
	case axIllegalArgument:
		return errRefused
	case axAPIDisabled:
		return ErrPermission
	case axException:
		return fmt.Errorf("the Accessibility call raised an exception")
	}
	return fmt.Errorf("the Accessibility call failed (AXError %d)", code)
}
