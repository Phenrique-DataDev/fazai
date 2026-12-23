package winhud

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

func TestDrawListInPixels(t *testing.T) {
	list := &scene.DrawList{
		Output: "a", Dim: true,
		Items: []scene.Item{{
			ID: "1", Rect: desktop.Rect{X: 1, Y: 2, W: 3, H: 4}, From: desktop.Point{X: 5, Y: 6}, To: desktop.Point{X: 7, Y: 8},
			HeadL: desktop.Point{X: 9, Y: 10}, HeadR: desktop.Point{X: 11, Y: 12}, Text: "label",
		}},
		Holes: []desktop.Rect{{X: 1, Y: 1, W: 1, H: 1}},
	}
	for _, per := range []float64{0, 1} {
		if got := (display{Per: per}).inPixels(list); got != list {
			t.Errorf("per %v: a list already in pixels was copied", per)
		}
	}
	if (display{Per: 2}).inPixels(nil) != nil {
		t.Error("no list became one")
	}
	got := display{Per: 2}.inPixels(list)
	want := scene.Item{
		ID: "1", Rect: desktop.Rect{X: 2, Y: 4, W: 6, H: 8}, From: desktop.Point{X: 10, Y: 12}, To: desktop.Point{X: 14, Y: 16},
		HeadL: desktop.Point{X: 18, Y: 20}, HeadR: desktop.Point{X: 22, Y: 24}, Text: "label",
	}
	if got.Items[0] != want || got.Holes[0] != (desktop.Rect{X: 2, Y: 2, W: 2, H: 2}) || !got.Dim || got.Output != "a" {
		t.Errorf("scaled to %+v", got)
	}
	if list.Items[0].Rect.X != 1 || list.Holes[0].X != 1 {
		t.Error("the scene's own list was changed")
	}
}
