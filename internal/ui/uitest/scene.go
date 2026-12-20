//go:build !windows

package uitest

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Capture is one grim PNG taken for a scene on one output.
type Capture struct {
	Scene   string
	Output  string
	Path    string
	Sum     [sha256.Size]byte // PNG bytes, for stale-frame detection
	Sampler *Sampler
}

// PNGName is the file name live-capture.sh and Extract use for one capture.
func PNGName(scene, output string) string { return scene + "." + output + ".png" }

// LoadCapture reads dir/<scene>.<output>.png. A missing file or an image that
// is not a decodable PNG is an error naming the scene and output.
func LoadCapture(dir, scene, output string) (Capture, error) {
	c := Capture{Scene: scene, Output: output, Path: filepath.Join(dir, PNGName(scene, output))}
	raw, err := os.ReadFile(c.Path)
	if err != nil {
		return c, fmt.Errorf("scene %s output %s: %w", scene, output, err)
	}
	c.Sum = sha256.Sum256(raw)
	s, err := LoadPNG(c.Path)
	if err != nil {
		return c, fmt.Errorf("scene %s output %s: %w", scene, output, err)
	}
	c.Sampler = s
	return c, nil
}

// LoadScene reads every expected output for a scene; any missing output fails.
func LoadScene(dir, scene string, outputs ...string) ([]Capture, error) {
	out := make([]Capture, 0, len(outputs))
	for _, o := range outputs {
		c, err := LoadCapture(dir, scene, o)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// RequireFresh fails when cur is byte-identical to prev: the compositor did
// not present a new frame (or the capture ran before the UI redrew), so the
// PNG cannot prove the scene. Callers pick pairs that should visibly differ.
func RequireFresh(prev, cur Capture) error {
	if cur.Sum == prev.Sum {
		return fmt.Errorf("scene %s output %s: stale frame, identical to scene %s", cur.Scene, cur.Output, prev.Scene)
	}
	return nil
}
