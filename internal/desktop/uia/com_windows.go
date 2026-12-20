//go:build windows

package uia

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Vtable slots, in declaration order of uiautomationclient.idl.
const (
	// IUIAutomation
	slotGetRootElement              = 5
	slotElementFromHandleBuildCache = 10
	slotControlViewWalker           = 14
	slotCreateCacheRequest          = 20
	// IUIAutomation2
	slotPutConnectionTimeout  = 61
	slotPutTransactionTimeout = 63
	// IUIAutomationCacheRequest
	slotCacheAddProperty = 3
	// IUIAutomationTreeWalker
	slotFirstChildBuildCache  = 10
	slotNextSiblingBuildCache = 12
	// IUIAutomationElement
	slotSetFocus                   = 3
	slotGetCachedPropertyValue     = 12
	slotGetCurrentPatternAs        = 14
	slotCurrentControlType         = 21
	slotCurrentName                = 23
	slotCurrentIsEnabled           = 28
	slotCurrentIsOffscreen         = 38
	slotCachedControlType          = 53
	slotCachedLocalizedControlType = 54
	slotCachedName                 = 55
	slotCachedHasKeyboardFocus     = 58
	slotCachedIsKeyboardFocusable  = 59
	slotCachedIsEnabled            = 60
	slotCachedIsPassword           = 67
	slotCachedIsOffscreen          = 70
	slotCachedBoundingRectangle    = 75
	// Patterns
	slotInvoke   = 3 // IUIAutomationInvokePattern.Invoke
	slotToggle   = 3 // IUIAutomationTogglePattern.Toggle
	slotSelect   = 3 // IUIAutomationSelectionItemPattern.Select
	slotExpand   = 3 // IUIAutomationExpandCollapsePattern.Expand
	slotCollapse = 4 // IUIAutomationExpandCollapsePattern.Collapse
	slotSetValue = 3 // IUIAutomationValuePattern.SetValue
)

// Property and pattern IDs (UIA_*PropertyId, UIA_*PatternId).
const (
	propBoundingRectangle     = 30001
	propControlType           = 30003
	propLocalizedControlType  = 30004
	propName                  = 30005
	propHasKeyboardFocus      = 30008
	propIsKeyboardFocusable   = 30009
	propIsEnabled             = 30010
	propIsPassword            = 30019
	propIsOffscreen           = 30022
	propIsExpandCollapse      = 30028
	propIsInvoke              = 30031
	propIsSelectionItem       = 30036
	propIsToggle              = 30041
	propIsValue               = 30043
	propValueValue            = 30045
	propValueIsReadOnly       = 30046
	propExpandCollapseState   = 30070
	propSelectionItemSelected = 30079
	propToggleState           = 30086
	patternInvoke             = 10000
	patternValue              = 10002
	patternExpandCollapse     = 10005
	patternSelectionItem      = 10010
	patternToggle             = 10015
	uiaElementNotAvailable    = 0x80040201
	rpcServerUnavailable      = 0x800706BA
	rpcCallFailed             = 0x800706BE
	connectionTimeoutMs       = 2000
	transactionTimeoutMs      = 5000
)

var (
	clsidCUIAutomation8 = winsys.MustGUID("e22ad333-b25f-460c-83d0-0581107395c9")
	clsidCUIAutomation  = winsys.MustGUID("ff48dba4-60ef-4201-aa87-54103eef594e")
	iidIUIAutomation    = winsys.MustGUID("30cbe57d-d9d0-452a-ab13-7ac5ac4825ee")
	iidIUIAutomation2   = winsys.MustGUID("34723aff-0c9d-49d0-9896-7ab52df8cd8a")

	iidInvokePattern         = winsys.MustGUID("fb377fbe-8ea6-46d5-9c73-6499642d3059")
	iidValuePattern          = winsys.MustGUID("a94cd8b1-0844-4cd6-9d2d-640537ab39e9")
	iidTogglePattern         = winsys.MustGUID("94cf8058-9b8d-4ab9-8bfd-4cd0a33c8c70")
	iidSelectionItemPattern  = winsys.MustGUID("a8efa66a-0fda-421a-9194-38021f3578ea")
	iidExpandCollapsePattern = winsys.MustGUID("619be086-1f4e-4ee4-bafa-210128738730")
)

// cachedProps is everything one element fetch brings over in a single cross-process call.
var cachedProps = []uintptr{
	propBoundingRectangle, propControlType, propLocalizedControlType, propName,
	propHasKeyboardFocus, propIsKeyboardFocusable, propIsEnabled, propIsPassword, propIsOffscreen,
	propIsExpandCollapse, propIsInvoke, propIsSelectionItem, propIsToggle, propIsValue,
	propValueValue, propValueIsReadOnly, propExpandCollapseState, propSelectionItemSelected,
	propToggleState,
}

// automation is the UI Automation client: the root object, the control-view walker and the cache
// request every fetch uses. It belongs to the worker thread.
type automation struct {
	auto, walker, cache uintptr
}

func newAutomation() (*automation, error) {
	auto, err := winsys.CreateInstance(&clsidCUIAutomation8, &iidIUIAutomation)
	if err != nil {
		if auto, err = winsys.CreateInstance(&clsidCUIAutomation, &iidIUIAutomation); err != nil {
			return nil, fmt.Errorf("uia: UI Automation is unavailable: %w", err)
		}
	}
	a := &automation{auto: auto}
	// A hung application must not hang fazai: bound every cross-process call (Windows 8+).
	if a2, err := winsys.QueryInterface(auto, &iidIUIAutomation2); err == nil {
		winsys.Call(a2, slotPutConnectionTimeout, connectionTimeoutMs)
		winsys.Call(a2, slotPutTransactionTimeout, transactionTimeoutMs)
		winsys.Release(a2)
	}
	if hr := winsys.Call(auto, slotControlViewWalker, uintptr(unsafe.Pointer(&a.walker))); hr.Failed() {
		a.close()
		return nil, winsys.Check("uia: control view walker", hr)
	}
	if hr := winsys.Call(auto, slotCreateCacheRequest, uintptr(unsafe.Pointer(&a.cache))); hr.Failed() {
		a.close()
		return nil, winsys.Check("uia: cache request", hr)
	}
	for _, p := range cachedProps {
		if hr := winsys.Call(a.cache, slotCacheAddProperty, p); hr.Failed() {
			a.close()
			return nil, winsys.Check(fmt.Sprintf("uia: cache property %d", p), hr)
		}
	}
	return a, nil
}

func (a *automation) close() {
	winsys.Release(a.cache)
	winsys.Release(a.walker)
	winsys.Release(a.auto)
	*a = automation{}
}

// fromWindow returns the element of a top-level window with its properties cached.
func (a *automation) fromWindow(hwnd uintptr) (uintptr, error) {
	var el uintptr
	if hr := winsys.Call(a.auto, slotElementFromHandleBuildCache, hwnd, a.cache, uintptr(unsafe.Pointer(&el))); hr.Failed() {
		return 0, winsys.Check("uia: element of the window", hr)
	}
	if el == 0 {
		return 0, errors.New("uia: the window has no accessible element")
	}
	return el, nil
}

// The tree methods implement tree[uintptr] for the walker.

func (a *automation) firstChild(e uintptr) (uintptr, bool, error) {
	var c uintptr
	if hr := winsys.Call(a.walker, slotFirstChildBuildCache, e, a.cache, uintptr(unsafe.Pointer(&c))); hr.Failed() {
		return 0, false, hr
	}
	return c, c != 0, nil
}

func (a *automation) nextSibling(e uintptr) (uintptr, bool, error) {
	var c uintptr
	if hr := winsys.Call(a.walker, slotNextSiblingBuildCache, e, a.cache, uintptr(unsafe.Pointer(&c))); hr.Failed() {
		return 0, false, hr
	}
	return c, c != 0, nil
}

func (a *automation) release(e uintptr) { winsys.Release(e) }

func (a *automation) info(e uintptr) (info, error) {
	var n info
	var ctype int32
	if hr := winsys.Call(e, slotCachedControlType, uintptr(unsafe.Pointer(&ctype))); hr.Failed() {
		return n, hr
	}
	n.ctype = ctype
	n.localized = cachedString(e, slotCachedLocalizedControlType)
	n.name = cachedString(e, slotCachedName)
	n.focused = cachedBool(e, slotCachedHasKeyboardFocus)
	n.focusable = cachedBool(e, slotCachedIsKeyboardFocusable)
	n.enabled = cachedBool(e, slotCachedIsEnabled)
	n.password = cachedBool(e, slotCachedIsPassword)
	n.offscreen = cachedBool(e, slotCachedIsOffscreen)
	var r struct{ Left, Top, Right, Bottom int32 }
	if hr := winsys.Call(e, slotCachedBoundingRectangle, uintptr(unsafe.Pointer(&r))); !hr.Failed() && r.Right > r.Left && r.Bottom > r.Top {
		// Physical screen pixels: the desktop layout of the win32 backend.
		n.bounds = desktop.Rect{X: float64(r.Left), Y: float64(r.Top), W: float64(r.Right - r.Left), H: float64(r.Bottom - r.Top)}
	}
	n.invoke = propBool(e, propIsInvoke)
	n.valuePattern = propBool(e, propIsValue)
	n.toggle = propBool(e, propIsToggle)
	n.selectItem = propBool(e, propIsSelectionItem)
	n.expand = propBool(e, propIsExpandCollapse)
	n.toggleState, n.expandState = noState, noState
	if n.valuePattern {
		n.readOnly = propBool(e, propValueIsReadOnly)
		if !n.password {
			n.value = propString(e, propValueValue)
		}
	}
	if n.toggle {
		n.toggleState = propInt(e, propToggleState, noState)
	}
	if n.selectItem {
		n.selected = propBool(e, propSelectionItemSelected)
	}
	if n.expand {
		n.expandState = propInt(e, propExpandCollapseState, noState)
	}
	return n, nil
}

func cachedString(e uintptr, slot int) string {
	var b winsys.BSTR
	if hr := winsys.Call(e, slot, uintptr(unsafe.Pointer(&b))); hr.Failed() {
		return ""
	}
	return winsys.TakeBSTR(b)
}

func cachedBool(e uintptr, slot int) bool {
	var v int32
	if hr := winsys.Call(e, slot, uintptr(unsafe.Pointer(&v))); hr.Failed() {
		return false
	}
	return v != 0
}

// cachedValue reads a cached property; an unsupported property comes back as another type (or
// the "not supported" sentinel object) and reads as absent.
func cachedValue[T any](e uintptr, prop uintptr, get func(*winsys.Variant) (T, bool), def T) T {
	var v winsys.Variant
	if hr := winsys.Call(e, slotGetCachedPropertyValue, prop, uintptr(unsafe.Pointer(&v))); hr.Failed() {
		return def
	}
	defer v.Clear()
	if x, ok := get(&v); ok {
		return x
	}
	return def
}

func propBool(e uintptr, prop uintptr) bool {
	return cachedValue(e, prop, (*winsys.Variant).Bool, false)
}

func propInt(e uintptr, prop uintptr, def int32) int32 {
	return cachedValue(e, prop, (*winsys.Variant).Int, def)
}

func propString(e uintptr, prop uintptr) string {
	return cachedValue(e, prop, (*winsys.Variant).String, "")
}

// current reads what an element is now, for the check before an action.
type current struct {
	ctype     int32
	name      string
	enabled   bool
	offscreen bool
}

func readCurrent(e uintptr) (current, error) {
	var c current
	if hr := winsys.Call(e, slotCurrentControlType, uintptr(unsafe.Pointer(&c.ctype))); hr.Failed() {
		return c, hr
	}
	var b winsys.BSTR
	if hr := winsys.Call(e, slotCurrentName, uintptr(unsafe.Pointer(&b))); hr.Failed() {
		return c, hr
	}
	c.name = winsys.TakeBSTR(b)
	var v int32
	if hr := winsys.Call(e, slotCurrentIsEnabled, uintptr(unsafe.Pointer(&v))); hr.Failed() {
		return c, hr
	}
	c.enabled = v != 0
	v = 0
	if hr := winsys.Call(e, slotCurrentIsOffscreen, uintptr(unsafe.Pointer(&v))); hr.Failed() {
		return c, hr
	}
	c.offscreen = v != 0
	return c, nil
}

// pattern returns the element's control pattern interface, or an error when it is not supported.
func pattern(e uintptr, id uintptr, iid *windows.GUID) (uintptr, error) {
	var p uintptr
	if hr := winsys.Call(e, slotGetCurrentPatternAs, id, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p))); hr.Failed() {
		return 0, hr
	}
	if p == 0 {
		return 0, errors.New("the element no longer supports this action")
	}
	return p, nil
}

// gone reports whether a COM failure means the element or its application went away.
func gone(err error) bool {
	var hr winsys.HRESULT
	if !errors.As(err, &hr) {
		return false
	}
	switch uint32(hr) {
	case uiaElementNotAvailable, rpcServerUnavailable, rpcCallFailed:
		return true
	}
	return false
}
