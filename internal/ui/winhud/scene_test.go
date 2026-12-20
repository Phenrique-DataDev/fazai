package winhud

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// mono measures every rune as 7 px (title) or 6 px (detail).
func mono(s string, f fontKind) int {
	n := utf8.RuneCountInString(s)
	if f == fontTitle {
		return 7 * n
	}
	return 6 * n
}

func TestComposeStates(t *testing.T) {
	cases := []struct {
		name string
		v    hudmodel.View
		want string
	}{
		{"hidden", hudmodel.View{Visible: false, State: core.StateThinking}, "0x0"},
		{"listening", hudmodel.View{Visible: true, State: core.StateListening, Stable: "open the", Tentative: "browser"},
			"200x60 [Listening…] [open the browser] <Stop>"},
		{"acting", hudmodel.View{Visible: true, State: core.StateActing, HasStep: true, StepCount: 2, Step: hudmodel.Step{Title: "Clicking Save"}},
			"200x60 [Working…] [Step 2 · Clicking Save] <Stop>"},
		{"approval", hudmodel.View{Visible: true, State: core.StateWaiting, HasApproval: true, Approval: hudmodel.Approval{ID: "a1", Title: "Run ls", Risk: "runs a command"}},
			"280x60 [Approval needed] [Run ls · runs a command] <Deny> <Allow>"},
		{"answered approval has no buttons", hudmodel.View{Visible: true, State: core.StateWaiting, HasApproval: true, Approval: hudmodel.Approval{ID: "a1", Title: "Run ls", Answered: true}},
			"213x60 [Approval needed] [Run ls] <Stop>"},
		{"paused", hudmodel.View{Visible: true, State: core.StatePaused},
			"242x60 [Paused] [You took over the mouse or keyboard] <Stop> <Resume>"},
		{"done", hudmodel.View{Visible: true, State: core.StateDone, AssistantMessage: "All set.\nSaved."},
			"200x60 [Done] [All set. Saved.] <Close>"},
		{"notice outside a turn", hudmodel.View{Visible: true, State: core.StateIdle, Notice: "Takeover detection is off"},
			"249x40 [Takeover detection is off] <Close>"},
	}
	for _, c := range cases {
		got := compose(c.v, mono, 1920).String()
		if got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestComposeFitsLongTextAndNarrowMonitors(t *testing.T) {
	v := hudmodel.View{Visible: true, State: core.StateDone, AssistantMessage: strings.Repeat("word ", 200)}
	s := compose(v, mono, 1920)
	if s.w != maxW {
		t.Errorf("width %d, want the cap %d", s.w, maxW)
	}
	for _, tx := range s.texts {
		if mono(tx.s, tx.font) > s.w-2*padX {
			t.Errorf("%q overflows the capsule", tx.s)
		}
	}
	if d := s.texts[1].s; !strings.HasSuffix(d, "…") || strings.HasSuffix(d, " …") {
		t.Errorf("detail %q is not cut cleanly", d)
	}
	if s = compose(v, mono, 300); s.w > 300-2*edgeMargin {
		t.Errorf("capsule %d wide on a 300 px monitor", s.w)
	}
}

func TestHitTestsButtons(t *testing.T) {
	v := hudmodel.View{Visible: true, State: core.StateWaiting, HasApproval: true, Approval: hudmodel.Approval{ID: "a1", Title: "Send"}}
	s := compose(v, mono, 1920)
	allow := s.buttons[1]
	if b, ok := s.hit(allow.r.X+1, allow.r.Y+1); !ok || b.act != actAllow {
		t.Errorf("hit inside Allow = %v %v", b.act, ok)
	}
	if _, ok := s.hit(s.dot.X, s.dot.Y); ok {
		t.Error("the status dot is not a button")
	}
	for i := 1; i < len(s.buttons); i++ {
		a, b := s.buttons[i-1].r, s.buttons[i].r
		if a.X+a.W > b.X {
			t.Errorf("buttons overlap: %+v %+v", a, b)
		}
	}
}

func TestListeningShowsNewestWords(t *testing.T) {
	v := hudmodel.View{Visible: true, State: core.StateListening, Stable: strings.Repeat("a", 500) + " end"}
	if d := detail(v); !strings.HasPrefix(d, "…") || !strings.HasSuffix(d, " end") {
		t.Errorf("detail %q", d[:20])
	}
}
