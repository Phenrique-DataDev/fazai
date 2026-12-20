//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	shcore   = windows.NewLazySystemDLL("shcore.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW         = user32.NewProc("RegisterClassExW")
	procCreateWindowExW          = user32.NewProc("CreateWindowExW")
	procDestroyWindow            = user32.NewProc("DestroyWindow")
	procDefWindowProcW           = user32.NewProc("DefWindowProcW")
	procGetMessageW              = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procPostQuitMessage          = user32.NewProc("PostQuitMessage")
	procShowWindow               = user32.NewProc("ShowWindow")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procUpdateLayeredWindow      = user32.NewProc("UpdateLayeredWindow")
	procSetWindowDisplayAffinity = user32.NewProc("SetWindowDisplayAffinity")
	procSetTimer                 = user32.NewProc("SetTimer")
	procKillTimer                = user32.NewProc("KillTimer")
	procTrackMouseEvent          = user32.NewProc("TrackMouseEvent")
	procLoadCursorW              = user32.NewProc("LoadCursorW")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procMonitorFromWindow        = user32.NewProc("MonitorFromWindow")
	procMonitorFromPoint         = user32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW          = user32.NewProc("GetMonitorInfoW")
	procGetDC                    = user32.NewProc("GetDC")
	procReleaseDC                = user32.NewProc("ReleaseDC")
	procSetWindowPos             = user32.NewProc("SetWindowPos")

	procCreateCompatibleDC    = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC              = gdi32.NewProc("DeleteDC")
	procCreateDIBSection      = gdi32.NewProc("CreateDIBSection")
	procSelectObject          = gdi32.NewProc("SelectObject")
	procDeleteObject          = gdi32.NewProc("DeleteObject")
	procCreateFontW           = gdi32.NewProc("CreateFontW")
	procSetTextColor          = gdi32.NewProc("SetTextColor")
	procSetBkMode             = gdi32.NewProc("SetBkMode")
	procTextOutW              = gdi32.NewProc("TextOutW")
	procGetTextExtentPoint32W = gdi32.NewProc("GetTextExtentPoint32W")
	procGetTextFaceW          = gdi32.NewProc("GetTextFaceW")
	procGdiFlush              = gdi32.NewProc("GdiFlush")

	procDwmFlush         = dwmapi.NewProc("DwmFlush")
	procGetDpiForMonitor = shcore.NewProc("GetDpiForMonitor")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

const (
	wsPopup           = 0x80000000
	wsExLayered       = 0x00080000
	wsExTopmost       = 0x00000008
	wsExNoActivate    = 0x08000000
	wsExToolWindow    = 0x00000080
	wsExTransparent   = 0x00000020
	swHide            = 0
	swShowNoActivate  = 4
	ulwAlpha          = 2
	acSrcAlpha        = 1
	wdaExcludeCapture = 0x11
	monitorNearest    = 2
	idcArrow          = 32512
	ditherNone        = 0
	transparentBk     = 1
	antialiasedFont   = 4
	defaultCharset    = 1
	mdtEffectiveDPI   = 0
	swpNoActivate     = 0x0010
	swpNoMove         = 0x0002
	swpNoSize         = 0x0001
	hwndTopmost       = ^uintptr(0) // (HWND)-1

	wmDestroy       = 0x0002
	wmTimer         = 0x0113
	wmMouseMove     = 0x0200
	wmLButtonUp     = 0x0202
	wmMouseActivate = 0x0021
	wmMouseLeave    = 0x02A3
	wmNCHitTest     = 0x0084
	wmApp           = 0x8000
	maNoActivate    = 3
	htTransparent   = ^uintptr(0) // -1
	tmeLeave        = 0x00000002
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      struct{ X, Y int32 }
	private uint32
}

type winRect struct{ Left, Top, Right, Bottom int32 }

type monitorInfo struct {
	size    uint32
	monitor winRect
	work    winRect
	flags   uint32
}

type trackMouseEvent struct {
	size      uint32
	flags     uint32
	hwnd      uintptr
	hoverTime uint32
}

type blendFunction struct{ op, flags, alpha, format byte }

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

// dibPtr turns a DIB section's address into a pointer. The memory belongs to GDI and stays put
// until the bitmap is deleted.
func dibPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// surface is a 32-bit top-down DIB section selected into a memory DC.
type surface struct {
	dc, bmp, old uintptr
	pix          []byte
	w, h         int
}

func newSurface(w, h int) (*surface, error) {
	if w <= 0 || h <= 0 {
		return nil, errors.New("winhud: empty surface")
	}
	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		return nil, errors.New("winhud: create memory device context failed")
	}
	bi := bitmapInfoHeader{size: uint32(unsafe.Sizeof(bitmapInfoHeader{})), width: int32(w), height: -int32(h), planes: 1, bits: 32}
	var bits uintptr
	bmp, _, err := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == 0 {
		procDeleteDC.Call(dc)
		return nil, fmt.Errorf("winhud: create bitmap: %w", err)
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	return &surface{dc: dc, bmp: bmp, old: old, pix: unsafe.Slice((*byte)(dibPtr(bits)), w*h*4), w: w, h: h}, nil
}

func (s *surface) free() {
	if s == nil {
		return
	}
	procSelectObject.Call(s.dc, s.old)
	procDeleteObject.Call(s.bmp)
	procDeleteDC.Call(s.dc)
}

// present shows a premultiplied canvas as the layered window's content at (x, y).
func present(hwnd uintptr, c *canvas, x, y int) error {
	s, err := newSurface(c.w, c.h)
	if err != nil {
		return err
	}
	defer s.free()
	copy(s.pix, c.pix)
	pos := struct{ X, Y int32 }{int32(x), int32(y)}
	size := struct{ W, H int32 }{int32(c.w), int32(c.h)}
	src := struct{ X, Y int32 }{}
	blend := blendFunction{alpha: 255, format: acSrcAlpha}
	screen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, screen)
	r, _, err := procUpdateLayeredWindow.Call(hwnd, screen, uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&size)),
		s.dc, uintptr(unsafe.Pointer(&src)), 0, uintptr(unsafe.Pointer(&blend)), ulwAlpha)
	if r == 0 {
		return fmt.Errorf("winhud: update layered window: %w", err)
	}
	return nil
}

// textRenderer draws and measures text with GDI fonts at one scale. GDI draws grayscale
// antialiased white glyphs on black into a mask; the mask's coverage is then blended in Go, so
// text gets real per-pixel alpha on the layered window (GDI alone leaves alpha at zero).
type textRenderer struct {
	scale float64
	dc    uintptr
	fonts [2]uintptr
}

func newTextRenderer(scale float64) (*textRenderer, error) {
	dc, _, _ := procCreateCompatibleDC.Call(0)
	if dc == 0 {
		return nil, errors.New("winhud: create text device context failed")
	}
	t := &textRenderer{scale: scale, dc: dc}
	t.fonts[fontTitle] = createFont(titleSize*scale, 600)
	t.fonts[fontDetail] = createFont(detailSize*scale, 400)
	if t.fonts[fontTitle] == 0 || t.fonts[fontDetail] == 0 {
		t.free()
		return nil, errors.New("winhud: create font failed")
	}
	return t, nil
}

// createFont prefers Segoe UI Variable (Windows 11) and falls back to Segoe UI.
func createFont(px float64, weight int) uintptr {
	for _, face := range []string{"Segoe UI Variable Text", "Segoe UI"} {
		name, _ := windows.UTF16PtrFromString(face)
		f, _, _ := procCreateFontW.Call(uintptr(int32(-math.Round(px))), 0, 0, 0, uintptr(weight), 0, 0, 0,
			defaultCharset, 0, 0, antialiasedFont, 0, uintptr(unsafe.Pointer(name)))
		if f == 0 {
			continue
		}
		if faceMatches(f, face) {
			return f
		}
		procDeleteObject.Call(f)
	}
	return 0
}

func faceMatches(font uintptr, want string) bool {
	dc, _, _ := procCreateCompatibleDC.Call(0)
	defer procDeleteDC.Call(dc)
	old, _, _ := procSelectObject.Call(dc, font)
	defer procSelectObject.Call(dc, old)
	var buf [64]uint16
	n, _, _ := procGetTextFaceW.Call(dc, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	return n > 0 && windows.UTF16ToString(buf[:]) == want
}

func (t *textRenderer) free() {
	for _, f := range t.fonts {
		if f != 0 {
			procDeleteObject.Call(f)
		}
	}
	procDeleteDC.Call(t.dc)
}

// extent measures s in device pixels.
func (t *textRenderer) extent(s string, f fontKind) (w, h int) {
	if s == "" {
		return 0, 0
	}
	u := windows.StringToUTF16(s)
	u = u[:len(u)-1]
	old, _, _ := procSelectObject.Call(t.dc, t.fonts[f])
	defer procSelectObject.Call(t.dc, old)
	var sz struct{ CX, CY int32 }
	procGetTextExtentPoint32W.Call(t.dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)), uintptr(unsafe.Pointer(&sz)))
	return int(sz.CX), int(sz.CY)
}

// measure is the scene's measurer: widths in logical pixels.
func (t *textRenderer) measure(s string, f fontKind) int {
	w, _ := t.extent(s, f)
	return int(math.Ceil(float64(w) / t.scale))
}

// draw renders s in col on c, left-aligned at device x and vertically centered in the device box
// (y, h).
func (t *textRenderer) draw(c *canvas, s string, f fontKind, col rgb, x, y, h int) {
	w, th := t.extent(s, f)
	if w <= 0 || th <= 0 {
		return
	}
	w = min(w+2, c.w-x)
	if w <= 0 {
		return
	}
	m, err := newSurface(w, th)
	if err != nil {
		return
	}
	defer m.free()
	u := windows.StringToUTF16(s)
	u = u[:len(u)-1]
	old, _, _ := procSelectObject.Call(m.dc, t.fonts[f])
	procSetBkMode.Call(m.dc, transparentBk)
	procSetTextColor.Call(m.dc, 0x00FFFFFF)
	procTextOutW.Call(m.dc, 0, 0, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)))
	procSelectObject.Call(m.dc, old)
	procGdiFlush.Call()
	cov := make([]byte, w*th)
	for i := range cov {
		cov[i] = m.pix[i*4+1] // green: grayscale antialiasing makes the channels equal
	}
	c.mask(cov, w, th, x, y+(h-th)/2, col)
}

// monitorFor returns the rectangle and scale (DPI / 96) of the monitor holding the foreground
// window, the "focused output".
func focusedMonitor() (winRect, float64) {
	fg, _, _ := procGetForegroundWindow.Call()
	var hm uintptr
	if fg != 0 {
		hm, _, _ = procMonitorFromWindow.Call(fg, monitorNearest)
	} else {
		hm, _, _ = procMonitorFromPoint.Call(0, monitorNearest)
	}
	return monitorRect(hm)
}

func monitorRect(hm uintptr) (winRect, float64) {
	mi := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
	procGetMonitorInfoW.Call(hm, uintptr(unsafe.Pointer(&mi)))
	scale := 1.0
	if procGetDpiForMonitor.Find() == nil {
		var dx, dy uint32
		if r, _, _ := procGetDpiForMonitor.Call(hm, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r == 0 && dx > 0 {
			scale = float64(dx) / 96
		}
	}
	return mi.monitor, scale
}

// excludeFromCapture asks the window manager to leave hwnd out of every screen capture (BitBlt,
// DXGI, Graphics Capture) while it stays visible to the user (Windows 10 2004+).
func excludeFromCapture(hwnd uintptr) bool {
	if procSetWindowDisplayAffinity.Find() != nil {
		return false
	}
	r, _, _ := procSetWindowDisplayAffinity.Call(hwnd, wdaExcludeCapture)
	return r != 0
}

// dwmFlush waits until the compositor has presented pending changes (a hidden window is gone
// from the screen when it returns).
func dwmFlush() {
	if procDwmFlush.Find() == nil {
		procDwmFlush.Call()
	}
}
