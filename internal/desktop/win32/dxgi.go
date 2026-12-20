//go:build windows

package win32

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// DXGI Desktop Duplication: the compositor hands over its own copy of each monitor, so a capture is
// one GPU copy and one mapped read instead of a GDI blit through the screen DC. Vtable slots below
// come from dxgi.idl, dxgi1_2.idl and d3d11.idl (interface declaration order).

var (
	dxgiDLL  = windows.NewLazySystemDLL("dxgi.dll")
	d3d11DLL = windows.NewLazySystemDLL("d3d11.dll")

	procCreateDXGIFactory1 = dxgiDLL.NewProc("CreateDXGIFactory1")
	procD3D11CreateDevice  = d3d11DLL.NewProc("D3D11CreateDevice")

	iidIDXGIFactory1   = winsys.MustGUID("770aae78-f26f-4dba-a829-253c83d1b387")
	iidIDXGIOutput1    = winsys.MustGUID("00cddea8-939b-4b83-a340-a685226666cc")
	iidID3D11Texture2D = winsys.MustGUID("6f15aaf2-d208-4e89-9ab4-489535d34f9c")
)

const (
	smRemoteSession = 0x1000 // GetSystemMetrics: the session is remote (RDP, Windows Sandbox)

	// IDXGIFactory1
	slotFactoryEnumAdapters1 = 12
	// IDXGIAdapter
	slotAdapterEnumOutputs = 7
	// IDXGIOutput / IDXGIOutput1
	slotOutputGetDesc          = 7
	slotOutput1DuplicateOutput = 22
	// IDXGIOutputDuplication
	slotDupGetDesc          = 7
	slotDupAcquireNextFrame = 8
	slotDupReleaseFrame     = 14
	// ID3D11Device
	slotDeviceCreateTexture2D = 5
	// ID3D11DeviceContext
	slotCtxMap          = 14
	slotCtxUnmap        = 15
	slotCtxCopyResource = 47
	// ID3D11Texture2D
	slotTexGetDesc = 10

	d3d11SDKVersion      = 7
	d3dDriverTypeUnknown = 0
	d3d11UsageStaging    = 3
	d3d11CPUAccessRead   = 0x20000
	d3d11MapRead         = 1
	dxgiFormatB8G8R8A8   = 87
	dxgiErrNotFound      = 0x887A0002
	dxgiErrWaitTimeout   = 0x887A0027
	dxgiErrAccessLost    = 0x887A0026
	dxgiRotationIdentity = 1
	dxgiRotation90       = 2
	dxgiRotation180      = 3
	dxgiRotation270      = 4
	firstFrameTimeoutMs  = 500
	// After a failure GDI is used until the retry delay passes; the delay doubles with each
	// failure in a row, so a session where duplication never works (Windows Sandbox, some remote
	// sessions and virtual GPUs) stops paying for the attempt.
	dxgiRetryAfterFailure = 30 * time.Second
	dxgiMaxRetryDelay     = 10 * time.Minute
)

// retryDelay is how long GDI stays in use after the n-th failure in a row (n >= 1).
func retryDelay(n int) time.Duration {
	d := dxgiRetryAfterFailure
	for i := 1; i < n && d < dxgiMaxRetryDelay; i++ {
		d *= 2
	}
	return min(d, dxgiMaxRetryDelay)
}

type dxgiOutputDesc struct {
	device   [32]uint16
	coords   rect
	attached int32
	rotation uint32
	monitor  uintptr
}

type dxgiOutduplDesc struct {
	width, height  uint32
	refreshN       uint32
	refreshD       uint32
	format         uint32
	scanline       uint32
	scaling        uint32
	rotation       uint32
	inSystemMemory int32
}

type d3d11Texture2DDesc struct {
	width, height  uint32
	mipLevels      uint32
	arraySize      uint32
	format         uint32
	sampleCount    uint32
	sampleQuality  uint32
	usage          uint32
	bindFlags      uint32
	cpuAccessFlags uint32
	miscFlags      uint32
}

type d3d11Mapped struct {
	data       uintptr
	rowPitch   uint32
	depthPitch uint32
}

// dxgiFrameInfo is DXGI_OUTDUPL_FRAME_INFO (48 bytes), padded: only its presence matters here.
type dxgiFrameInfo [64]byte

// duplication is one monitor's live duplication and the CPU-readable copy of its last frame.
type duplication struct {
	name      string
	device    uintptr
	ctx       uintptr
	dup       uintptr
	staging   uintptr
	w, h      int // desktop texture size, before rotation
	rotation  uint32
	haveFrame bool
}

func (d *duplication) close() {
	winsys.Release(d.staging)
	winsys.Release(d.dup)
	winsys.Release(d.ctx)
	winsys.Release(d.device)
	*d = duplication{}
}

// dxgiCapturer keeps one duplication per monitor. The D3D immediate context is not thread safe,
// so every use goes through mu.
type dxgiCapturer struct {
	mu        sync.Mutex
	dups      map[string]*duplication
	failedAt  time.Time
	failures  int // in a row
	lastError error
	logged    bool
}

// noteFallback reports whether this is the first GDI fallback since DXGI last worked, so the
// reason is logged once instead of on every screenshot.
func (c *dxgiCapturer) noteFallback() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	first := !c.logged
	c.logged = true
	return first
}

// capture returns the monitor named name (a \\.\DISPLAYn device) as displayed, or an error that
// sends the caller to GDI. A failure to set up duplication (no GPU access, a remote session) is
// remembered for a while so every screenshot does not pay for a doomed setup.
func (c *dxgiCapturer) capture(name string, wantW, wantH int) (*image.RGBA, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failures > 0 && time.Since(c.failedAt) < retryDelay(c.failures) {
		return nil, c.lastError
	}
	img, err := c.captureLocked(name, wantW, wantH)
	if err != nil {
		var hr winsys.HRESULT
		if errors.As(err, &hr) && uint32(hr) == dxgiErrAccessLost {
			// Mode change, desktop switch or fullscreen app: the duplication must be rebuilt.
			c.drop(name)
			img, err = c.captureLocked(name, wantW, wantH)
		}
	}
	if err != nil {
		c.drop(name)
		c.failedAt, c.lastError = time.Now(), err
		c.failures++
		return nil, err
	}
	c.failedAt, c.failures, c.lastError, c.logged = time.Time{}, 0, nil, false
	return img, nil
}

func (c *dxgiCapturer) drop(name string) {
	if d := c.dups[name]; d != nil {
		d.close()
		delete(c.dups, name)
	}
}

// close releases every duplication.
func (c *dxgiCapturer) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n := range c.dups {
		c.drop(n)
	}
}

func (c *dxgiCapturer) captureLocked(name string, wantW, wantH int) (*image.RGBA, error) {
	d := c.dups[name]
	if d == nil {
		var err error
		if d, err = openDuplication(name); err != nil {
			return nil, err
		}
		if c.dups == nil {
			c.dups = map[string]*duplication{}
		}
		c.dups[name] = d
	}
	timeout := uintptr(0)
	if !d.haveFrame {
		timeout = firstFrameTimeoutMs
	}
	if err := d.acquire(timeout); err != nil {
		return nil, err
	}
	img, err := d.read()
	if err != nil {
		return nil, err
	}
	if b := img.Bounds(); b.Dx() != wantW || b.Dy() != wantH {
		return nil, fmt.Errorf("win32: duplicated frame is %dx%d, the monitor is %dx%d", b.Dx(), b.Dy(), wantW, wantH)
	}
	return img, nil
}

// openDuplication finds the adapter output with the given device name and duplicates it on a
// device created on that adapter (an output can only be duplicated from its own adapter).
func openDuplication(name string) (*duplication, error) {
	if err := procCreateDXGIFactory1.Find(); err != nil {
		return nil, err
	}
	var factory uintptr
	if r, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory))); winsys.HRESULT(r).Failed() {
		return nil, winsys.Check("win32: create DXGI factory", winsys.HRESULT(r))
	}
	defer winsys.Release(factory)
	for i := uintptr(0); ; i++ {
		var adapter uintptr
		hr := winsys.Call(factory, slotFactoryEnumAdapters1, i, uintptr(unsafe.Pointer(&adapter)))
		if uint32(hr) == dxgiErrNotFound {
			break
		}
		if hr.Failed() {
			return nil, winsys.Check("win32: list graphics adapters", hr)
		}
		d, found, err := duplicateOnAdapter(adapter, name)
		winsys.Release(adapter)
		if found {
			return d, err
		}
	}
	return nil, fmt.Errorf("win32: no graphics adapter drives %s", name)
}

func duplicateOnAdapter(adapter uintptr, name string) (*duplication, bool, error) {
	for j := uintptr(0); ; j++ {
		var output uintptr
		hr := winsys.Call(adapter, slotAdapterEnumOutputs, j, uintptr(unsafe.Pointer(&output)))
		if uint32(hr) == dxgiErrNotFound {
			return nil, false, nil
		}
		if hr.Failed() {
			return nil, false, winsys.Check("win32: list adapter outputs", hr)
		}
		var desc dxgiOutputDesc
		hr = winsys.Call(output, slotOutputGetDesc, uintptr(unsafe.Pointer(&desc)))
		if hr.Failed() || desc.attached == 0 || !strings.EqualFold(windows.UTF16ToString(desc.device[:]), name) {
			winsys.Release(output)
			continue
		}
		d, err := duplicateOutput(adapter, output, name)
		winsys.Release(output)
		return d, true, err
	}
}

func duplicateOutput(adapter, output uintptr, name string) (*duplication, error) {
	d := &duplication{name: name}
	var level uint32
	r, _, _ := procD3D11CreateDevice.Call(adapter, d3dDriverTypeUnknown, 0, 0, 0, 0, d3d11SDKVersion,
		uintptr(unsafe.Pointer(&d.device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&d.ctx)))
	if err := winsys.Check("win32: create Direct3D device", winsys.HRESULT(r)); err != nil {
		return nil, err
	}
	out1, err := winsys.QueryInterface(output, &iidIDXGIOutput1)
	if err != nil {
		d.close()
		return nil, fmt.Errorf("win32: desktop duplication needs Windows 8 or later: %w", err)
	}
	defer winsys.Release(out1)
	if hr := winsys.Call(out1, slotOutput1DuplicateOutput, d.device, uintptr(unsafe.Pointer(&d.dup))); hr.Failed() {
		d.close()
		return nil, winsys.Check("win32: duplicate "+name, hr)
	}
	var dd dxgiOutduplDesc
	winsys.Call(d.dup, slotDupGetDesc, uintptr(unsafe.Pointer(&dd))) // returns void
	d.w, d.h, d.rotation = int(dd.width), int(dd.height), dd.rotation
	if d.w <= 0 || d.h <= 0 {
		d.close()
		return nil, fmt.Errorf("win32: duplication of %s reports an empty desktop", name)
	}
	return d, nil
}

// acquire takes the next frame into the staging copy. No new frame within timeout means the
// screen has not changed since the last one, which the staging copy already holds.
func (d *duplication) acquire(timeoutMs uintptr) error {
	var info dxgiFrameInfo
	var res uintptr
	hr := winsys.Call(d.dup, slotDupAcquireNextFrame, timeoutMs, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
	if uint32(hr) == dxgiErrWaitTimeout {
		if d.haveFrame {
			return nil
		}
		return errors.New("win32: the compositor sent no first frame")
	}
	if hr.Failed() {
		return fmt.Errorf("win32: acquire frame: %w", hr)
	}
	defer winsys.Call(d.dup, slotDupReleaseFrame)
	defer winsys.Release(res)
	tex, err := winsys.QueryInterface(res, &iidID3D11Texture2D)
	if err != nil {
		return fmt.Errorf("win32: frame texture: %w", err)
	}
	defer winsys.Release(tex)
	if d.staging == 0 {
		var td d3d11Texture2DDesc
		winsys.Call(tex, slotTexGetDesc, uintptr(unsafe.Pointer(&td))) // returns void
		if td.format != dxgiFormatB8G8R8A8 {
			return fmt.Errorf("win32: desktop format %d is not 8-bit BGRA", td.format)
		}
		td.mipLevels, td.arraySize, td.sampleCount, td.sampleQuality = 1, 1, 1, 0
		td.usage, td.bindFlags, td.cpuAccessFlags, td.miscFlags = d3d11UsageStaging, 0, d3d11CPUAccessRead, 0
		if hr := winsys.Call(d.device, slotDeviceCreateTexture2D, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&d.staging))); hr.Failed() {
			d.staging = 0
			return winsys.Check("win32: create staging texture", hr)
		}
	}
	winsys.Call(d.ctx, slotCtxCopyResource, d.staging, tex) // returns void
	d.haveFrame = true
	return nil
}

// read maps the staging copy and returns it as displayed (rotated like the monitor).
func (d *duplication) read() (*image.RGBA, error) {
	var m d3d11Mapped
	if hr := winsys.Call(d.ctx, slotCtxMap, d.staging, 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&m))); hr.Failed() {
		return nil, winsys.Check("win32: map frame", hr)
	}
	defer winsys.Call(d.ctx, slotCtxUnmap, d.staging, 0)
	pitch := int(m.rowPitch)
	if m.data == 0 || pitch < d.w*4 {
		return nil, errors.New("win32: mapped frame has no usable rows")
	}
	src := unsafe.Slice((*byte)(winsys.Ptr(m.data)), pitch*(d.h-1)+d.w*4)
	img := image.NewRGBA(image.Rect(0, 0, d.w, d.h))
	for y := 0; y < d.h; y++ {
		bgraToRGBA(img.Pix[y*img.Stride:y*img.Stride+d.w*4], src[y*pitch:y*pitch+d.w*4])
	}
	return rotate(img, d.rotation), nil
}

// rotate turns the desktop texture into the displayed orientation. DXGI_MODE_ROTATION_ROTATE90
// means the content is shown turned 90° clockwise.
func rotate(src *image.RGBA, rotation uint32) *image.RGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	var dst *image.RGBA
	var at func(x, y int) (int, int)
	switch rotation {
	case dxgiRotation90:
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		at = func(x, y int) (int, int) { return y, h - 1 - x }
	case dxgiRotation180:
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
		at = func(x, y int) (int, int) { return w - 1 - x, h - 1 - y }
	case dxgiRotation270:
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
		at = func(x, y int) (int, int) { return w - 1 - y, x }
	default:
		return src
	}
	dw, dh := dst.Rect.Dx(), dst.Rect.Dy()
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			sx, sy := at(x, y)
			copy(dst.Pix[y*dst.Stride+x*4:y*dst.Stride+x*4+4], src.Pix[sy*src.Stride+sx*4:])
		}
	}
	return dst
}
