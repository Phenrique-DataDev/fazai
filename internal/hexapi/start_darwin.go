package hexapi

import (
	"os/exec"
	"time"
)

// defaultStartTimeout bounds `hex start` and the wait until Hex answers. Starting the app itself
// may take the 20 s Hex allows for it on macOS.
const defaultStartTimeout = 25 * time.Second

// hexAppCLI is the command inside the app, which nothing puts on PATH unless Homebrew installed it.
const hexAppCLI = "/Applications/Hex.app/Contents/MacOS/hex"

func findHex() (string, error) { return lookHex(hexAppCLI) }

func lookHex(app string) (string, error) {
	p, err := exec.LookPath("hex")
	if err == nil {
		return p, nil
	}
	if p, aerr := exec.LookPath(app); aerr == nil {
		return p, nil
	}
	return "", err
}
