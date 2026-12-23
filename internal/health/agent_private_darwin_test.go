package health

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

func TestDefaultPrivateTreeIsInCaches(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree, err := defaultPrivateTree([]string{"HOME=" + home})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, "Library", "Caches", "fazai", "private"); filepath.Dir(tree.Root()) != want {
		t.Errorf("root %s is not in %s", tree.Root(), want)
	}
	if err := tree.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree.Root()); !os.IsNotExist(err) {
		t.Errorf("root remains: %v", err)
	}
	if tree, err := defaultPrivateTree([]string{}); err == nil {
		_ = tree.Remove()
		t.Error("made a tree without a home folder")
	}
}

// OpenCode is refused without looking for it or starting it.
func TestOpenCodeProbeRefusesOnMac(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	res := AgentProbe(core.AgentOpenCode).Run(context.Background())
	if len(res) != 1 || res[0].Status != Failed || res[0].Label != "OpenCode" || !strings.Contains(res[0].Summary, "isn't supported on macOS") {
		t.Fatalf("%+v", res)
	}
}

func TestCodexTooNewOnMac(t *testing.T) {
	fake := &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
		return []byte("codex-cli 99.0.0\n"), nil, nil
	}}
	r := checkCodex(context.Background(), CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	})
	if r.Status != Failed || !strings.Contains(r.Summary, "hasn't been checked") || len(fake.calls) != 1 {
		t.Fatalf("%+v after %d calls", r, len(fake.calls))
	}
}
