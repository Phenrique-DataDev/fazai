//go:build windows

package winsys

import (
	"errors"
	"fmt"
	"runtime"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// ErrClipboardEmpty means the clipboard holds no text.
var ErrClipboardEmpty = errors.New("clipboard holds no text")

// withClipboard opens the clipboard on a locked OS thread (the open belongs to the thread) and
// retries for a moment: another program may hold it briefly, which is normal.
func withClipboard(timeout time.Duration, fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	deadline := time.Now().Add(timeout)
	for {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("another program is holding the clipboard")
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer procCloseClipboard.Call()
	return fn()
}

// ReadClipboardText returns up to max UTF-8 bytes of the clipboard text and how many bytes were
// left out.
func ReadClipboardText(timeout time.Duration, max int) (text string, dropped int64, err error) {
	err = withClipboard(timeout, func() error {
		if r, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText); r == 0 {
			return ErrClipboardEmpty
		}
		h, _, e := procGetClipboardData.Call(cfUnicodeText)
		if h == 0 {
			return fmt.Errorf("read clipboard: %w", e)
		}
		p, _, e := procGlobalLock.Call(h)
		if p == 0 {
			return fmt.Errorf("lock clipboard data: %w", e)
		}
		defer procGlobalUnlock.Call(h)
		size, _, _ := procGlobalSize.Call(h)
		units := unsafe.Slice((*uint16)(ptr(p)), size/2)
		n := 0
		for n < len(units) && units[n] != 0 {
			n++
		}
		s := string(utf16.Decode(units[:n]))
		if len(s) > max {
			dropped = int64(len(s) - max)
			s = s[:max]
		}
		text = s
		return nil
	})
	return text, dropped, err
}

// WriteClipboardText replaces the clipboard with text. After SetClipboardData succeeds the
// system owns the memory; before that it is ours to free.
func WriteClipboardText(timeout time.Duration, text string) error {
	units := utf16.Encode([]rune(text))
	units = append(units, 0)
	return withClipboard(timeout, func() error {
		if r, _, e := procEmptyClipboard.Call(); r == 0 {
			return fmt.Errorf("empty clipboard: %w", e)
		}
		size := uintptr(len(units) * 2)
		h, _, e := procGlobalAlloc.Call(gmemMoveable, size)
		if h == 0 {
			return fmt.Errorf("allocate clipboard data: %w", e)
		}
		p, _, e := procGlobalLock.Call(h)
		if p == 0 {
			procGlobalFree.Call(h)
			return fmt.Errorf("lock clipboard data: %w", e)
		}
		copy(unsafe.Slice((*uint16)(ptr(p)), len(units)), units)
		procGlobalUnlock.Call(h)
		if r, _, e := procSetClipboardData.Call(cfUnicodeText, h); r == 0 {
			procGlobalFree.Call(h)
			return fmt.Errorf("set clipboard data: %w", e)
		}
		return nil
	})
}

// ptr turns a locked global-memory address into a pointer. The memory is not Go's: it is
// fixed while locked, so the usual rule against uintptr round trips does not apply.
func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
