//go:build darwin && cgo

package cocoa

import (
	"slices"
	"testing"
)

func testLook() PromptLook {
	return PromptLook{
		Plate: 0x101010, Border: 0x303030, Text: 0xf0f0f0, Muted: 0x909090,
		Radius: 12, Inset: 16, Size: 15, Placeholder: "Type a request…", Name: "fazai",
	}
}

// The prompt is made, drawn into memory and answered without ever being shown.
func TestPromptHidden(t *testing.T) {
	var sent []string
	left := 0
	var pix []byte
	var w, h int
	var failed error
	onMain(func() {
		p, err := NewPrompt(testLook(), PromptEvents{
			Allow: func(Input) bool { return true },
			Send:  func(s string) { sent = append(sent, s) },
			Leave: func() { left++ },
		})
		if err != nil {
			failed = err
			return
		}
		if visible, key, err := p.Hide(); visible || key || err != nil {
			t.Errorf("a new prompt is visible %t, key %t, %v", visible, key, err)
		}
		p.enter("envie a declaração 👍", false)
		p.enter("draft", true)
		if err := p.Clear(); err != nil {
			t.Error(err)
		}
		pix, w, h, failed = p.draw(300, 48, 2)
		p.Close()
		p.Close()
		if _, _, err := p.Hide(); err == nil {
			t.Error("a closed prompt still answers")
		}
		if len(prompts) != 0 || len(filters) != 0 {
			t.Errorf("%d prompts and %d filters are left", len(prompts), len(filters))
		}
	})
	if failed != nil {
		t.Fatal(failed)
	}
	if !slices.Equal(sent, []string{"envie a declaração 👍"}) || left != 1 {
		t.Errorf("sent %q, left %d times", sent, left)
	}
	at := func(x, y int) []byte { i := (y*w + x) * 4; return pix[i : i+4] }
	if c := at(0, 0); c[3] > 40 {
		t.Errorf("the corner is not round: %v", c)
	}
	if c := at(w-20, h/2); c[3] != 255 || c[0] > 0x20 {
		t.Errorf("the plate is %v", c)
	}
	lit := 0
	for y := range h {
		for x := 32; x < w/2+100; x++ {
			if y > 8 && y < h-8 && at(x, y)[1] > 0x60 {
				lit++
			}
		}
	}
	if lit < 100 {
		t.Errorf("only %d pixels of the hint are drawn", lit)
	}
}

func TestInputFilterFailsClosed(t *testing.T) {
	onMain(func() {
		if fz_ui_go_input(1<<40, 0, 0, 0) != 0 {
			t.Error("a window nobody registered handles input")
		}
		if _, err := NewPrompt(testLook(), PromptEvents{}); err == nil {
			t.Error("a prompt without callbacks was made")
		}
		if _, err := NewHotKey(Key{}, nil); err == nil {
			t.Error("a shortcut that does nothing was registered")
		}
	})
}
