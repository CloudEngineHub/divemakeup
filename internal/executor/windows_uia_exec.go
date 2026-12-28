//go:build windows

package executor

import (
	"math"
	"runtime"
	"strings"
	"structs"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	coinitMultithreaded   uintptr = 0x0
	clsctxInprocServer    uintptr = 0x1
	rpcEChangedMode       uint32  = 0x80010106
	uiaDirectCallTimeout          = 250 * time.Millisecond
	maxUIABSTRReadUnits           = 1 << 20
	uiaMaxConcurrentCalls         = 2
	gaRoot                uintptr = 2

	// Verified COM vtable indices from Windows SDK UIAutomationClient.h.
	vtIUnknownRelease = 2

	vtUIAutomationElementFromHandle = 6
	vtUIAutomationElementFromPoint  = 7

	vtUIAElementGetCurrentPatternAs  = 14
	vtUIAElementGetCurrentProcessId  = 20
	vtUIAElementGetCurrentControlTyp = 21
	vtUIAElementGetCurrentIsEnabled  = 28
	vtUIAElementGetCurrentIsPassword = 35

	vtUIAInvokeInvoke       = 3
	vtUIAToggleToggle       = 3
	vtUIASelectionSelect    = 3
	vtUIAValueSetValue      = 3
	vtUIAValueGetCurrentVal = 4
	vtUIAValueGetIsReadOnly = 5
)

var (
	modOle32             = windows.NewLazySystemDLL("ole32.dll")
	modOleAut32          = windows.NewLazySystemDLL("oleaut32.dll")
	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
	procSysAllocString   = modOleAut32.NewProc("SysAllocString")
	procSysFreeString    = modOleAut32.NewProc("SysFreeString")
	procSysStringLen     = modOleAut32.NewProc("SysStringLen")
	procGetAncestor      = modUser32.NewProc("GetAncestor")
	procGetGUIThreadInfo = modUser32.NewProc("GetGUIThreadInfo")

	clsidCUIAutomation = windows.GUID{
		Data1: 0xFF48DBA4,
		Data2: 0x60EF,
		Data3: 0x4201,
		Data4: [8]byte{0xAA, 0x87, 0x54, 0x10, 0x3E, 0xEF, 0x59, 0x4E},
	}
	iidIUIAutomation = windows.GUID{
		Data1: 0x30CBE57D,
		Data2: 0xD9D0,
		Data3: 0x452A,
		Data4: [8]byte{0xAB, 0x13, 0x7A, 0xC5, 0xAC, 0x48, 0x25, 0xEE},
	}
	iidUIAInvokePattern = windows.GUID{
		Data1: 0xFB377FBE,
		Data2: 0x8EA6,
		Data3: 0x46D5,
		Data4: [8]byte{0x9C, 0x73, 0x64, 0x99, 0x64, 0x2D, 0x30, 0x59},
	}
	iidUIATogglePattern = windows.GUID{
		Data1: 0x94CF8058,
		Data2: 0x9B8D,
		Data3: 0x4AB9,
		Data4: [8]byte{0x8B, 0xFD, 0x4C, 0xD0, 0xA3, 0x3C, 0x8C, 0x70},
	}
	iidUIASelectionItemPattern = windows.GUID{
		Data1: 0xA8EFA66A,
		Data2: 0x0FDA,
		Data3: 0x421A,
		Data4: [8]byte{0x91, 0x94, 0x38, 0x02, 0x1F, 0x35, 0x78, 0xEA},
	}
	iidUIAValuePattern = windows.GUID{
		Data1: 0xA94CD8B1,
		Data2: 0x0844,
		Data3: 0x4CD6,
		Data4: [8]byte{0x9D, 0x2D, 0x64, 0x05, 0x37, 0xAB, 0x39, 0xE9},
	}

	// Bound concurrent COM UIA workers so hung target applications can never exhaust OS threads.
	uiaWorkerSem = make(chan struct{}, uiaMaxConcurrentCalls)
)

// winGUIThreadInfo matches the 72-byte 64-bit Win32 GUITHREADINFO structure.
type winGUIThreadInfo struct {
	_             structs.HostLayout
	CBSize        uint32
	Flags         uint32
	HWNDActive    uintptr
	HWNDFocus     uintptr
	HWNDCapture   uintptr
	HWNDMenuOwner uintptr
	HWNDMoveSize  uintptr
	HWNDCaret     uintptr
	RCCaret       [4]int32
}

var (
	_ [72 - unsafe.Sizeof(winGUIThreadInfo{})]byte
	_ [unsafe.Sizeof(winGUIThreadInfo{}) - 72]byte
)

// The //go:uintptrescapes directive is MANDATORY so any Go pointers converted to uintptr directly
// at call sites stay pinned across the syscall boundary (matching windows_dxgi.go comCall).
//
//go:uintptrescapes
func uiaCOMCall(obj uintptr, vtableIndex int, args ...uintptr) uintptr {
	vtblPtr := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtblPtr + uintptr(vtableIndex)*unsafe.Sizeof(uintptr(0))))
	allArgs := make([]uintptr, 0, len(args)+1)
	allArgs = append(allArgs, obj)
	allArgs = append(allArgs, args...)
	r1, _, _ := syscall.SyscallN(fn, allArgs...)
	return r1
}

func uiaRelease(obj uintptr) {
	if obj != 0 {
		_ = uiaCOMCall(obj, vtIUnknownRelease)
	}
}

func runBoundedUIA(fn func(tryCommit func() bool) bool) uiaExecStatus {
	if procCoInitializeEx.Find() != nil || procCoUninitialize.Find() != nil || procCoCreateInstance.Find() != nil {
		return uiaStatusNotHandled
	}
	return runBoundedUIACore(uiaWorkerSem, uiaDirectCallTimeout, func(tryCommit func() bool) bool {
		defer func() { _ = recover() }()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
		hr32 := uint32(hr)
		needUninit := hr32 == 0 || hr32 == 1
		if !needUninit && hr32 != rpcEChangedMode {
			return false
		}
		if needUninit {
			defer procCoUninitialize.Call()
		}
		return fn(tryCommit)
	})
}

func verifyWindowAtPoint(packedPt uintptr, expectedHWND uintptr, expectedPID uint32) bool {
	if expectedHWND == 0 || expectedPID == 0 {
		return false
	}
	if procWindowFromPoint.Find() != nil || procGetAncestor.Find() != nil {
		return false
	}
	hitHWND, _, _ := procWindowFromPoint.Call(packedPt)
	if hitHWND == 0 {
		return false
	}
	rootHWND, _, _ := procGetAncestor.Call(hitHWND, gaRoot)
	if rootHWND == 0 {
		rootHWND = hitHWND
	}
	if rootHWND != expectedHWND {
		return false
	}
	var actualPID uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hitHWND, uintptr(unsafe.Pointer(&actualPID)))
	return actualPID != 0 && actualPID == expectedPID
}

func uiaCreateClient() uintptr {
	var uia uintptr
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&uia)),
	)
	if int32(hr) != 0 || uia == 0 {
		return 0
	}
	return uia
}

func uiaReadElementProps(elem uintptr) (pid int32, controlType int32, isPassword, isEnabled bool, ok bool) {
	if int32(uiaCOMCall(elem, vtUIAElementGetCurrentProcessId, uintptr(unsafe.Pointer(&pid)))) != 0 {
		return 0, 0, false, false, false
	}
	if int32(uiaCOMCall(elem, vtUIAElementGetCurrentControlTyp, uintptr(unsafe.Pointer(&controlType)))) != 0 {
		return 0, 0, false, false, false
	}
	var enabledRaw, pwdRaw int32
	if int32(uiaCOMCall(elem, vtUIAElementGetCurrentIsEnabled, uintptr(unsafe.Pointer(&enabledRaw)))) != 0 {
		return 0, 0, false, false, false
	}
	if int32(uiaCOMCall(elem, vtUIAElementGetCurrentIsPassword, uintptr(unsafe.Pointer(&pwdRaw)))) != 0 {
		return 0, 0, false, false, false
	}
	return pid, controlType, pwdRaw != 0, enabledRaw != 0, true
}

func uiaGetPattern(elem uintptr, patternID int32, riid *windows.GUID) uintptr {
	var pat uintptr
	hr := uiaCOMCall(elem, vtUIAElementGetCurrentPatternAs, uintptr(uint32(patternID)), uintptr(unsafe.Pointer(riid)), uintptr(unsafe.Pointer(&pat)))
	if int32(hr) != 0 || pat == 0 {
		return 0
	}
	return pat
}

func uiaAcquireFirstInvokePattern(elem uintptr, ctrlType int32) (pat uintptr, methodIdx int) {
	switch ctrlType {
	case UIACheckBoxControlTypeID:
		if p := uiaGetPattern(elem, UIATogglePatternID, &iidUIATogglePattern); p != 0 {
			return p, vtUIAToggleToggle
		}
		if p := uiaGetPattern(elem, UIAInvokePatternID, &iidUIAInvokePattern); p != 0 {
			return p, vtUIAInvokeInvoke
		}
		return 0, 0
	case UIARadioButtonControlTypeID, UIATabItemControlTypeID:
		if p := uiaGetPattern(elem, UIASelectionItemPatternID, &iidUIASelectionItemPattern); p != 0 {
			return p, vtUIASelectionSelect
		}
		if p := uiaGetPattern(elem, UIAInvokePatternID, &iidUIAInvokePattern); p != 0 {
			return p, vtUIAInvokeInvoke
		}
		return 0, 0
	default:
		if p := uiaGetPattern(elem, UIAInvokePatternID, &iidUIAInvokePattern); p != 0 {
			return p, vtUIAInvokeInvoke
		}
		return 0, 0
	}
}

func bstrReadNonEmpty(bstr uintptr) (value string, ok bool) {
	if bstr == 0 {
		return "", true
	}
	if procSysStringLen.Find() != nil {
		return "", false
	}
	nRet, _, _ := procSysStringLen.Call(bstr)
	n := int(uint32(nRet))
	if n == 0 {
		return "", true
	}
	if n < 0 || n > maxUIABSTRReadUnits {
		return "", false
	}
	units := unsafe.Slice((*uint16)(unsafe.Pointer(bstr)), n)
	return string(utf16.Decode(units)), true
}

// tryUIADirectInvoke attempts zero-cursor UIA activation of discrete unambiguous controls at pt
// without moving the physical mouse or changing foreground window focus.
// Fails closed unless expectedHWND is non-zero and owns the topmost window at pt both before
// COM lookup and immediately before committing the UIA pattern call.
func tryUIADirectInvoke(pt domain.Point, expectedHWND uintptr) uiaExecStatus {
	if expectedHWND == 0 {
		return uiaStatusNotHandled
	}
	var expectedPID uint32
	_, _, _ = procGetWindowThreadProcessId.Call(expectedHWND, uintptr(unsafe.Pointer(&expectedPID)))
	if expectedPID == 0 {
		return uiaStatusNotHandled
	}
	packedPt := packWinPoint(int32(math.Round(pt.X)), int32(math.Round(pt.Y)))
	if !verifyWindowAtPoint(packedPt, expectedHWND, expectedPID) {
		return uiaStatusNotHandled
	}

	return runBoundedUIA(func(tryCommit func() bool) bool {
		uia := uiaCreateClient()
		if uia == 0 {
			return false
		}
		defer uiaRelease(uia)

		var elem uintptr
		if int32(uiaCOMCall(uia, vtUIAutomationElementFromPoint, packedPt, uintptr(unsafe.Pointer(&elem)))) != 0 || elem == 0 {
			return false
		}
		defer uiaRelease(elem)

		elemPID, ctrlType, isPwd, isEnabled, ok := uiaReadElementProps(elem)
		if !ok || uint32(elemPID) != expectedPID {
			return false
		}
		if !IsUIADirectInvokeAllowed(ctrlType, isPwd, isEnabled) {
			return false
		}

		pat, methodIdx := uiaAcquireFirstInvokePattern(elem, ctrlType)
		if pat == 0 {
			return false
		}
		defer uiaRelease(pat)

		// Re-verify topmost root HWND and PID immediately before commit so overlapping
		// same-PID popups/dialogs or z-order races cannot receive a stray invoke.
		if !verifyWindowAtPoint(packedPt, expectedHWND, expectedPID) {
			return false
		}
		if !tryCommit() {
			return false
		}
		return int32(uiaCOMCall(pat, methodIdx)) == 0
	})
}

// tryUIADirectSetValue attempts zero-cursor text entry via IUIAutomationValuePattern strictly on
// enabled, non-password, non-read-only Edit controls belonging to hwnd whose current value is empty.
func tryUIADirectSetValue(hwnd uintptr, expectedPID int, text string) uiaExecStatus {
	if hwnd == 0 || strings.ContainsRune(text, 0) {
		return uiaStatusNotHandled
	}
	if procSysAllocString.Find() != nil || procSysFreeString.Find() != nil {
		return uiaStatusNotHandled
	}
	var actualPID uint32
	tid, _, _ := procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&actualPID)))
	if actualPID == 0 || (expectedPID > 0 && actualPID != uint32(expectedPID)) {
		return uiaStatusNotHandled
	}

	u16 := utf16.Encode([]rune(text))
	u16 = append(u16, 0)

	return runBoundedUIA(func(tryCommit func() bool) bool {
		uia := uiaCreateClient()
		if uia == 0 {
			return false
		}
		defer uiaRelease(uia)

		var elem uintptr
		var elemPID, ctrlType int32
		var isPwd, isEnabled, ok bool
		if int32(uiaCOMCall(uia, vtUIAutomationElementFromHandle, hwnd, uintptr(unsafe.Pointer(&elem)))) == 0 && elem != 0 {
			elemPID, ctrlType, isPwd, isEnabled, ok = uiaReadElementProps(elem)
		}
		if !ok || ctrlType != UIAEditControlTypeID || uint32(elemPID) != actualPID {
			if elem != 0 {
				uiaRelease(elem)
				elem = 0
			}
			// Fallback to GUI thread's focused child control strictly if it belongs to hwnd's root window.
			if tid == 0 || procGetGUIThreadInfo.Find() != nil || procGetAncestor.Find() != nil {
				return false
			}
			var gti winGUIThreadInfo
			gti.CBSize = uint32(unsafe.Sizeof(gti))
			r, _, _ := procGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gti)))
			if r == 0 || gti.HWNDFocus == 0 {
				return false
			}
			rootHWND, _, _ := procGetAncestor.Call(gti.HWNDFocus, gaRoot)
			if rootHWND == 0 {
				rootHWND = gti.HWNDFocus
			}
			if rootHWND != hwnd {
				return false
			}
			var focusPID uint32
			_, _, _ = procGetWindowThreadProcessId.Call(gti.HWNDFocus, uintptr(unsafe.Pointer(&focusPID)))
			if focusPID == 0 || focusPID != actualPID {
				return false
			}
			if int32(uiaCOMCall(uia, vtUIAutomationElementFromHandle, gti.HWNDFocus, uintptr(unsafe.Pointer(&elem)))) != 0 || elem == 0 {
				return false
			}
			elemPID, ctrlType, isPwd, isEnabled, ok = uiaReadElementProps(elem)
		}
		defer uiaRelease(elem)

		if !ok || uint32(elemPID) != actualPID {
			return false
		}
		if ctrlType != UIAEditControlTypeID || isPwd || !isEnabled {
			return false
		}

		valPat := uiaGetPattern(elem, UIAValuePatternID, &iidUIAValuePattern)
		if valPat == 0 {
			return false
		}
		defer uiaRelease(valPat)

		var isReadOnlyRaw int32
		if int32(uiaCOMCall(valPat, vtUIAValueGetIsReadOnly, uintptr(unsafe.Pointer(&isReadOnlyRaw)))) != 0 {
			return false
		}
		if isReadOnlyRaw != 0 {
			return false
		}

		var curBSTR uintptr
		if int32(uiaCOMCall(valPat, vtUIAValueGetCurrentVal, uintptr(unsafe.Pointer(&curBSTR)))) != 0 {
			return false
		}
		if curBSTR != 0 {
			defer procSysFreeString.Call(curBSTR)
		}
		curVal, readOK := bstrReadNonEmpty(curBSTR)
		if !readOK || !isUIADirectSetValueAllowed(ctrlType, isPwd, isEnabled, isReadOnlyRaw != 0, curVal) {
			return false
		}

		bstr, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(&u16[0])))
		if bstr == 0 {
			return false
		}
		defer procSysFreeString.Call(bstr)

		var curPID uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&curPID)))
		if curPID == 0 || curPID != actualPID {
			return false
		}
		if !tryCommit() {
			return false
		}
		return int32(uiaCOMCall(valPat, vtUIAValueSetValue, bstr)) == 0
	})
}
