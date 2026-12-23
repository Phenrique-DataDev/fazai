//go:build linux

package pointergtk

import (
	"testing"

	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
)

func TestPopupTargetZeroGTKObjectsAreInert(t *testing.T) {
	target := &popupTarget{widget: &gtk.Widget{}, surface: &gdk.Surface{}}
	if target.needsClose() {
		t.Fatal("zero GTK objects need closing")
	}
	target.close()
	if !target.unmapped() {
		t.Fatal("zero GTK objects are not treated as unmapped")
	}
	if err := verifyPopupsUnmapped([]*popupTarget{nil, target}); err != nil {
		t.Fatalf("zero popup targets: %v", err)
	}
}

func TestPopupDismissalBlocksReentrantApply(t *testing.T) {
	calls := 0
	var got error
	pending := &pendingApply{
		popupClose: true,
		done: func(err error) {
			calls++
			got = err
		},
	}
	p := &Participant{pending: pending}
	p.continueApply(pending)
	if calls != 0 {
		t.Fatalf("continueApply finished %d times during popup dismissal, want 0", calls)
	}
	if p.pending != pending {
		t.Fatal("continueApply consumed the pending apply during popup dismissal")
	}
	pending.popupClose = false
	p.continueApply(pending)
	if calls != 1 {
		t.Fatalf("continueApply finish calls after dismissal = %d, want 1", calls)
	}
	if got != nil {
		t.Fatalf("continueApply finish error = %v, want nil", got)
	}
	if p.pending != nil {
		t.Fatal("pending apply survived completion")
	}
}
