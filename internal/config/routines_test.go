package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func routine(name string) Routine {
	return Routine{Name: name, Request: "Download the report\nand open it", Steps: []string{`launch_app "firefox"`, "press_keys ctrl+s"}}
}

func TestRoutinesRoundtrip(t *testing.T) {
	st, _ := newStore(t)
	if got, err := st.LoadRoutines(); err != nil || len(got) != 0 {
		t.Fatalf("missing file = %v, %v", got, err)
	}
	rs, err := Routines(nil).Add(routine("  Relatório   semanal "))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveRoutines(rs); err != nil {
		t.Fatal(err)
	}
	got, err := st.LoadRoutines()
	if err != nil || !reflect.DeepEqual(got, Routines{routine("Relatório semanal")}) {
		t.Fatalf("loaded %+v, %v", got, err)
	}
	assertPrivate(t, st.RoutinesPath(), filepath.Dir(st.RoutinesPath()))
}

func TestRoutinesMatch(t *testing.T) {
	rs := Routines{routine("Weekly report"), routine("run tests"), routine("Roda o backup")}
	for text, want := range map[string]string{
		"weekly report":              "Weekly report",
		"  Weekly  Report. ":         "Weekly report",
		"Run weekly report.":         "Weekly report",
		"run routine weekly report":  "Weekly report",
		"Run tests":                  "run tests",
		"run run tests":              "run tests",
		"Roda o backup!":             "Roda o backup",
		"weekly report for March":    "",
		"what is the weekly report?": "",
		"weekly":                     "",
		"run":                        "",
		"run routine":                "",
		"":                           "",
	} {
		r, ok := rs.Match(text)
		if ok != (want != "") || r.Name != want {
			t.Errorf("Match(%q) = %q, %v; want %q", text, r.Name, ok, want)
		}
	}
}

func TestRoutinesAddAndRemove(t *testing.T) {
	rs, err := Routines{routine("a")}.Add(routine("b"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Add(routine("A.")); err == nil {
		t.Error("a routine was replaced by one with the same name")
	}
	got, err := rs.Remove(" A ")
	if err != nil || len(got) != 1 || got[0].Name != "b" || len(rs) != 2 || rs[0].Name != "a" {
		t.Fatalf("Remove = %+v, %v; receiver %+v", got, err, rs)
	}
	if _, err := rs.Remove("c"); err == nil {
		t.Error("removed a routine that isn't there")
	}
}

func TestRoutinesLimits(t *testing.T) {
	var full Routines
	for i := range MaxRoutines {
		var err error
		if full, err = full.Add(routine(strings.Repeat("a", i+1))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := full.Add(routine("one more")); err == nil {
		t.Error("too many routines accepted")
	}
	for name, change := range map[string]func(*Routine){
		"blank name":       func(r *Routine) { r.Name = " " },
		"punctuation name": func(r *Routine) { r.Name = "..." },
		"long name":        func(r *Routine) { r.Name = strings.Repeat("a", MaxRoutineNameLen+1) },
		"no request":       func(r *Routine) { r.Request = " " },
		"long request":     func(r *Routine) { r.Request = strings.Repeat("a", maxRequestLen+1) },
		"escape sequence":  func(r *Routine) { r.Request = "a\x1b[31m" },
		"no steps":         func(r *Routine) { r.Steps = nil },
		"too many steps":   func(r *Routine) { r.Steps = make([]string, MaxRoutineSteps+1) },
		"two-line step":    func(r *Routine) { r.Steps = []string{"a\nb"} },
		"long step":        func(r *Routine) { r.Steps = []string{strings.Repeat("a", MaxRoutineStepLen+1)} },
	} {
		r := routine("x")
		change(&r)
		if _, err := (Routines{}).Add(r); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadRoutinesRejectsBadFiles(t *testing.T) {
	st, _ := newStore(t)
	if err := st.SaveRoutines(nil); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"malformed":    `{"format":1,`,
		"newer format": `{"format":2,"routines":[]}`,
		"no steps":     `{"format":1,"routines":[{"name":"a","request":"b","steps":[]}]}`,
		"same name":    `{"format":1,"routines":[{"name":"a","request":"b","steps":["c"]},{"name":"A","request":"b","steps":["c"]}]}`,
	} {
		if err := os.WriteFile(st.RoutinesPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if rs, err := st.LoadRoutines(); err == nil {
			t.Errorf("%s: loaded %+v", name, rs)
		} else if !strings.Contains(err.Error(), st.RoutinesPath()) {
			t.Errorf("%s: error doesn't name the file: %v", name, err)
		}
	}
}

func TestSaveMemoryRefusesWhatItCouldNotLoad(t *testing.T) {
	st, _ := newStore(t)
	var rs Routines
	for i := range MaxRoutines {
		r := routine(strings.Repeat("a", i+1))
		r.Steps = nil
		for range MaxRoutineSteps {
			r.Steps = append(r.Steps, strings.Repeat("\U0001F600", MaxRoutineStepLen))
		}
		rs = append(rs, r)
	}
	if err := st.SaveRoutines(rs); err == nil {
		t.Fatal("wrote a file over the size LoadRoutines accepts")
	}
	if _, err := os.Stat(st.RoutinesPath()); !os.IsNotExist(err) {
		t.Fatalf("the refused save touched the disk: %v", err)
	}
}
