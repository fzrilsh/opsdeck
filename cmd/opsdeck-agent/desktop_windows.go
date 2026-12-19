//go:build windows

package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 UI Automation & SendInput DLL procs (pure Go, zero CGO).
var (
	modOle32UIA    = windows.NewLazySystemDLL("ole32.dll")
	modOleAut32UIA = windows.NewLazySystemDLL("oleaut32.dll")

	procCoInitializeEx   = modOle32UIA.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32UIA.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32UIA.NewProc("CoCreateInstance")

	procSysStringLen          = modOleAut32UIA.NewProc("SysStringLen")
	procVariantClear          = modOleAut32UIA.NewProc("VariantClear")
	procSafeArrayAccessData   = modOleAut32UIA.NewProc("SafeArrayAccessData")
	procSafeArrayUnaccessData = modOleAut32UIA.NewProc("SafeArrayUnaccessData")
	procSafeArrayGetLBound    = modOleAut32UIA.NewProc("SafeArrayGetLBound")
	procSafeArrayGetUBound    = modOleAut32UIA.NewProc("SafeArrayGetUBound")

	procEnumWindows              = modUser32Screen.NewProc("EnumWindows")
	procIsWindowVisible          = modUser32Screen.NewProc("IsWindowVisible")
	procIsIconic                 = modUser32Screen.NewProc("IsIconic")
	procGetWindowTextW           = modUser32Screen.NewProc("GetWindowTextW")
	procGetWindowTextLengthW     = modUser32Screen.NewProc("GetWindowTextLengthW")
	procGetWindowRect            = modUser32Screen.NewProc("GetWindowRect")
	procGetForegroundWindow      = modUser32Screen.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId = modUser32Screen.NewProc("GetWindowThreadProcessId")
	procShowWindow               = modUser32Screen.NewProc("ShowWindow")
	procBringWindowToTop         = modUser32Screen.NewProc("BringWindowToTop")
	procSetForegroundWindow      = modUser32Screen.NewProc("SetForegroundWindow")
	procAttachThreadInput        = modUser32Screen.NewProc("AttachThreadInput")
	procGetCursorPos             = modUser32Screen.NewProc("GetCursorPos")
	procSendInput                = modUser32Screen.NewProc("SendInput")
	procGetWindowLongW           = modUser32Screen.NewProc("GetWindowLongW")
	procMapVirtualKeyW           = modUser32Screen.NewProc("MapVirtualKeyW")

	procQueryFullProcessImageNameW = modKernel32Stats.NewProc("QueryFullProcessImageNameW")
	procGetCurrentThreadId         = modKernel32Stats.NewProc("GetCurrentThreadId")
	procRtlMoveMemory              = modKernel32Stats.NewProc("RtlMoveMemory")
)

const (
	coinitMultithreaded = 0x0
	clsctxInprocServer  = 0x1

	// IUIAutomation COM vtable slot indices (IUnknown occupies 0, 1, 2).
	uiaSlotElementFromHandle   = 6
	uiaSlotGetControlViewWalk  = 14
	walkerSlotGetFirstChild    = 4
	walkerSlotGetNextSibling   = 6
	elemSlotGetCurrentProperty = 10

	// UIA Property IDs.
	uiaPropBoundingRect         = 30001
	uiaPropControlType          = 30003
	uiaPropName                 = 30005
	uiaPropHasKeyboardFocus     = 30008
	uiaPropIsEnabled            = 30010
	uiaPropAutomationID         = 30011
	uiaPropClassName            = 30012
	uiaPropHelpText             = 30013
	uiaPropIsOffscreen          = 30022
	uiaPropIsInvokePatternAvail = 30031
	uiaPropValueValue           = 30045

	// VARIANT types.
	vtI4    = 3
	vtR8    = 5
	vtBSTR  = 8
	vtBool  = 11
	vtArray = 0x2000

	// Win32 window & input constants.
	swRestore         = 9
	gwlExStyle        = -20 // passed via uintptr(uint32(int32(-20)))
	wsExToolWindow    = 0x00000080
	inputMouse        = 0
	inputKeyboard     = 1
	mouseEventMove    = 0x0001
	mouseEventLDown   = 0x0002
	mouseEventLUp     = 0x0004
	mouseEventRDown   = 0x0008
	mouseEventRUp     = 0x0010
	mouseEventWheel   = 0x0800
	mouseEventHWheel  = 0x01000
	mouseEventVDesk   = 0x4000
	mouseEventAbs     = 0x8000
	keyEventExtendedKey = 0x0001
	keyEventKeyUp       = 0x0002
	keyEventUnicode     = 0x0004
	wheelDelta        = 120
	uiaMaxVisited     = 1500
	uiaObserveTimeout = 2500 * time.Millisecond
)

var (
	// CLSID_CUIAutomation {FF48DBA4-60EF-4201-AA87-54103EEF594E}
	clsidCUIAutomation = windows.GUID{
		Data1: 0xFF48DBA4,
		Data2: 0x60EF,
		Data3: 0x4201,
		Data4: [8]byte{0xAA, 0x87, 0x54, 0x10, 0x3E, 0xEF, 0x59, 0x4E},
	}
	// IID_IUIAutomation {30CBE57D-D9D0-452A-AB13-7AC5AC4825EE}
	iidIUIAutomation = windows.GUID{
		Data1: 0x30CBE57D,
		Data2: 0xD9D0,
		Data3: 0x452A,
		Data4: [8]byte{0xAB, 0x13, 0x7A, 0xC5, 0xAC, 0x48, 0x25, 0xEE},
	}
)

// comVariant matches the 24-byte 64-bit Windows VARIANT layout.
type comVariant struct {
	VT   uint16
	R1   uint16
	R2   uint16
	R3   uint16
	Data [16]byte
}

// winInput matches the 40-byte 64-bit Windows INPUT layout.
type winInput struct {
	Type uint32
	_    uint32
	Data [32]byte
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winPoint struct {
	X int32
	Y int32
}

func desktopPermissionStatus() (axTrusted bool, screenRecordingTrusted bool) {
	ensureWinDPIAwareness()
	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		return false, false
	}
	_, _, _ = procReleaseDC.Call(0, hdc)
	return true, true
}

type windowsDesktopBackend struct{}

func newDefaultDesktopBackend() desktopBackend {
	return &windowsDesktopBackend{}
}

func (b *windowsDesktopBackend) Permissions() (bool, bool) {
	return desktopPermissionStatus()
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func winVirtualScreenBounds() (vx, vy, vw, vh int) {
	ensureWinDPIAwareness()
	x, _, _ := procGetSystemMetrics.Call(winSMXVirtualScreen)
	y, _, _ := procGetSystemMetrics.Call(winSMYVirtualScreen)
	w, _, _ := procGetSystemMetrics.Call(winSMCxVirtualScreen)
	h, _, _ := procGetSystemMetrics.Call(winSMCyVirtualScreen)
	vx, vy, vw, vh = int(int32(x)), int(int32(y)), int(int32(w)), int(int32(h))
	if vw <= 0 || vh <= 0 {
		vx, vy = 0, 0
		pw, _, _ := procGetSystemMetrics.Call(winSMCxScreen)
		ph, _, _ := procGetSystemMetrics.Call(winSMCyScreen)
		vw, vh = int(int32(pw)), int(int32(ph))
	}
	if vw <= 0 || vh <= 0 {
		return 0, 0, 1920, 1080
	}
	return vx, vy, vw, vh
}

func (b *windowsDesktopBackend) DisplayBounds() (float64, float64) {
	_, _, vw, vh := winVirtualScreenBounds()
	return float64(vw), float64(vh)
}

func (b *windowsDesktopBackend) MouseLocation() (float64, float64) {
	var pt winPoint
	r1, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	if r1 == 0 {
		return 0, 0
	}
	return float64(pt.X), float64(pt.Y)
}

type winEnumEntry struct {
	hwnd        uintptr
	pid         uint32
	appName     string
	exeName     string
	title       string
	rect        winRect
	isFrontmost bool
}

func winWindowTitle(hwnd uintptr) string {
	length, _, _ := procGetWindowTextLengthW.Call(hwnd)
	if length <= 0 || length > 1024 {
		return ""
	}
	buf := make([]uint16, length+1)
	n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(syscall.UTF16ToString(buf[:n]))
}

func winProcessNames(pid uint32) (stem string, exe string) {
	if pid == 0 {
		return "", ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil || h == 0 {
		return "", ""
	}
	defer func() { _ = windows.CloseHandle(h) }()

	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	r1, _, _ := procQueryFullProcessImageNameW.Call(
		uintptr(h),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if r1 == 0 || size == 0 {
		return "", ""
	}
	full := syscall.UTF16ToString(buf[:size])
	exe = filepath.Base(full)
	stem = strings.TrimSuffix(exe, filepath.Ext(exe))
	return stem, exe
}

func enumTopLevelWindows() ([]winEnumEntry, uintptr) {
	fg, _, _ := procGetForegroundWindow.Call()
	entries := make([]winEnumEntry, 0, 24)
	negExStyle := int32(gwlExStyle)

	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		exStyle, _, _ := procGetWindowLongW.Call(hwnd, uintptr(uint32(negExStyle)))
		if (exStyle&wsExToolWindow) != 0 && hwnd != fg {
			return 1
		}
		var rc winRect
		if r1, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); r1 == 0 {
			return 1
		}
		w := rc.Right - rc.Left
		h := rc.Bottom - rc.Top
		iconic, _, _ := procIsIconic.Call(hwnd)
		if (w < 40 || h < 40) && iconic == 0 {
			return 1
		}
		title := winWindowTitle(hwnd)
		var pid uint32
		_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		stem, exe := winProcessNames(pid)
		if title == "" && stem == "" {
			return 1
		}
		// Skip shell background surface with no title.
		if strings.EqualFold(stem, "ApplicationFrameHost") && title == "" {
			return 1
		}
		entries = append(entries, winEnumEntry{
			hwnd:        hwnd,
			pid:         pid,
			appName:     stem,
			exeName:     exe,
			title:       title,
			rect:        rc,
			isFrontmost: hwnd == fg,
		})
		return 1
	})

	_, _, _ = procEnumWindows.Call(cb, 0)
	return entries, fg
}

func (b *windowsDesktopBackend) ListWindows(_ context.Context) (WindowsListResult, error) {
	start := time.Now()
	vx, vy, vw, vh := winVirtualScreenBounds()
	ax, sr := desktopPermissionStatus()
	entries, fg := enumTopLevelWindows()

	res := WindowsListResult{
		ScreenWidth:            float64(vw),
		ScreenHeight:           float64(vh),
		AccessibilityTrusted:   ax,
		ScreenRecordingTrusted: sr,
		Windows:                make([]WindowInfo, 0, len(entries)),
	}

	if fg != 0 {
		var fgPID uint32
		_, _, _ = procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fgPID)))
		stem, _ := winProcessNames(fgPID)
		res.FrontmostApp = stem
		res.FrontmostBundleID = stem
		res.FrontmostPID = int(fgPID)
	}

	for _, e := range entries {
		w := float64(e.rect.Right - e.rect.Left)
		h := float64(e.rect.Bottom - e.rect.Top)
		if w < 0 {
			w = 0
		}
		if h < 0 {
			h = 0
		}
		res.Windows = append(res.Windows, WindowInfo{
			WindowID:    int(e.hwnd),
			PID:         int(e.pid),
			AppName:     e.appName,
			BundleID:    e.appName,
			Title:       e.title,
			Layer:       0,
			IsFrontmost: e.isFrontmost,
			Bounds: PixelRect{
				X: float64(e.rect.Left),
				Y: float64(e.rect.Top),
				W: w,
				H: h,
			},
			BoundsNorm: NormalizedRect{
				X: clamp01((float64(e.rect.Left) - float64(vx)) / float64(vw)),
				Y: clamp01((float64(e.rect.Top) - float64(vy)) / float64(vh)),
				W: clamp01(w / float64(vw)),
				H: clamp01(h / float64(vh)),
			},
		})
	}
	res.DurationMs = time.Since(start).Milliseconds()
	return res, nil
}

func matchesWinWindow(e winEnumEntry, bundleID, appName string) bool {
	stem := strings.ToLower(strings.TrimSpace(e.appName))
	exe := strings.ToLower(strings.TrimSpace(e.exeName))
	title := strings.ToLower(strings.TrimSpace(e.title))

	check := func(raw string) bool {
		q := strings.ToLower(strings.TrimSpace(raw))
		if q == "" {
			return false
		}
		qNoExe := strings.TrimSuffix(q, ".exe")
		if stem == q || stem == qNoExe || exe == q {
			return true
		}
		if qNoExe != "" && (strings.Contains(stem, qNoExe) || strings.Contains(title, qNoExe)) {
			return true
		}
		return false
	}
	return check(bundleID) || check(appName)
}

func (b *windowsDesktopBackend) ProbeApp(_ context.Context, bundleID, appName string) (macAppWindowState, error) {
	entries, fg := enumTopLevelWindows()
	ax, _ := desktopPermissionStatus()
	st := macAppWindowState{
		AccessibilityTrusted: ax,
	}
	if fg != 0 {
		var fgPID uint32
		_, _, _ = procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fgPID)))
		stem, _ := winProcessNames(fgPID)
		st.FrontmostName = stem
		st.FrontmostBundleID = stem
	}
	for _, e := range entries {
		if !matchesWinWindow(e, bundleID, appName) {
			continue
		}
		st.Running = true
		st.FinishedLaunching = true
		st.WindowCount++
		w := int(e.rect.Right - e.rect.Left)
		h := int(e.rect.Bottom - e.rect.Top)
		if w*h >= st.LargestWidth*st.LargestHeight {
			st.LargestWidth = w
			st.LargestHeight = h
			st.PID = int(e.pid)
			st.MatchedName = e.appName
			st.MatchedBundleID = e.appName
			st.WindowTitle = e.title
		}
		if e.isFrontmost {
			st.Frontmost = true
		}
	}
	return st, nil
}

func (b *windowsDesktopBackend) ActivateApp(_ context.Context, bundleID, appName string) error {
	entries, fg := enumTopLevelWindows()
	var target *winEnumEntry
	for i := range entries {
		e := &entries[i]
		if !matchesWinWindow(*e, bundleID, appName) {
			continue
		}
		if target == nil {
			target = e
			continue
		}
		curArea := int(e.rect.Right-e.rect.Left) * int(e.rect.Bottom-e.rect.Top)
		bestArea := int(target.rect.Right-target.rect.Left) * int(target.rect.Bottom-target.rect.Top)
		if curArea > bestArea {
			target = e
		}
	}
	if target == nil {
		name := strings.TrimSpace(appName)
		if name == "" {
			name = strings.TrimSpace(bundleID)
		}
		return fmt.Errorf("no visible Windows window matching %q found", name)
	}

	if iconic, _, _ := procIsIconic.Call(target.hwnd); iconic != 0 {
		_, _, _ = procShowWindow.Call(target.hwnd, swRestore)
		time.Sleep(80 * time.Millisecond)
	}

	curTID, _, _ := procGetCurrentThreadId.Call()
	var fgTID uintptr
	if fg != 0 {
		fgTID, _, _ = procGetWindowThreadProcessId.Call(fg, 0)
	}
	attached := false
	if fgTID != 0 && curTID != 0 && fgTID != curTID {
		r1, _, _ := procAttachThreadInput.Call(curTID, fgTID, 1)
		attached = r1 != 0
	}
	_, _, _ = procBringWindowToTop.Call(target.hwnd)
	_, _, _ = procSetForegroundWindow.Call(target.hwnd)
	if attached {
		_, _, _ = procAttachThreadInput.Call(curTID, fgTID, 0)
	}
	time.Sleep(60 * time.Millisecond)
	return nil
}

// comVtblPtr returns the function pointer at slot index on a COM object pointer.
func comVtblPtr(obj uintptr, slot int) uintptr {
	var vtbl uintptr
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&vtbl)), obj, unsafe.Sizeof(vtbl))
	var fn uintptr
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&fn)), vtbl+uintptr(slot)*unsafe.Sizeof(fn), unsafe.Sizeof(fn))
	return fn
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(comVtblPtr(obj, 2), obj)
}

func uiaGetProperty(elem uintptr, propID int32) (comVariant, bool) {
	var v comVariant
	hr, _, _ := syscall.SyscallN(
		comVtblPtr(elem, elemSlotGetCurrentProperty),
		elem,
		uintptr(uint32(propID)),
		uintptr(unsafe.Pointer(&v)),
	)
	if hr != 0 {
		return comVariant{}, false
	}
	return v, true
}

func variantClear(v *comVariant) {
	_, _, _ = procVariantClear.Call(uintptr(unsafe.Pointer(v)))
}

func variantToString(v *comVariant) string {
	if v.VT != vtBSTR {
		return ""
	}
	bstr := uintptr(binary.LittleEndian.Uint64(v.Data[:8]))
	if bstr == 0 {
		return ""
	}
	length, _, _ := procSysStringLen.Call(bstr)
	if length == 0 {
		return ""
	}
	if length > 2048 {
		length = 2048
	}
	buf := make([]uint16, length)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), bstr, length*2)
	return strings.TrimSpace(syscall.UTF16ToString(buf))
}

func variantToBool(v *comVariant) (bool, bool) {
	if v.VT != vtBool {
		return false, false
	}
	val := int16(binary.LittleEndian.Uint16(v.Data[:2]))
	return val != 0, true
}

func variantToInt32(v *comVariant) (int32, bool) {
	if v.VT != vtI4 {
		return 0, false
	}
	return int32(binary.LittleEndian.Uint32(v.Data[:4])), true
}

func variantToRect(v *comVariant) (PixelRect, bool) {
	if v.VT != (vtArray | vtR8) {
		return PixelRect{}, false
	}
	sa := uintptr(binary.LittleEndian.Uint64(v.Data[:8]))
	if sa == 0 {
		return PixelRect{}, false
	}
	var lb, ub int32
	if hr, _, _ := procSafeArrayGetLBound.Call(sa, 1, uintptr(unsafe.Pointer(&lb))); hr != 0 {
		return PixelRect{}, false
	}
	if hr, _, _ := procSafeArrayGetUBound.Call(sa, 1, uintptr(unsafe.Pointer(&ub))); hr != 0 {
		return PixelRect{}, false
	}
	if ub-lb+1 < 4 {
		return PixelRect{}, false
	}
	var dataPtr uintptr
	if hr, _, _ := procSafeArrayAccessData.Call(sa, uintptr(unsafe.Pointer(&dataPtr))); hr != 0 || dataPtr == 0 {
		return PixelRect{}, false
	}
	defer procSafeArrayUnaccessData.Call(sa)
	var vals [4]float64
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&vals[0])), dataPtr, unsafe.Sizeof(vals))
	if vals[2] <= 0 || vals[3] <= 0 {
		return PixelRect{}, false
	}
	return PixelRect{X: vals[0], Y: vals[1], W: vals[2], H: vals[3]}, true
}

func winControlTypeToRole(controlType int32) (role string, interactive bool) {
	switch controlType {
	case 50000:
		return "Button", true
	case 50002:
		return "CheckBox", true
	case 50003:
		return "ComboBox", true
	case 50004:
		return "TextField", true
	case 50005:
		return "Link", true
	case 50006:
		return "Image", false
	case 50007:
		return "ListItem", true
	case 50008:
		return "List", false
	case 50009:
		return "Menu", false
	case 50010:
		return "MenuBar", false
	case 50011:
		return "MenuItem", true
	case 50012:
		return "ProgressIndicator", false
	case 50013:
		return "RadioButton", true
	case 50014:
		return "ScrollBar", false
	case 50015:
		return "Slider", true
	case 50016:
		return "Spinner", true
	case 50018:
		return "Tab", false
	case 50019:
		return "TabItem", true
	case 50020:
		return "StaticText", false
	case 50021:
		return "ToolBar", false
	case 50024:
		return "TreeItem", true
	case 50025:
		return "Custom", false
	case 50026:
		return "Group", false
	case 50028:
		return "DataGrid", false
	case 50029:
		return "DataItem", true
	case 50030:
		return "Document", false
	case 50031:
		return "SplitButton", true
	case 50032:
		return "Window", false
	case 50033:
		return "Pane", false
	default:
		return "Element", false
	}
}

func winObserveUIOnThread(targetPID, maxElements, maxDepth int) (ObserveUIResult, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hrInit, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	// S_OK (0) or S_FALSE (1) require matching CoUninitialize; RPC_E_CHANGED_MODE (0x80010106) does not.
	if hrInit == 0 || hrInit == 1 {
		defer procCoUninitialize.Call()
	}

	vx, vy, vw, vh := winVirtualScreenBounds()
	entries, fg := enumTopLevelWindows()

	var target *winEnumEntry
	if targetPID > 0 {
		for i := range entries {
			e := &entries[i]
			if int(e.pid) != targetPID {
				continue
			}
			if target == nil || e.isFrontmost {
				target = e
				if e.isFrontmost {
					break
				}
			}
		}
	}
	if target == nil && fg != 0 {
		for i := range entries {
			if entries[i].hwnd == fg {
				target = &entries[i]
				break
			}
		}
	}
	if target == nil && len(entries) > 0 {
		target = &entries[0]
	}

	res := ObserveUIResult{
		OK:                   true,
		ScreenWidth:          float64(vw),
		ScreenHeight:         float64(vh),
		AccessibilityTrusted: true,
		Elements:             make([]UIElement, 0, 32),
	}
	if target == nil {
		res.CanvasLikely = true
		res.Note = "No visible foreground window found on Windows desktop."
		res.TreeHash = computeUITreeHash(res)
		return res, nil
	}

	winW := float64(target.rect.Right - target.rect.Left)
	winH := float64(target.rect.Bottom - target.rect.Top)
	res.FrontmostApp = target.appName
	res.FrontmostBundleID = target.appName
	res.FrontmostPID = int(target.pid)
	res.WindowTitle = target.title
	res.WindowBounds = PixelRect{X: float64(target.rect.Left), Y: float64(target.rect.Top), W: winW, H: winH}
	res.WindowBoundsNorm = NormalizedRect{
		X: clamp01((float64(target.rect.Left) - float64(vx)) / float64(vw)),
		Y: clamp01((float64(target.rect.Top) - float64(vy)) / float64(vh)),
		W: clamp01(winW / float64(vw)),
		H: clamp01(winH / float64(vh)),
	}

	var uia uintptr
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIUIAutomation)),
		uintptr(unsafe.Pointer(&uia)),
	)
	if hr != 0 || uia == 0 {
		return ObserveUIResult{}, fmt.Errorf("CoCreateInstance(CUIAutomation) failed: 0x%x", hr)
	}
	defer comRelease(uia)

	var rootElem uintptr
	hr, _, _ = syscall.SyscallN(
		comVtblPtr(uia, uiaSlotElementFromHandle),
		uia,
		target.hwnd,
		uintptr(unsafe.Pointer(&rootElem)),
	)
	if hr != 0 || rootElem == 0 {
		res.CanvasLikely = true
		res.Note = fmt.Sprintf("UIA ElementFromHandle failed (0x%x) for %q.", hr, target.appName)
		res.TreeHash = computeUITreeHash(res)
		return res, nil
	}
	defer comRelease(rootElem)

	var walker uintptr
	hr, _, _ = syscall.SyscallN(
		comVtblPtr(uia, uiaSlotGetControlViewWalk),
		uia,
		uintptr(unsafe.Pointer(&walker)),
	)
	if hr != 0 || walker == 0 {
		return ObserveUIResult{}, fmt.Errorf("get_ControlViewWalker failed: 0x%x", hr)
	}
	defer comRelease(walker)

	deadline := time.Now().Add(uiaObserveTimeout)
	visited := 0

	var walk func(elem uintptr, depth int)
	walk = func(elem uintptr, depth int) {
		if elem == 0 || depth > maxDepth || len(res.Elements) >= maxElements || visited >= uiaMaxVisited || time.Now().After(deadline) {
			return
		}
		visited++

		offscreen := false
		if v, ok := uiaGetProperty(elem, uiaPropIsOffscreen); ok {
			if b, isBool := variantToBool(&v); isBool {
				offscreen = b
			}
			variantClear(&v)
		}
		if offscreen {
			return
		}

		var ctrlType int32
		if v, ok := uiaGetProperty(elem, uiaPropControlType); ok {
			if n, isInt := variantToInt32(&v); isInt {
				ctrlType = n
			}
			variantClear(&v)
		}
		role, interactive := winControlTypeToRole(ctrlType)
		if role == "ProgressIndicator" {
			res.HasProgressIndicator = true
		}

		var label, autoID, className, helpText, valStr string
		if v, ok := uiaGetProperty(elem, uiaPropName); ok {
			label = variantToString(&v)
			variantClear(&v)
		}
		if v, ok := uiaGetProperty(elem, uiaPropAutomationID); ok {
			autoID = variantToString(&v)
			variantClear(&v)
		}
		if v, ok := uiaGetProperty(elem, uiaPropIsInvokePatternAvail); ok {
			if hasInvoke, isBool := variantToBool(&v); isBool && hasInvoke {
				interactive = true
			}
			variantClear(&v)
		}

		enabled := true
		if v, ok := uiaGetProperty(elem, uiaPropIsEnabled); ok {
			if b, isBool := variantToBool(&v); isBool {
				enabled = b
			}
			variantClear(&v)
		}

		shouldEmit := interactive || (role == "StaticText" && label != "")
		if shouldEmit {
			rect, hasRect := PixelRect{}, false
			if v, ok := uiaGetProperty(elem, uiaPropBoundingRect); ok {
				rect, hasRect = variantToRect(&v)
				variantClear(&v)
			}
			if hasRect && rect.W >= 4 && rect.H >= 4 {
				focused := false
				if v, ok := uiaGetProperty(elem, uiaPropHasKeyboardFocus); ok {
					if b, isBool := variantToBool(&v); isBool {
						focused = b
					}
					variantClear(&v)
				}
				if v, ok := uiaGetProperty(elem, uiaPropClassName); ok {
					className = variantToString(&v)
					variantClear(&v)
				}
				if v, ok := uiaGetProperty(elem, uiaPropHelpText); ok {
					helpText = variantToString(&v)
					variantClear(&v)
				}
				if v, ok := uiaGetProperty(elem, uiaPropValueValue); ok {
					valStr = variantToString(&v)
					variantClear(&v)
				}

				norm := NormalizedRect{
					X: clamp01((rect.X - float64(vx)) / float64(vw)),
					Y: clamp01((rect.Y - float64(vy)) / float64(vh)),
					W: clamp01(rect.W / float64(vw)),
					H: clamp01(rect.H / float64(vh)),
				}
				cx := rect.X + rect.W/2.0
				cy := rect.Y + rect.H/2.0
				zone := NormalizedPoint{
					X: clamp01((cx - float64(vx)) / float64(vw)),
					Y: clamp01((cy - float64(vy)) / float64(vh)),
				}
				ref := fmt.Sprintf("e%d", len(res.Elements)+1)
				if interactive {
					res.InteractiveCount++
				}
				res.Elements = append(res.Elements, UIElement{
					Ref:         ref,
					Role:        role,
					Subrole:     className,
					Identifier:  autoID,
					Label:       label,
					Value:       valStr,
					Placeholder: helpText,
					Enabled:     enabled,
					Focused:     focused,
					HasPress:    interactive,
					BoundsNorm:  norm,
					BoundsPt:    rect,
					CenterPt:    NormalizedPoint{X: cx, Y: cy},
					Locator: SemanticLocator{
						AppBundleID: target.appName,
						Role:        role,
						Subrole:     className,
						Identifier:  autoID,
						Label:       label,
						Placeholder: helpText,
						ZoneHint:    &zone,
					},
				})
			}
		}

		if depth >= maxDepth || len(res.Elements) >= maxElements || visited >= uiaMaxVisited || time.Now().After(deadline) {
			return
		}

		var child uintptr
		hr, _, _ := syscall.SyscallN(
			comVtblPtr(walker, walkerSlotGetFirstChild),
			walker,
			elem,
			uintptr(unsafe.Pointer(&child)),
		)
		if hr != 0 || child == 0 {
			return
		}
		for child != 0 && len(res.Elements) < maxElements && visited < uiaMaxVisited && !time.Now().After(deadline) {
			walk(child, depth+1)
			var next uintptr
			hrNext, _, _ := syscall.SyscallN(
				comVtblPtr(walker, walkerSlotGetNextSibling),
				walker,
				child,
				uintptr(unsafe.Pointer(&next)),
			)
			comRelease(child)
			if hrNext != 0 {
				break
			}
			child = next
		}
		if child != 0 {
			comRelease(child)
		}
	}

	walk(rootElem, 0)
	res.CanvasLikely = res.InteractiveCount <= 2
	res.TreeHash = computeUITreeHash(res)
	return res, nil
}

func (b *windowsDesktopBackend) ObserveUI(_ context.Context, targetPID, maxElements, maxDepth int) (ObserveUIResult, error) {
	if maxElements <= 0 {
		maxElements = defaultObserveMaxElements
	}
	if maxDepth <= 0 {
		maxDepth = defaultObserveMaxDepth
	}
	type obsOut struct {
		res ObserveUIResult
		err error
	}
	ch := make(chan obsOut, 1)
	go func() {
		r, e := winObserveUIOnThread(targetPID, maxElements, maxDepth)
		ch <- obsOut{res: r, err: e}
	}()
	out := <-ch
	return out.res, out.err
}

func normalizeWinMouseCoord(x, y float64, vx, vy, vw, vh int) (int32, int32) {
	if vw <= 1 {
		vw = 1920
	}
	if vh <= 1 {
		vh = 1080
	}
	nx := int32(math.Round((x - float64(vx)) * 65535.0 / float64(vw-1)))
	ny := int32(math.Round((y - float64(vy)) * 65535.0 / float64(vh-1)))
	if nx < 0 {
		nx = 0
	} else if nx > 65535 {
		nx = 65535
	}
	if ny < 0 {
		ny = 0
	} else if ny > 65535 {
		ny = 65535
	}
	return nx, ny
}

func makeWinMouseInput(dx, dy int32, mouseData, flags uint32) winInput {
	var in winInput
	in.Type = inputMouse
	binary.LittleEndian.PutUint32(in.Data[0:4], uint32(dx))
	binary.LittleEndian.PutUint32(in.Data[4:8], uint32(dy))
	binary.LittleEndian.PutUint32(in.Data[8:12], mouseData)
	binary.LittleEndian.PutUint32(in.Data[12:16], flags)
	return in
}

func makeWinKeyInput(vk, scan uint16, flags uint32) winInput {
	var in winInput
	in.Type = inputKeyboard
	binary.LittleEndian.PutUint16(in.Data[0:2], vk)
	binary.LittleEndian.PutUint16(in.Data[2:4], scan)
	binary.LittleEndian.PutUint32(in.Data[4:8], flags)
	return in
}

func sendWinInputs(inputs []winInput) error {
	if len(inputs) == 0 {
		return nil
	}
	sent, _, err := procSendInput.Call(
		uintptr(len(inputs)),
		uintptr(unsafe.Pointer(&inputs[0])),
		unsafe.Sizeof(winInput{}),
	)
	if int(sent) != len(inputs) {
		return fmt.Errorf("SendInput sent %d/%d events: %v", sent, len(inputs), err)
	}
	return nil
}

func (b *windowsDesktopBackend) Click(x, y float64, clickCount int, rightButton bool) error {
	if clickCount <= 0 {
		clickCount = 1
	}
	vx, vy, vw, vh := winVirtualScreenBounds()
	nx, ny := normalizeWinMouseCoord(x, y, vx, vy, vw, vh)
	move := makeWinMouseInput(nx, ny, 0, mouseEventMove|mouseEventAbs|mouseEventVDesk)
	if err := sendWinInputs([]winInput{move}); err != nil {
		return err
	}
	time.Sleep(15 * time.Millisecond)

	downFlag, upFlag := uint32(mouseEventLDown), uint32(mouseEventLUp)
	if rightButton {
		downFlag, upFlag = mouseEventRDown, mouseEventRUp
	}
	for i := 0; i < clickCount; i++ {
		if err := sendWinInputs([]winInput{
			makeWinMouseInput(nx, ny, 0, downFlag|mouseEventAbs|mouseEventVDesk),
			makeWinMouseInput(nx, ny, 0, upFlag|mouseEventAbs|mouseEventVDesk),
		}); err != nil {
			return err
		}
		if i+1 < clickCount {
			time.Sleep(45 * time.Millisecond)
		}
	}
	return nil
}

func (b *windowsDesktopBackend) Drag(x1, y1, x2, y2 float64) error {
	vx, vy, vw, vh := winVirtualScreenBounds()
	sx, sy := normalizeWinMouseCoord(x1, y1, vx, vy, vw, vh)
	if err := sendWinInputs([]winInput{
		makeWinMouseInput(sx, sy, 0, mouseEventMove|mouseEventAbs|mouseEventVDesk),
	}); err != nil {
		return err
	}
	time.Sleep(20 * time.Millisecond)
	if err := sendWinInputs([]winInput{
		makeWinMouseInput(sx, sy, 0, mouseEventLDown|mouseEventAbs|mouseEventVDesk),
	}); err != nil {
		return err
	}

	const steps = 8
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		cx := x1 + (x2-x1)*t
		cy := y1 + (y2-y1)*t
		nx, ny := normalizeWinMouseCoord(cx, cy, vx, vy, vw, vh)
		_ = sendWinInputs([]winInput{
			makeWinMouseInput(nx, ny, 0, mouseEventMove|mouseEventAbs|mouseEventVDesk),
		})
		time.Sleep(20 * time.Millisecond)
	}
	ex, ey := normalizeWinMouseCoord(x2, y2, vx, vy, vw, vh)
	return sendWinInputs([]winInput{
		makeWinMouseInput(ex, ey, 0, mouseEventLUp|mouseEventAbs|mouseEventVDesk),
	})
}

func (b *windowsDesktopBackend) Scroll(x, y float64, moveFirst bool, dx, dy int) error {
	if moveFirst {
		vx, vy, vw, vh := winVirtualScreenBounds()
		nx, ny := normalizeWinMouseCoord(x, y, vx, vy, vw, vh)
		if err := sendWinInputs([]winInput{
			makeWinMouseInput(nx, ny, 0, mouseEventMove|mouseEventAbs|mouseEventVDesk),
		}); err != nil {
			return err
		}
		time.Sleep(15 * time.Millisecond)
	}
	inputs := make([]winInput, 0, 2)
	if dy != 0 {
		inputs = append(inputs, makeWinMouseInput(0, 0, uint32(int32(dy*wheelDelta)), mouseEventWheel))
	}
	if dx != 0 {
		inputs = append(inputs, makeWinMouseInput(0, 0, uint32(int32(dx*wheelDelta)), mouseEventHWheel))
	}
	return sendWinInputs(inputs)
}

func (b *windowsDesktopBackend) TypeText(text string) error {
	if text == "" {
		return nil
	}
	units := utf16.Encode([]rune(text))
	inputs := make([]winInput, 0, len(units)*2)
	for _, u := range units {
		switch u {
		case '\n':
			inputs = append(inputs, makeWinKeyInput(0x0D, 0, 0), makeWinKeyInput(0x0D, 0, keyEventKeyUp))
		case '\r':
			continue
		case '\t':
			inputs = append(inputs, makeWinKeyInput(0x09, 0, 0), makeWinKeyInput(0x09, 0, keyEventKeyUp))
		default:
			inputs = append(inputs,
				makeWinKeyInput(0, u, keyEventUnicode),
				makeWinKeyInput(0, u, keyEventUnicode|keyEventKeyUp),
			)
		}
	}
	return sendWinInputs(inputs)
}

func winKeyNameToVK(raw string) (vk uint16, isMod bool, ok bool) {
	k := strings.ToLower(strings.TrimSpace(raw))
	switch k {
	case "ctrl", "control", "lctrl":
		return 0x11, true, true
	case "shift", "lshift":
		return 0x10, true, true
	case "alt", "option", "opt", "menu":
		return 0x12, true, true
	case "cmd", "command", "win", "windows", "meta", "super":
		return 0x5B, true, true
	case "enter", "return":
		return 0x0D, false, true
	case "tab":
		return 0x09, false, true
	case "esc", "escape":
		return 0x1B, false, true
	case "backspace", "bs":
		return 0x08, false, true
	case "delete", "del":
		return 0x2E, false, true
	case "space", "spacebar":
		return 0x20, false, true
	case "left", "arrowleft":
		return 0x25, false, true
	case "up", "arrowup":
		return 0x26, false, true
	case "right", "arrowright":
		return 0x27, false, true
	case "down", "arrowdown":
		return 0x28, false, true
	case "home":
		return 0x24, false, true
	case "end":
		return 0x23, false, true
	case "pageup", "pgup":
		return 0x21, false, true
	case "pagedown", "pgdn":
		return 0x22, false, true
	case "insert", "ins":
		return 0x2D, false, true
	case "-", "minus":
		return 0xBD, false, true
	case "=", "plus", "equal":
		return 0xBB, false, true
	case "/":
		return 0xBF, false, true
	case ".":
		return 0xBE, false, true
	case ",":
		return 0xBC, false, true
	}
	if len(k) == 1 {
		ch := k[0]
		if ch >= 'a' && ch <= 'z' {
			return uint16(ch - 'a' + 'A'), false, true
		}
		if ch >= '0' && ch <= '9' {
			return uint16(ch), false, true
		}
	}
	if strings.HasPrefix(k, "f") && len(k) <= 3 {
		if n, err := strconv.Atoi(k[1:]); err == nil && n >= 1 && n <= 12 {
			return uint16(0x70 + n - 1), false, true
		}
	}
	return 0, false, false
}

func isWinExtendedVK(vk uint16) bool {
	switch vk {
	case 0x21, 0x22, 0x23, 0x24, // PageUp, PageDown, End, Home
		0x25, 0x26, 0x27, 0x28, // Left, Up, Right, Down
		0x2D, 0x2E, // Insert, Delete
		0x5B, 0x5C, // VK_LWIN, VK_RWIN
		0xA3, 0xA5: // VK_RCONTROL, VK_RMENU
		return true
	default:
		return false
	}
}

func makeWinVKInput(vk uint16, keyUp bool) winInput {
	scan, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	flags := uint32(0)
	if isWinExtendedVK(vk) {
		flags |= keyEventExtendedKey
	}
	if keyUp {
		flags |= keyEventKeyUp
	}
	return makeWinKeyInput(vk, uint16(scan), flags)
}

func (b *windowsDesktopBackend) KeyChord(chord []string) error {
	if len(chord) == 0 {
		return errors.New("empty key chord")
	}
	mods := make([]uint16, 0, 3)
	var mainKey uint16
	hasMain := false
	for _, token := range chord {
		vk, isMod, ok := winKeyNameToVK(token)
		if !ok {
			return fmt.Errorf("unsupported Windows key %q", token)
		}
		if isMod {
			mods = append(mods, vk)
		} else {
			mainKey = vk
			hasMain = true
		}
	}

	// Step modifiers, main key, and releases with short delays so Explorer shell
	// hotkeys (Win+D, Win+M, Win+R, Alt+Tab) register reliably.
	if len(mods) > 0 {
		downMods := make([]winInput, 0, len(mods))
		for _, m := range mods {
			downMods = append(downMods, makeWinVKInput(m, false))
		}
		if err := sendWinInputs(downMods); err != nil {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	if hasMain {
		if err := sendWinInputs([]winInput{makeWinVKInput(mainKey, false)}); err != nil {
			return err
		}
		time.Sleep(25 * time.Millisecond)
		if err := sendWinInputs([]winInput{makeWinVKInput(mainKey, true)}); err != nil {
			return err
		}
	}
	if len(mods) > 0 {
		time.Sleep(25 * time.Millisecond)
		upMods := make([]winInput, 0, len(mods))
		for i := len(mods) - 1; i >= 0; i-- {
			upMods = append(upMods, makeWinVKInput(mods[i], true))
		}
		if err := sendWinInputs(upMods); err != nil {
			return err
		}
	}
	return nil
}

func (b *windowsDesktopBackend) ReleaseModifiers() {
	_ = sendWinInputs([]winInput{
		makeWinVKInput(0x11, true), // VK_CONTROL
		makeWinVKInput(0x10, true), // VK_SHIFT
		makeWinVKInput(0x12, true), // VK_MENU
		makeWinVKInput(0x5B, true), // VK_LWIN
		makeWinVKInput(0x5C, true), // VK_RWIN
	})
}

func (b *windowsDesktopBackend) CaptureScreenJPEG(_ context.Context, roi *NormalizedRect) (ObserveScreenResult, error) {
	vx, vy, vw, vh := winVirtualScreenBounds()
	cx, cy, cw, ch := vx, vy, vw, vh
	if roi != nil && roi.W > 0.01 && roi.H > 0.01 {
		rx := clamp01(roi.X)
		ry := clamp01(roi.Y)
		rw := clamp01(roi.W)
		rh := clamp01(roi.H)
		if rx+rw > 1 {
			rw = 1 - rx
		}
		if ry+rh > 1 {
			rh = 1 - ry
		}
		if rw > 0.01 && rh > 0.01 {
			cx = vx + int(math.Round(rx*float64(vw)))
			cy = vy + int(math.Round(ry*float64(vh)))
			cw = int(math.Round(rw * float64(vw)))
			ch = int(math.Round(rh * float64(vh)))
		}
	}

	jpgBytes, outW, outH, err := captureWinRectJPEG(cx, cy, cw, ch, 1280, 75)
	if err != nil {
		return ObserveScreenResult{}, err
	}

	_, fg := enumTopLevelWindows()
	var fgApp, fgTitle string
	if fg != 0 {
		var fgPID uint32
		_, _, _ = procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fgPID)))
		fgApp, _ = winProcessNames(fgPID)
		fgTitle = winWindowTitle(fg)
	}

	return ObserveScreenResult{
		OK:                     true,
		MediaBase64:            base64.StdEncoding.EncodeToString(jpgBytes),
		MimeType:               "image/jpeg",
		Width:                  outW,
		Height:                 outH,
		FrontmostApp:           fgApp,
		FrontmostBundleID:      fgApp,
		WindowTitle:            fgTitle,
		ScreenWidth:            float64(vw),
		ScreenHeight:           float64(vh),
		ScreenRecordingTrusted: true,
		VisionOnly:             true,
	}, nil
}
