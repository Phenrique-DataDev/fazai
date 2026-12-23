//go:build linux

package hud

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
)

func TestCapsuleInputRegion(t *testing.T) {
	empty, err := capsuleInputRegion(layout.Rect{})
	if err != nil {
		t.Fatalf("empty region: %v", err)
	}
	if !empty.IsEmpty() {
		t.Fatal("zero capsule bounds produced a non-empty input region")
	}

	region, err := capsuleInputRegion(layout.Rect{X: 11, Y: 7, W: 23, H: 17})
	if err != nil {
		t.Fatalf("capsule region: %v", err)
	}
	if region.IsEmpty() {
		t.Fatal("capsule region is empty")
	}
	if got := region.NumRectangles(); got != 1 {
		t.Fatalf("rectangles = %d, want 1", got)
	}
	rect := region.Rectangle(0)
	if rect.X != 11 || rect.Y != 7 || rect.Width != 23 || rect.Height != 17 {
		t.Fatalf("rectangle = %+v, want {11 7 23 17}", rect)
	}
	for _, p := range []struct {
		x, y int
		in   bool
	}{
		{11, 7, true},
		{33, 23, true},
		{10, 7, false},
		{11, 6, false},
		{34, 23, false},
		{33, 24, false},
	} {
		if got := region.ContainsPoint(p.x, p.y); got != p.in {
			t.Errorf("contains(%d,%d) = %v, want %v", p.x, p.y, got, p.in)
		}
	}
}
