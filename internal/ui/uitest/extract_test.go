//go:build !windows

package uitest

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tinyPNG is a real encoded PNG; every block payload is valid unless a case
// deliberately corrupts it, so a rejection can't pass for the wrong reason.
var tinyPNG = func() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{0x10, 0x14, 0x18, 0xff})
	img.SetNRGBA(1, 0, color.NRGBA{0xf2, 0xf2, 0xf2, 0xff})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}()

func block(scene, output string, scale int, payload []byte) string {
	return fmt.Sprintf("%sscene=%s output=%s scale=%d\n%s\n%s\n",
		BeginMarker, scene, output, scale, base64.StdEncoding.EncodeToString(payload), EndMarker)
}

func TestExtractRoundTrip(t *testing.T) {
	pngA, pngB := tinyPNG, append(append([]byte{}, tinyPNG...), 0) // trailing junk still decodes
	log := "noise\n" +
		block("hud-idle", "HEADLESS-1", 2, pngA) +
		"more noise\n" +
		block("hud-reply", "HEADLESS-1", 2, pngB)
	dir := t.TempDir()
	trs, err := Extract(strings.NewReader(log), dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(trs) != 2 || trs[0].Scene != "hud-idle" || trs[0].Scale != 2 || trs[1].Scene != "hud-reply" {
		t.Fatalf("transfers: %+v", trs)
	}
	got, err := os.ReadFile(filepath.Join(dir, PNGName("hud-idle", "HEADLESS-1")))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, pngA) {
		t.Errorf("decoded bytes differ")
	}
	if trs[0].Path != filepath.Join(dir, PNGName("hud-idle", "HEADLESS-1")) {
		t.Errorf("unexpected path %s", trs[0].Path)
	}
}

func TestExtractMalformed(t *testing.T) {
	dir := t.TempDir()
	pngLine := base64.StdEncoding.EncodeToString(tinyPNG)
	cases := map[string]string{
		"end without begin": EndMarker + "\n",
		"no frames":         "just a plain log\nwith no blocks\n",
		"missing scale":     BeginMarker + "scene=a output=o\n" + pngLine + "\n" + EndMarker + "\n",
		"missing output":    BeginMarker + "scene=a scale=2\n" + pngLine + "\n" + EndMarker + "\n",
		"unknown field":     BeginMarker + "scene=a output=o scale=2 wat=1\n" + pngLine + "\n" + EndMarker + "\n",
		"bad scale":         BeginMarker + "scene=a output=o scale=2x\n" + pngLine + "\n" + EndMarker + "\n",
		"name escapes dir":  BeginMarker + "scene=../x output=o scale=2\n" + pngLine + "\n" + EndMarker + "\n",
		"unterminated":      BeginMarker + "scene=a output=o scale=2\n" + pngLine + "\n",
		"bad base64":        BeginMarker + "scene=a output=o scale=2\n" + "!!not-base64!!\n" + EndMarker + "\n",
		"not a png":         block("a", "o", 2, []byte("this is not a png")),
		"png then garbage":  block("a", "o", 2, append(append([]byte{}, tinyPNG[:len(tinyPNG)/2]...), 0xde, 0xad)),
	}
	for name, log := range cases {
		if _, err := Extract(strings.NewReader(log), dir); err == nil {
			t.Errorf("%s: malformed stream should fail", name)
		}
	}
}

// TestExtractLog decodes a saved Boat log on demand:
// FAZAI_EXTRACT_LOG=boat.log FAZAI_CAPTURE_DIR=/tmp/fz-ui/B-M1 \
// go test ./internal/ui/uitest -run TestExtractLog -v
func TestExtractLog(t *testing.T) {
	src, dir := os.Getenv("FAZAI_EXTRACT_LOG"), os.Getenv("FAZAI_CAPTURE_DIR")
	if src == "" || dir == "" {
		t.Skip("set FAZAI_EXTRACT_LOG and FAZAI_CAPTURE_DIR to decode a capture log")
	}
	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	trs, err := Extract(f, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range trs {
		if _, err := LoadPNG(tr.Path); err != nil {
			t.Fatalf("decoded %s: %v", tr.Path, err)
		}
		t.Logf("%s output=%s scale=%d -> %s", tr.Scene, tr.Output, tr.Scale, tr.Path)
	}
}
