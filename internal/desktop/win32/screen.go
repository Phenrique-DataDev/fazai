//go:build windows

package win32

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"sort"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	monitorinfofPrimary   = 1
	monitorDefaultNearest = 2
	srcCopy               = 0x00CC0020
	captureBlt            = 0x40000000
	dibRGBColors          = 0
)

type monitorInfoEx struct {
	size    uint32
	monitor rect
	work    rect
	flags   uint32
	device  [32]uint16
}

type bitmapInfoHeader struct {
	size          uint32
	width, height int32
	planes, bits  uint16
	compression   uint32
	sizeImage     uint32
	xppm, yppm    int32
	clrUsed       uint32
	clrImportant  uint32
}

type monitor struct {
	handle uintptr
	out    desktop.Output
}

// Screen lists monitors and captures them. Capture uses DXGI Desktop Duplication and falls back
// to a GDI blit when duplication is unavailable (a remote session, no GPU access, a secure
// desktop). The zero value is ready to use.
type Screen struct {
	// GDIOnly skips DXGI and always blits through the screen DC.
	GDIOnly bool

	dx dxgiCapturer
}

// Close releases the DXGI duplications. The Screen stays usable and reopens them on demand.
func (s *Screen) Close() error {
	s.dx.close()
	return nil
}

var _ desktop.Screen = (*Screen)(nil)

var enumMonitorsCallback = windows.NewCallback(func(hmon, _ uintptr, _ *rect, data *[]monitor) uintptr {
	mi := monitorInfoEx{size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
	if r, _, _ := procGetMonitorInfoW.Call(hmon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return 1
	}
	name := windows.UTF16ToString(mi.device[:])
	*data = append(*data, monitor{handle: hmon, out: desktop.Output{
		Name:  name,
		Label: name,
		Logical: desktop.Rect{X: float64(mi.monitor.Left), Y: float64(mi.monitor.Top),
			W: float64(mi.monitor.Right - mi.monitor.Left), H: float64(mi.monitor.Bottom - mi.monitor.Top)},
		Scale:   1,
		Focused: mi.flags&monitorinfofPrimary != 0, // replaced by the foreground window's monitor below
	}})
	return 1
})

func monitors() ([]monitor, error) {
	var ms []monitor
	if r, _, err := procEnumDisplayMonitors.Call(0, 0, enumMonitorsCallback, uintptr(unsafe.Pointer(&ms))); r == 0 {
		return nil, fmt.Errorf("win32: list monitors: %w", err)
	}
	if len(ms) == 0 {
		return nil, errors.New("win32: no monitors")
	}
	// Layout order: left to right, then top to bottom, like the compositor layouts on Linux.
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := ms[i].out.Logical, ms[j].out.Logical
		if a.X != b.X {
			return a.X < b.X
		}
		return a.Y < b.Y
	})
	if fg, _, _ := procGetForegroundWindow.Call(); fg != 0 {
		hm, _, _ := procMonitorFromWindow.Call(fg, monitorDefaultNearest)
		for i := range ms {
			ms[i].out.Focused = ms[i].handle == hm
		}
	}
	return ms, nil
}

// Outputs lists the monitors in layout order.
func (s *Screen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ms, err := monitors()
	if err != nil {
		return nil, err
	}
	out := make([]desktop.Output, len(ms))
	for i, m := range ms {
		out[i] = m.out
	}
	return out, nil
}

// FocusedOutput returns the monitor holding the foreground window.
func (s *Screen) FocusedOutput(ctx context.Context) (string, error) {
	outs, err := s.Outputs(ctx)
	if err != nil {
		return "", err
	}
	for _, o := range outs {
		if o.Focused {
			return o.Name, nil
		}
	}
	return "", nil
}

// Capture copies one monitor's pixels. fazai's own HUD windows are excluded from capture by the
// window manager (WDA_EXCLUDEFROMCAPTURE) and are hidden through Overlay.HideForCapture where that
// is unavailable.
func (s *Screen) Capture(ctx context.Context, output string) (desktop.Capture, error) {
	if err := ctx.Err(); err != nil {
		return desktop.Capture{}, err
	}
	outs, err := s.Outputs(ctx)
	if err != nil {
		return desktop.Capture{}, err
	}
	var o *desktop.Output
	for i := range outs {
		if (output == "" && outs[i].Focused) || (output != "" && outs[i].Name == output) {
			o = &outs[i]
			break
		}
	}
	if o == nil {
		if output != "" {
			return desktop.Capture{}, fmt.Errorf("win32: no output named %q", output)
		}
		o = &outs[0]
	}
	if !s.GDIOnly {
		if img, err := s.dx.capture(o.Name, int(o.Logical.W), int(o.Logical.H)); err == nil {
			return desktop.Capture{Output: *o, Image: img}, nil
		} else if s.dx.noteFallback() {
			slog.Debug("win32: desktop duplication unavailable; capturing with GDI", "output", o.Name, "err", err)
		}
	}
	img, err := captureRect(int32(o.Logical.X), int32(o.Logical.Y), int32(o.Logical.W), int32(o.Logical.H))
	if err != nil {
		return desktop.Capture{}, err
	}
	return desktop.Capture{Output: *o, Image: img}, nil
}

func captureRect(x, y, w, h int32) (*image.RGBA, error) {
	if w <= 0 || h <= 0 {
		return nil, errors.New("win32: empty capture area")
	}
	screen, _, _ := procGetDC.Call(0)
	if screen == 0 {
		return nil, errors.New("win32: no screen device context (is the session locked?)")
	}
	defer procReleaseDC.Call(0, screen)
	mem, _, _ := procCreateCompatibleDC.Call(screen)
	if mem == 0 {
		return nil, errors.New("win32: create memory device context failed")
	}
	defer procDeleteDC.Call(mem)
	bi := bitmapInfoHeader{size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), width: w, height: -h, planes: 1, bits: 32}
	var bits uintptr
	bmp, _, err := procCreateDIBSection.Call(mem, uintptr(unsafe.Pointer(&bi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == 0 {
		return nil, fmt.Errorf("win32: create capture bitmap: %w", err)
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	defer procSelectObject.Call(mem, old)
	if r, _, err := procBitBlt.Call(mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), srcCopy|captureBlt); r == 0 {
		return nil, fmt.Errorf("win32: copy the screen: %w", err)
	}
	n := int(w) * int(h) * 4
	src := unsafe.Slice((*byte)(dibPtr(bits)), n)
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	bgraToRGBA(img.Pix, src)
	return img, nil
}

// bgraToRGBA converts GDI's BGRX rows to opaque RGBA. GDI leaves the fourth byte undefined.
func bgraToRGBA(dst, src []byte) {
	for i := 0; i+3 < len(src) && i+3 < len(dst); i += 4 {
		dst[i], dst[i+1], dst[i+2], dst[i+3] = src[i+2], src[i+1], src[i], 0xff
	}
}

// dibPtr turns the DIB section's address into a pointer. The memory belongs to GDI and stays put
// until the bitmap is deleted, after the copy.
func dibPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
