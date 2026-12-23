//go:build windows

package winhud

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

func TestTrayABIStructLayout(t *testing.T) {
	var d notifyIconData
	got := []uintptr{unsafe.Sizeof(d), unsafe.Offsetof(d.hwnd), unsafe.Offsetof(d.icon), unsafe.Offsetof(d.tip),
		unsafe.Offsetof(d.info), unsafe.Offsetof(d.version), unsafe.Offsetof(d.guid), unsafe.Offsetof(d.balloonIcon)}
	want := []uintptr{976, 8, 32, 40, 304, 816, 952, 968}
	if unsafe.Sizeof(uintptr(0)) == 4 {
		want = []uintptr{956, 4, 20, 24, 288, 800, 936, 952}
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("NOTIFYICONDATAW layout %v, want %v", got, want)
			break
		}
	}
	idSize := uintptr(40)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		idSize = 28
	}
	if got := unsafe.Sizeof(notifyIconIdentifier{}); got != idSize {
		t.Errorf("NOTIFYICONIDENTIFIER is %d bytes, want %d", got, idSize)
	}
}

// Windows accepts the encoded icon at every scale. Nothing is shown.
func TestTrayIconHandles(t *testing.T) {
	for _, side := range []int{16, 20, 24, 28, 32, 40, 48} {
		h, err := newTrayIcon(tray.Snapshot{State: core.StateWaiting, Yolo: true}, side)
		if err != nil {
			t.Fatalf("%d px: %v", side, err)
		}
		if err := destroyIcon(h); err != nil {
			t.Fatalf("%d px: %v", side, err)
		}
	}
}

func TestTrayPopupMenuIsBuiltAndFreed(t *testing.T) {
	m, err := newPopupMenu(trayItems(tray.Snapshot{State: core.StateIdle, Yolo: true}, false))
	if err != nil {
		t.Fatal(err)
	}
	if err := destroyMenu(m); err != nil {
		t.Fatal(err)
	}
}

// Any program can send the tray window messages: at most one asks for the menu. No window is
// made here; the messages go straight to the handler.
func TestTrayForgedMessagesNeverAct(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	w := newWinTray(r.m)
	w.created = 0xC123
	const wmCommand, wmMenuCommand, wmSysCommand = 0x0111, 0x0126, 0x0112
	for id := uintptr(0); id <= uintptr(tray.Quit)+1; id++ {
		for _, m := range []uint32{wmCommand, wmMenuCommand, wmSysCommand, wmNull, wmTrayWork, w.created, wmClose} {
			w.message(m, id, id)
		}
		w.shell.added = true                               // as if the icon were up, or nothing could open the menu anyway
		w.message(wmTrayCallback, id, trayIconID<<16|id)   // no event that opens the menu
		w.message(wmTrayCallback, id, 9<<16|wmContextMenu) // another icon's
	}
	w.shell.mu.Lock()
	pending := w.shell.pending
	w.shell.mu.Unlock()
	if pending {
		t.Fatal("a stray message asked for the menu")
	}
	r.wantCalls(t)
}

// The taskbar sends its callback, it doesn't post it. A tray thread that has not taken a posted
// message for a while, as when fazai is idle, must open the menu all the same.
func TestTraySentCallbackAsksForTheMenu(t *testing.T) {
	lockThread(t)
	w := newWinTray(newTrayRig(t, core.StateIdle, core.ApproveConsequential).m)
	if err := w.createWindow(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := w.destroyWindow(); err != nil {
			t.Error(err)
		}
	}()
	w.shell.added = true // as if the icon were up
	hwnd := w.hwnd.Load()
	click := func() bool {
		t.Helper()
		sent := make(chan error, 1)
		go func() {
			// ABI: SendNotifyMessageW(HWND, UINT, WPARAM, LPARAM) returns BOOL and, for another
			// thread's window, doesn't wait. A goroutine off this locked thread is on another.
			r, err := call(user32.NewProc("SendNotifyMessageW"), hwnd, wmTrayCallback, 0, trayIconID<<16|wmContextMenu)
			if r != 0 {
				err = nil
			}
			sent <- err
		}()
		if err := <-sent; err != nil {
			t.Fatal(err)
		}
		// Runs the window procedure for the sent message; nothing posted is taken.
		// ABI: PeekMessageW(MSG*, HWND, UINT min, UINT max, UINT remove PM_NOREMOVE) returns BOOL.
		var m msg
		call(procPeekMessageW, uintptr(unsafe.Pointer(&m)), hwnd, wmTrayCallback, wmTrayCallback, 0)
		runtime.KeepAlive(&m)
		w.shell.mu.Lock()
		defer w.shell.mu.Unlock()
		asked := w.shell.pending
		w.shell.pending = false
		return asked
	}
	if !click() {
		t.Error("a click on an idle tray was dropped")
	}
	w.shell.hold(guardKind(0), true)
	if click() {
		t.Error("a click during a guard was kept")
	}
	w.shell.hold(guardKind(0), false)
	time.Sleep(50 * time.Millisecond) // past the clock's tick, so the click is after the guard
	if !click() {
		t.Error("a click after a guard was dropped")
	}
}

func TestTrayStopBeforeItRuns(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	w := newWinTray(r.m)
	w.stop()
	go w.run()
	if !w.wait(testWait) {
		t.Fatal("the tray thread did not end")
	}
	if w.hwnd.Load() != 0 || w.icon != 0 || w.t != nil {
		t.Fatalf("left window %#x, icon %#x, thread %v", w.hwnd.Load(), w.icon, w.t)
	}
}

// Without a window nothing is posted: HWND 0 would mean the calling thread's own queue.
func TestTrayPostsNothingWithoutAWindow(t *testing.T) {
	lockThread(t)
	queued := func() bool {
		var m msg
		// ABI: PeekMessageW(MSG*, HWND NULL, UINT min, UINT max, UINT remove) returns BOOL,
		// nonzero when it took a message of the calling thread; m is Go memory kept alive.
		r, _ := call(procPeekMessageW, uintptr(unsafe.Pointer(&m)), 0, wmTrayCallback, wmTrayWork, pmRemove)
		runtime.KeepAlive(&m)
		return r != 0
	}
	queued() // makes the thread's queue
	w := newWinTray(newTrayRig(t, core.StateIdle, core.ApproveConsequential).m)
	if err := w.wake(); err != nil {
		t.Errorf("wake before the window: %v", err)
	}
	for _, m := range []uintptr{wmTrayWork, wmTrayCallback, wmNull} {
		if err := w.post(m, 0, 0); !errors.Is(err, errNoTrayWindow) {
			t.Errorf("post %#x: %v, want errNoTrayWindow", m, err)
		}
	}
	if queued() {
		t.Error("a message went to the calling thread")
	}
	// Control: this is where such a message would have gone.
	if r, err := call(procPostMessageW, 0, wmTrayWork, 0, 0); r == 0 {
		t.Fatal(err)
	}
	if !queued() {
		t.Error("the check does not see messages to HWND 0")
	}
}

// The refusal fits the capsule in the fonts Windows draws it with. Nothing is shown.
func TestTrayRefusalFitsInRealFonts(t *testing.T) {
	lockThread(t)
	want := copybook.Text(copybook.YoloRequiresIdle)
	for _, dpi := range []int{96, 120, 144, 192} {
		text, closeText, err := newText(mustScale(t, dpi))
		if err != nil {
			t.Fatal(err)
		}
		p, err := newPainter(text)
		if err == nil {
			_, err = p.prepare(hudmodel.View{Visible: true, State: core.StateThinking, Notice: want}, Bounds{W: 1280, H: 700})
		}
		if err != nil {
			t.Error(err)
		} else if !frameShows(p.current(), want) {
			t.Errorf("%d DPI: the refusal is not shown in full: %+v", dpi, p.current())
		}
		if err := closeText(); err != nil {
			t.Error(err)
		}
	}
}

// notifyIconIdentifier is NOTIFYICONIDENTIFIER.
type notifyIconIdentifier struct {
	size uint32
	hwnd uintptr
	id   uint32
	guid windows.GUID
}

// trayIconInstalled asks Explorer whether w's icon exists.
func trayIconInstalled(w *winTray) error {
	proc := shell32.NewProc("Shell_NotifyIconGetRect")
	if err := proc.Find(); err != nil {
		return err
	}
	id := notifyIconIdentifier{hwnd: w.hwnd.Load(), id: trayIconID}
	id.size = uint32(unsafe.Sizeof(id))
	var r rect
	// ABI: Shell_NotifyIconGetRect(const NOTIFYICONIDENTIFIER*, RECT*) returns an HRESULT, S_OK
	// (0) for an icon that exists. Both are Go memory kept alive across the call.
	hr, _ := call(proc, uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&r)))
	runtime.KeepAlive(&id)
	runtime.KeepAlive(&r)
	if hr != 0 {
		return fmt.Errorf("Shell_NotifyIconGetRect: HRESULT %#08x", uint32(hr))
	}
	return nil
}

// This test puts a real icon and menu on the desktop, so it runs only where live tests may. It
// injects no input: the menu opens from the same posted callback the taskbar sends.
func TestLiveTrayMenuLeavesTheScreenForGuards(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatal(err)
	}
	h := New()
	if h.ovErr != nil {
		t.Fatal(h.ovErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	errc := make(chan error, 1)
	go func() { errc <- h.Run(ctx, fake.New()) }()
	returned := false
	t.Cleanup(func() {
		cancel()
		if !returned {
			select {
			case <-errc:
			case <-time.After(10 * time.Second):
				t.Error("Run did not return during cleanup")
			}
		}
	})
	until := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out: %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	var w *winTray
	until("the tray window", func() bool {
		traysMu.Lock()
		defer traysMu.Unlock()
		for _, w = range trayByHandle {
		}
		return w != nil
	})
	var installed error
	until("the tray icon", func() bool {
		installed = trayIconInstalled(w)
		return installed == nil
	})
	for name, guard := range map[string]func(context.Context, func() error) error{
		"capture": h.Overlay().HideForCapture, "pointer": h.Overlay().PassThrough,
	} {
		// A callback stamped with the last guard's edge is dropped: ask again.
		asked := time.Time{}
		until("a menu on screen before the "+name+" guard", func() bool {
			if w.scanMenus() == menuShown {
				return true
			}
			if time.Since(asked) > 500*time.Millisecond {
				asked = time.Now()
				if err := w.post(wmTrayCallback, 0, trayIconID<<16|wmContextMenu); err != nil {
					t.Fatal(err)
				}
			}
			return false
		})
		ran := false
		err := guard(ctx, func() error {
			ran = true
			if got := w.scanMenus(); got != menuGone {
				t.Errorf("%s guard: looking for the menu inside it found %d, want %d (gone)", name, got, menuGone)
			}
			return nil
		})
		if err != nil || !ran {
			t.Fatalf("%s guard: ran %t, %v", name, ran, err)
		}
		if err := trayIconInstalled(w); err != nil {
			t.Fatalf("the icon went with the menu: %v", err)
		}
	}
	hwnd := w.hwnd.Load()
	cancel()
	select {
	case err := <-errc:
		returned = true
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	if !w.wait(time.Second) {
		t.Fatal("the tray thread outlived Run")
	}
	if windows.IsWindow(windows.HWND(hwnd)) || w.icon != 0 {
		t.Fatal("the tray left a window or an icon")
	}
}
