//go:build windows

package win32

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestBGRAToRGBA(t *testing.T) {
	src := []byte{1, 2, 3, 0, 10, 20, 30, 99}
	dst := make([]byte, len(src))
	bgraToRGBA(dst, src)
	want := []byte{3, 2, 1, 255, 30, 20, 10, 255}
	for i := range want {
		if dst[i] != want[i] {
			t.Fatalf("got %v, want %v", dst, want)
		}
	}
}

func TestParseID(t *testing.T) {
	if h, err := parseID("win32:1a2b"); err != nil || h != 0x1a2b {
		t.Fatalf("parseID = %#x, %v", h, err)
	}
	for _, bad := range []string{"1a2b", "win32:", "win32:zz", "win32:0", "niri:5"} {
		if _, err := parseID(bad); err == nil {
			t.Errorf("parseID(%q) accepted", bad)
		}
	}
}

func TestStructSizes(t *testing.T) {
	// SendInput rejects a cbSize that is not sizeof(INPUT), 40 bytes on 64-bit Windows.
	if s := sizeofInput(); s != 40 {
		t.Fatalf("INPUT is %d bytes, want 40", s)
	}
}

// TestLiveRead reads the real desktop (monitors, windows, one capture held in memory). It sends no
// input. Opt in with FAZAI_LIVE_WIN32=1.
func TestLiveRead(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_WIN32") == "" {
		t.Skip("set FAZAI_LIVE_WIN32=1")
	}
	_ = EnableDPIAwareness()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var s Screen
	outs, err := s.Outputs(ctx)
	if err != nil || len(outs) == 0 {
		t.Fatalf("outputs %v, %v", outs, err)
	}
	for _, o := range outs {
		t.Logf("output %s %+v focused=%v", o.Name, o.Logical, o.Focused)
	}
	start := time.Now()
	c, err := s.Capture(ctx, outs[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	b := c.Image.Bounds()
	if float64(b.Dx()) != outs[0].Logical.W || float64(b.Dy()) != outs[0].Logical.H {
		t.Fatalf("capture %v for output %+v", b, outs[0].Logical)
	}
	t.Logf("capture %dx%d in %v", b.Dx(), b.Dy(), time.Since(start))
	ws, err := NewWindows(nil).List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d switchable windows", len(ws))
	in, cp := ProbeCapabilities(ctx)
	t.Logf("probe input=%v capture=%v", in, cp)
}
