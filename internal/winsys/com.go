//go:build windows

package winsys

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// COM without cgo: an interface pointer points at a vtable, a table of function pointers whose
// order is the interface declaration order (IUnknown's three first). Call invokes slot i with the
// object as the first argument. The slot numbers used across fazai were checked against the
// interface definitions (the IDL files), never guessed.

var (
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	oleaut32 = windows.NewLazySystemDLL("oleaut32.dll")

	procCoInitializeEx   = ole32.NewProc("CoInitializeEx")
	procCoUninitialize   = ole32.NewProc("CoUninitialize")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procSysAllocString   = oleaut32.NewProc("SysAllocString")
	procSysFreeString    = oleaut32.NewProc("SysFreeString")
	procSysStringLen     = oleaut32.NewProc("SysStringLen")
	procVariantClear     = oleaut32.NewProc("VariantClear")
)

const (
	CoinitMultithreaded = 0x0
	clsctxInprocServer  = 0x1

	sOK    = 0
	sFalse = 1
	// rpcEChangedMode: COM was already initialized on this thread in another apartment mode. The
	// thread is usable; it only must not be uninitialized by us.
	rpcEChangedMode = 0x80010106
)

// HRESULT is a COM status code. Negative values are failures.
type HRESULT uint32

// Failed reports whether hr is a failure code.
func (hr HRESULT) Failed() bool { return int32(hr) < 0 }

func (hr HRESULT) Error() string {
	return fmt.Sprintf("HRESULT 0x%08X: %s", uint32(hr), syscall.Errno(hr).Error())
}

// Check turns a failure HRESULT into an error wrapped with what.
func Check(what string, hr HRESULT) error {
	if hr.Failed() {
		return fmt.Errorf("%s: %w", what, hr)
	}
	return nil
}

// Call invokes vtable slot i of the COM object obj with args after the object pointer. Like
// windows.Proc.Call it is marked uintptrescapes: a Go pointer converted to uintptr in the call
// expression stays on the heap and alive until Call returns.
//
//go:uintptrescapes
func Call(obj uintptr, i int, args ...uintptr) HRESULT {
	r, _, _ := syscall.SyscallN(Slot(obj, i), append([]uintptr{obj}, args...)...)
	return HRESULT(r)
}

// Slot returns the address of vtable entry i of obj.
func Slot(obj uintptr, i int) uintptr {
	vtbl := *(*uintptr)(Ptr(obj))
	return *(*uintptr)(Ptr(vtbl + uintptr(i)*unsafe.Sizeof(uintptr(0))))
}

// Ptr turns a COM or system address into a pointer. The memory belongs to COM (or the driver) and
// stays put while the object, BSTR or mapping is held; nothing here is Go memory.
func Ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// Release drops one reference to obj; a zero obj is ignored.
func Release(obj uintptr) {
	if obj != 0 {
		Call(obj, 2)
	}
}

// AddRef takes one more reference to obj.
func AddRef(obj uintptr) {
	if obj != 0 {
		Call(obj, 1)
	}
}

// QueryInterface asks obj for the interface iid.
func QueryInterface(obj uintptr, iid *windows.GUID) (uintptr, error) {
	var out uintptr
	if hr := Call(obj, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); hr.Failed() {
		return 0, fmt.Errorf("query interface %s: %w", iid, hr)
	}
	return out, nil
}

// InitCOM initializes COM on the current OS thread (the caller must hold runtime.LockOSThread)
// and returns the matching uninitialize, which is a no-op when another mode was already set.
func InitCOM() (func(), error) {
	r, _, _ := procCoInitializeEx.Call(0, CoinitMultithreaded)
	switch hr := HRESULT(r); {
	case hr == sOK || hr == sFalse:
		return func() { procCoUninitialize.Call() }, nil
	case uint32(hr) == rpcEChangedMode:
		return func() {}, nil
	default:
		return nil, Check("initialize COM", hr)
	}
}

// CreateInstance creates an in-process COM object.
func CreateInstance(clsid, iid *windows.GUID) (uintptr, error) {
	var out uintptr
	r, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(clsid)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if err := Check("create COM object "+clsid.String(), HRESULT(r)); err != nil {
		return 0, err
	}
	if out == 0 {
		return 0, errors.New("create COM object " + clsid.String() + ": no object")
	}
	return out, nil
}

// MustGUID parses a GUID literal written in the source; a typo is a programming error.
func MustGUID(s string) windows.GUID {
	g, err := windows.GUIDFromString("{" + s + "}")
	if err != nil {
		panic(err)
	}
	return g
}

// BSTR is a COM string. NewBSTR's result must be freed with FreeBSTR.
type BSTR uintptr

// NewBSTR allocates a BSTR holding s. An interior NUL ends the string, as in every C API.
func NewBSTR(s string) (BSTR, error) {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return 0, err
	}
	r, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(p)))
	if r == 0 {
		return 0, errors.New("allocate string: out of memory")
	}
	return BSTR(r), nil
}

// FreeBSTR frees b; zero is ignored.
func FreeBSTR(b BSTR) {
	if b != 0 {
		procSysFreeString.Call(uintptr(b))
	}
}

// TakeBSTR converts b to a Go string and frees it.
func TakeBSTR(b BSTR) string {
	if b == 0 {
		return ""
	}
	defer FreeBSTR(b)
	n, _, _ := procSysStringLen.Call(uintptr(b))
	if n == 0 {
		return ""
	}
	return windows.UTF16ToString(unsafe.Slice((*uint16)(Ptr(uintptr(b))), n))
}

// VARIANT types fazai reads.
const (
	VTEmpty = 0
	VTI4    = 3
	VTBSTR  = 8
	VTBool  = 11
)

// Variant is the 24-byte x64 VARIANT: a type tag, three reserved words and an 8- or 16-byte value.
type Variant struct {
	VT        uint16
	_         [3]uint16
	Val, Val2 uintptr
}

// Clear frees what v holds (a BSTR, an interface) and resets it to empty.
func (v *Variant) Clear() { procVariantClear.Call(uintptr(unsafe.Pointer(v))) }

// Bool returns a VT_BOOL value; ok is false for any other type.
func (v *Variant) Bool() (val, ok bool) {
	if v.VT != VTBool {
		return false, false
	}
	return int16(v.Val) != 0, true
}

// Int returns a VT_I4 value.
func (v *Variant) Int() (int32, bool) {
	if v.VT != VTI4 {
		return 0, false
	}
	return int32(v.Val), true
}

// String returns a copy of a VT_BSTR value; the variant still owns the BSTR.
func (v *Variant) String() (string, bool) {
	if v.VT != VTBSTR {
		return "", false
	}
	if v.Val == 0 {
		return "", true
	}
	n, _, _ := procSysStringLen.Call(v.Val)
	if n == 0 {
		return "", true
	}
	return windows.UTF16ToString(unsafe.Slice((*uint16)(Ptr(v.Val)), n)), true
}
