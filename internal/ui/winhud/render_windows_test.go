//go:build windows

package winhud

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// TestRenderStates paints the capsule for each state off screen (GDI memory DCs, no window) and
// checks the pixels are sane. FAZAI_HUD_PNG_DIR saves the frames for a visual review.
func TestRenderStates(t *testing.T) {
	views := map[string]hudmodel.View{
		"listening": {Visible: true, State: core.StateListening, Stable: "abre o navegador e", Tentative: "procura"},
		"acting":    {Visible: true, State: core.StateActing, HasStep: true, StepCount: 3, Step: hudmodel.Step{Title: "Clicking “Save”"}},
		"approval":  {Visible: true, State: core.StateWaiting, HasApproval: true, Approval: hudmodel.Approval{ID: "a", Title: "Send the email to Ana", Risk: "sends"}},
		"paused":    {Visible: true, State: core.StatePaused},
		"done":      {Visible: true, State: core.StateDone, AssistantMessage: "Pronto: salvei o arquivo em Documentos."},
		"error":     {Visible: true, State: core.StateError, Error: "Claude Code isn't signed in"},
	}
	dir := os.Getenv("FAZAI_HUD_PNG_DIR")
	for _, scale := range []float64{1, 1.5} {
		tr, err := newTextRenderer(scale)
		if err != nil {
			t.Fatal(err)
		}
		u := &UI{scale: scale, text: tr}
		for name, v := range views {
			s := compose(v, tr.measure, 1920)
			c := u.paint(s)
			// The plate is opaque in the middle and transparent at the rounded corner.
			if a := c.pix[((c.h/2)*c.w+c.w/2)*4+3]; a < 240 {
				t.Errorf("%s@%v: middle alpha %d", name, scale, a)
			}
			if a := c.pix[3]; a != 0 {
				t.Errorf("%s@%v: corner alpha %d", name, scale, a)
			}
			// Text was drawn: some pixel in the title box is brighter than the plate.
			bright := false
			for y := 0; y < int(float64(islandH)*scale) && !bright; y++ {
				for x := 0; x < c.w; x++ {
					if i := (y*c.w + x) * 4; c.pix[i+1] > 0x80 {
						bright = true
						break
					}
				}
			}
			if !bright {
				t.Errorf("%s@%v: no text on the capsule", name, scale)
			}
			if dir != "" {
				save(t, filepath.Join(dir, name+"@"+map[float64]string{1: "1x", 1.5: "1.5x"}[scale]+".png"), c)
			}
		}
		tr.free()
	}
}

// save writes a premultiplied BGRA canvas over a mid-gray desktop as a PNG.
func save(t *testing.T, path string, c *canvas) {
	img := image.NewRGBA(image.Rect(0, 0, c.w+16, c.h+16))
	for i := range img.Pix {
		img.Pix[i] = 0x70
		if i%4 == 3 {
			img.Pix[i] = 0xff
		}
	}
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			s := (y*c.w + x) * 4
			d := ((y+8)*img.Stride + (x+8)*4)
			a := float64(c.pix[s+3]) / 255
			img.Pix[d] = uint8(float64(c.pix[s+2]) + float64(img.Pix[d])*(1-a))
			img.Pix[d+1] = uint8(float64(c.pix[s+1]) + float64(img.Pix[d+1])*(1-a))
			img.Pix[d+2] = uint8(float64(c.pix[s]) + float64(img.Pix[d+2])*(1-a))
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}
