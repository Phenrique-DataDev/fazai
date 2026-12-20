//go:build !windows

package uitest

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Markers bracket every PNG in live-capture.sh output so captures survive a
// trip through Boat's stdout: BEGIN carries key=value metadata, the next line
// is one base64 blob, END closes the block.
const (
	BeginMarker = "### FAZAI-PNG-BEGIN "
	EndMarker   = "### FAZAI-PNG-END"
)

// Transfer is one decoded PNG block from the capture stream.
type Transfer struct {
	Scene  string
	Output string
	Scale  int
	Path   string // file written under the destination directory
}

var nameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// Extract decodes every marked PNG block in r (a saved Boat log) into dir as
// <scene>.<output>.png and returns the transfers in order. Malformed blocks
// fail rather than silently dropping captures.
func Extract(r io.Reader, dir string) ([]Transfer, error) {
	var out []Transfer
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 64<<20) // HiDPI PNGs base64 into long lines
	line := 0
	for sc.Scan() {
		line++
		l := sc.Text()
		if l == EndMarker {
			return nil, fmt.Errorf("extract: line %d: %s without begin", line, EndMarker)
		}
		if !strings.HasPrefix(l, BeginMarker) {
			continue
		}
		tr, err := parseBegin(strings.TrimPrefix(l, BeginMarker))
		if err != nil {
			return nil, fmt.Errorf("extract: line %d: %w", line, err)
		}
		var data strings.Builder
		for {
			if !sc.Scan() {
				return nil, fmt.Errorf("extract: %s.%s: unterminated block", tr.Scene, tr.Output)
			}
			line++
			l = sc.Text()
			if l == EndMarker {
				break
			}
			data.WriteString(l)
		}
		raw, err := base64.StdEncoding.DecodeString(data.String())
		if err != nil {
			return nil, fmt.Errorf("extract: %s.%s: bad base64: %w", tr.Scene, tr.Output, err)
		}
		if _, err := png.Decode(bytes.NewReader(raw)); err != nil {
			return nil, fmt.Errorf("extract: %s.%s: payload is not a PNG: %w", tr.Scene, tr.Output, err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		tr.Path = filepath.Join(dir, PNGName(tr.Scene, tr.Output))
		if err := os.WriteFile(tr.Path, raw, 0o644); err != nil {
			return nil, err
		}
		out = append(out, tr)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("extract: no captures found")
	}
	return out, nil
}

func parseBegin(fields string) (Transfer, error) {
	var tr Transfer
	for _, f := range strings.Fields(fields) {
		k, v, ok := strings.Cut(f, "=")
		if !ok {
			return tr, fmt.Errorf("bad field %q", f)
		}
		switch k {
		case "scene":
			tr.Scene = v
		case "output":
			tr.Output = v
		case "scale":
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return tr, fmt.Errorf("bad scale %q", v)
			}
			tr.Scale = n
		default:
			return tr, fmt.Errorf("unknown field %q", k)
		}
	}
	if !nameRe.MatchString(tr.Scene) || !nameRe.MatchString(tr.Output) {
		return tr, fmt.Errorf("bad scene or output name %q %q", tr.Scene, tr.Output)
	}
	if tr.Scale == 0 {
		return tr, fmt.Errorf("missing scale")
	}
	return tr, nil
}
