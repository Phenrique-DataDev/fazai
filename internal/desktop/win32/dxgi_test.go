//go:build windows

package win32

import (
	"context"
	"image"
	"os"
	"testing"
	"time"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

func TestDXGIStructSizes(t *testing.T) {
	// The sizes the DXGI and D3D11 headers give on 64-bit Windows; a wrong layout would make the
	// driver write past the Go value.
	for name, got := range map[string]uintptr{
		"DXGI_OUTPUT_DESC":         unsafe.Sizeof(dxgiOutputDesc{}),
		"DXGI_OUTDUPL_DESC":        unsafe.Sizeof(dxgiOutduplDesc{}),
		"D3D11_TEXTURE2D_DESC":     unsafe.Sizeof(d3d11Texture2DDesc{}),
		"D3D11_MAPPED_SUBRESOURCE": unsafe.Sizeof(d3d11Mapped{}),
	} {
		want := map[string]uintptr{"DXGI_OUTPUT_DESC": 96, "DXGI_OUTDUPL_DESC": 36, "D3D11_TEXTURE2D_DESC": 44, "D3D11_MAPPED_SUBRESOURCE": 16}[name]
		if got != want {
			t.Errorf("%s is %d bytes, want %d", name, got, want)
		}
	}
	if unsafe.Sizeof(dxgiFrameInfo{}) < 48 {
		t.Error("DXGI_OUTDUPL_FRAME_INFO buffer is smaller than 48 bytes")
	}
}

// dxgiUnavailable skips in Windows Sandbox and remote sessions, which may refuse Desktop
// Duplication on any frame (seen in the sandbox: INVALID_CALL or ACCESS_LOST, sometimes after a
// good first frame). Capture then uses GDI, which TestLiveRead covers. Elsewhere it fails.
func dxgiUnavailable(t *testing.T, name string, err error) {
	t.Helper()
	if remote, _, _ := procGetSystemMetrics.Call(smRemoteSession); remote != 0 || winsys.InWindowsSandbox() {
		t.Skipf("%s: DXGI unavailable in this session, GDI is used: %v", name, err)
	}
	t.Fatalf("%s: %v", name, err)
}

func TestRetryDelayBacksOff(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute}
	for i, w := range want {
		if got := retryDelay(i + 1); got != w {
			t.Errorf("retryDelay(%d) = %v, want %v", i+1, got, w)
		}
	}
	if retryDelay(1000) != dxgiMaxRetryDelay {
		t.Error("the delay must stay capped")
	}
}

func TestRotate(t *testing.T) {
	// A 3x2 image with distinct pixels; R holds the source index.
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for i := 0; i < 6; i++ {
		src.Pix[i*4] = byte(i)
	}
	idx := func(img *image.RGBA) []byte {
		var out []byte
		for i := 0; i < len(img.Pix); i += 4 {
			out = append(out, img.Pix[i])
		}
		return out
	}
	// Source rows: 0 1 2 / 3 4 5.
	for _, c := range []struct {
		rot  uint32
		w, h int
		want []byte
	}{
		{dxgiRotationIdentity, 3, 2, []byte{0, 1, 2, 3, 4, 5}},
		{dxgiRotation90, 2, 3, []byte{3, 0, 4, 1, 5, 2}}, // clockwise
		{dxgiRotation180, 3, 2, []byte{5, 4, 3, 2, 1, 0}},
		{dxgiRotation270, 2, 3, []byte{2, 5, 1, 4, 0, 3}}, // counterclockwise
	} {
		got := rotate(src, c.rot)
		if got.Rect.Dx() != c.w || got.Rect.Dy() != c.h || string(idx(got)) != string(c.want) {
			t.Errorf("rotation %d: %dx%d %v, want %dx%d %v", c.rot, got.Rect.Dx(), got.Rect.Dy(), idx(got), c.w, c.h, c.want)
		}
	}
}

// TestLiveDXGI duplicates each monitor, compares the frame with a GDI blit of the same monitor and
// times both. Read-only. Opt in with FAZAI_LIVE_WIN32=1.
func TestLiveDXGI(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_WIN32") == "" {
		t.Skip("set FAZAI_LIVE_WIN32=1")
	}
	_ = EnableDPIAwareness()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var s Screen
	defer s.Close()
	outs, err := s.Outputs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range outs {
		w, h := int(o.Logical.W), int(o.Logical.H)
		start := time.Now()
		first, err := s.dx.capture(o.Name, w, h)
		if err != nil {
			dxgiUnavailable(t, o.Name, err)
		}
		firstTook := time.Since(start)
		const n = 10
		start = time.Now()
		var dx *image.RGBA
		for range n {
			if dx, err = s.dx.capture(o.Name, w, h); err != nil {
				dxgiUnavailable(t, o.Name, err)
			}
		}
		dxTook := time.Since(start) / n
		start = time.Now()
		var gdi *image.RGBA
		for range n {
			if gdi, err = captureRect(int32(o.Logical.X), int32(o.Logical.Y), int32(w), int32(h)); err != nil {
				t.Fatal(err)
			}
		}
		gdiTook := time.Since(start) / n
		_ = first
		// The screen keeps changing (clock, video), so compare loosely: most pixels must agree.
		same := 0
		for i := 0; i < len(dx.Pix); i += 4 {
			if dx.Pix[i] == gdi.Pix[i] && dx.Pix[i+1] == gdi.Pix[i+1] && dx.Pix[i+2] == gdi.Pix[i+2] {
				same++
			}
		}
		ratio := float64(same) / float64(w*h)
		t.Logf("%s %dx%d: DXGI first %v, then %v per capture; GDI %v per capture; %.1f%% identical pixels",
			o.Name, w, h, firstTook, dxTook, gdiTook, ratio*100)
		if ratio < 0.9 {
			t.Errorf("%s: DXGI and GDI agree on only %.1f%% of pixels", o.Name, ratio*100)
		}
	}
}
