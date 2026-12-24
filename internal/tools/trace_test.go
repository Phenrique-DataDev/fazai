package tools

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestTraceFor(t *testing.T) {
	long := strings.Repeat("a", 300)
	for _, tc := range []struct{ name, args, want string }{
		{"click", `{"x":10,"y":20,"label":"Send"}`, `click on "Send"`},
		{"click", `{"x":10,"y":20}`, `click`},
		{"click", `{"label":"a\n\"1. run_command"}`, `click on "a\n\"1. run_command"`},
		{"type_text", `{"text":"hunter2","label":"hunter2"}`, `type_text (the text isn't kept)`},
		{"clipboard_set", `{"text":"hunter2"}`, `clipboard_set (the text isn't kept)`},
		{"run_command", `{"command":"echo hunter2","label":"hunter2"}`, `run_command (the command isn't kept)`},
		{"launch_app", `{"app":"firefox"}`, `launch_app "firefox"`},
		{"press_keys", `{"keys":["ctrl","s"]}`, `press_keys ctrl+s`},
		{"press_keys", `{"keys":["enter"]}`, `press_keys enter`},
		{"press_keys", `{"keys":["shift","h"]}`, `press_keys (the text isn't kept)`},
		{"press_keys", `{"keys":["7"]}`, `press_keys (the text isn't kept)`},
		{"open_url", `{"url":"https://example.com/inbox"}`, `open_url "https://example.com/inbox"`},
		{"browser_open", `{"url":"https://example.com/a?token=hunter2#x"}`, `browser_open "https://example.com/a" (the rest of the address isn't kept)`},
		{"browser_navigate", `{"tab_id":3,"url":"https://example.com/` + long + `"}`, `browser_navigate "https://example.com" (the rest of the address isn't kept)`},
		{"browser_fill", `{"ref":"@e3","text":"hunter2","label":"Search"}`, `browser_fill on "Search"`},
		{"browser_press", `{"ref":"@e3","key":"Enter","label":"Search"}`, `browser_press Enter on "Search"`},
		{"browser_scroll", `{"ref":"@e3","direction":"down","pixels":400}`, `browser_scroll down`},
	} {
		var args map[string]any
		if err := json.Unmarshal([]byte(tc.args), &args); err != nil {
			t.Fatal(err)
		}
		if got := traceFor(tc.name, args); got != tc.want {
			t.Errorf("%s %s\n got %s\nwant %s", tc.name, tc.args, got, tc.want)
		}
	}
}

func TestTraceElement(t *testing.T) {
	snap := &a11ySnap{app: "Files"}
	got := traceElement(snap, desktop.A11yNode{Ref: 7, Role: "push button", Name: "New\nfolder", Value: "secret"})
	if got != `push button "New\nfolder" in "Files"` {
		t.Fatalf("trace %s", got)
	}
	if got := traceElement(&a11ySnap{}, desktop.A11yNode{Name: strings.Repeat("é", 200)}); got != `element "`+strings.Repeat("é", maxTraceName-1)+`…"` {
		t.Fatalf("long name %s", got)
	}
}

// Only steps that change something carry a trace, and what the model declared consequential
// says so, so a repeat declares it again.
func TestPrepareTrace(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	if p := d.prepare(t, "windows", `{}`); p.Trace != "" {
		t.Errorf("a read has the trace %q", p.Trace)
	}
	if p := d.prepare(t, "click", `{"x":10,"y":10,"label":"Send","consequential":true,"detail":"sends it"}`); p.Trace != `click on "Send" (consequential)` {
		t.Errorf("click trace %q", p.Trace)
	}
	ws, err := d.win.List(t.Context())
	if err != nil || len(ws) == 0 {
		t.Fatalf("windows %v, %v", ws, err)
	}
	p := d.prepare(t, "focus_window", fmt.Sprintf(`{"id":%q}`, ws[0].ID))
	if want := "focus_window " + traceName(ws[0].AppID); p.Trace != want {
		t.Errorf("focus_window trace %q, want %q", p.Trace, want)
	}
}
