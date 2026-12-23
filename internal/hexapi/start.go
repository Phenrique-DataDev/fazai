//go:build !darwin

package hexapi

import (
	"os/exec"
	"time"
)

// defaultStartTimeout bounds `hex start` and the wait until Hex answers.
const defaultStartTimeout = 5 * time.Second

func findHex() (string, error) { return exec.LookPath("hex") }
