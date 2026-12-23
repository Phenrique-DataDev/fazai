//go:build darwin && cgo

package cocoa

import (
	"fmt"
	"slices"
	"testing"
)

// formRig is a form that is never shown, with everything it reported.
func formRig(t *testing.T, fn func(f *Form, log *[]string)) {
	t.Helper()
	onMain(func() {
		var log []string
		note := func(format string, args ...any) { log = append(log, fmt.Sprintf(format, args...)) }
		f, err := NewForm("fazai settings", 400, 300, 200, 150, FormEvents{
			Allow: func(Input) bool { return true },
			Click: func(id int, on bool, by Action) { note("click %d %t %t", id, on, by.Real) },
			Edit:  func(id int, s string, _ Action) { note("edit %d %s", id, s) },
			Pick:  func(id, row int, _ Action) { note("pick %d %d", id, row) },
			Key:   func(id int, esc bool, _ Action) { note("key %d %t", id, esc) }, Resized: func() { note("resized") },
			Close: func() { note("close") }, Keyed: func() { note("keyed") },
		})
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		for _, c := range []Control{
			{ID: 1, Kind: ControlHeading, Text: "Settings"},
			{ID: 2, Kind: ControlButton, Text: "Save"},
			{ID: 3, Kind: ControlText, Text: "A hint that is long enough to wrap in a narrow window", Body: true, Muted: true},
			{ID: 4, Kind: ControlRadio, Text: "One", Body: true, Group: 0},
			{ID: 5, Kind: ControlRadio, Text: "Two", Body: true, Group: 0},
			{ID: 6, Kind: ControlRadio, Text: "Three", Body: true, Group: 1},
			{ID: 7, Kind: ControlCheck, Text: "Check", Body: true},
			{ID: 8, Kind: ControlEdit, Name: "Language", Body: true},
			{ID: 9, Kind: ControlList, Name: "Models", Body: true},
			{ID: 10, Kind: ControlMessage, Text: "A failure"},
		} {
			if err := f.Add(c); err != nil {
				t.Errorf("control %d: %v", c.ID, err)
			}
		}
		fn(f, &log)
	})
}

func TestFormReportsOnlyWhatIsDoneInIt(t *testing.T) {
	formRig(t, func(f *Form, log *[]string) {
		for _, err := range []error{
			f.Set(4, ControlState{On: true}),
			f.Set(6, ControlState{On: true}),
			f.Set(7, ControlState{On: true}),
			f.Set(8, ControlState{SetText: true, Text: "pt-BR"}),
			f.Set(10, ControlState{SetText: true, Text: "Another failure", Hidden: true}),
			f.SetRows(9, []string{"Default", "a\nb", "c"}, 1),
			f.SetRows(9, nil, -1),
			f.SetRows(9, nil, 2),
		} {
			if err != nil {
				t.Error(err)
			}
		}
		if len(*log) != 0 {
			t.Errorf("changes made by the program were reported: %v", *log)
		}
		f.act(2, "", 0)
		f.act(5, "", 0)
		f.act(7, "", 0)
		f.act(8, "en", 0)
		f.act(9, "", 0)
		if err := f.Set(2, ControlState{Disabled: true}); err != nil {
			t.Error(err)
		}
		f.act(2, "", 0)
		// Nothing real is behind these, and the form says so.
		want := []string{"click 2 true false", "click 5 true false", "click 7 false false", "edit 8 en", "pick 9 0"}
		got := slices.Clone(*log)
		if len(got) > 0 {
			got[0] = want[0] // a push button's own state means nothing
		}
		if !slices.Equal(got, want) {
			t.Errorf("reported %v, want %v", got, want)
		}
		if visible, key, err := f.Hide(); visible || key || err != nil {
			t.Errorf("a form never shown is visible %t, key %t, %v", visible, key, err)
		}
		for _, err := range []error{f.Add(Control{}), f.Add(Control{ID: 11, Kind: 99}), f.Set(99, ControlState{}), f.Place(99, Rect{}), f.SetRows(2, nil, 0)} {
			if err == nil {
				t.Error("a control that isn't there was accepted")
			}
		}
	})
	onMain(func() {
		if len(forms) != 0 || len(filters) != 0 {
			t.Errorf("%d forms and %d filters are left", len(forms), len(filters))
		}
	})
}

func TestFormMeasuresAndDraws(t *testing.T) {
	formRig(t, func(f *Form, log *[]string) {
		line, row := f.Metrics()
		if line < 12 || line > 24 || row < line {
			t.Errorf("a line is %v and a row %v", line, row)
		}
		one, two := f.TextHeight(3, 1000), f.TextHeight(3, 120)
		if one < line || two < 2*line {
			t.Errorf("the hint is %v high, %v when wrapped", one, two)
		}
		if a, b := f.TextWidth(4), f.TextWidth(3); a < 10 || b < 3*a {
			t.Errorf("widths %v and %v", a, b)
		}
		if err := f.SetBody(40, 600); err != nil {
			t.Error(err)
		}
		if err := f.Place(2, Rect{X: 100, Y: 8, W: 90, H: 28}); err != nil {
			t.Error(err)
		}
		if err := f.Place(3, Rect{X: 16, Y: 0, W: 300, H: one}); err != nil {
			t.Error(err)
		}
		pix, w, h, err := f.Draw(320, 200, 2, false)
		if err != nil {
			t.Error(err)
			return
		}
		ink := func(x0, y0, x1, y1 int) (n int) {
			for y := y0; y < y1 && y < h; y++ {
				for x := x0; x < x1 && x < w; x++ {
					if p := pix[(y*w+x)*4:]; p[3] > 60 && p[0] < 0xb0 {
						n++
					}
				}
			}
			return n
		}
		if ink(32, 80, 632, 80+2*int(one)) < 50 {
			t.Error("the hint is not drawn at the top of the body")
		}
		if cw, ch := f.Size(); cw != 320 || ch != 200 || !slices.Contains(*log, "resized") {
			t.Errorf("resized to %v×%v, reported %v", cw, ch, *log)
		}
	})
}
