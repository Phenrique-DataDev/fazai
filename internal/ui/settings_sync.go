//go:build linux

package ui

import "github.com/nathabonfim59/fazai/internal/core"

// settingsSync remembers which settings effects are already on screen. A successful save and
// its EvSettings echo can arrive through both host hooks, so effective values are compared
// before touching the HUD or clearing the overlay again.
type settingsSync struct {
	edge    core.HUDEdge
	overlay bool
	yolo    bool
}

type settingsChange struct {
	edge           core.HUDEdge
	edgeChanged    bool
	overlay        bool
	overlayChanged bool
	yolo           bool
	yoloChanged    bool
}

// seedSettingsSync records the activation snapshot that HUD construction, overlay attach and
// the hudmodel seed share, so the first later snapshot only reports a diff.
func seedSettingsSync(s core.Settings) settingsSync {
	return settingsSync{
		edge:    hudEdge(s),
		overlay: s.ShowOverlay,
		yolo:    s.Approvals == core.ApproveYolo,
	}
}

func (s *settingsSync) apply(next core.Settings) settingsChange {
	derived := seedSettingsSync(next)
	change := settingsChange{
		edge:           derived.edge,
		edgeChanged:    derived.edge != s.edge,
		overlay:        derived.overlay,
		overlayChanged: derived.overlay != s.overlay,
		yolo:           derived.yolo,
		yoloChanged:    derived.yolo != s.yolo,
	}
	*s = derived
	return change
}
