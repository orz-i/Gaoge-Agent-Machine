//go:build windows

package hostdesktop

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var (
	hostOLE32    = windows.NewLazySystemDLL("ole32.dll")
	hostOLEAut32 = windows.NewLazySystemDLL("oleaut32.dll")
	// Windows SDK 10.0.26100.0, um/UIAutomationClient.h, DECLSPEC_UUID
	// CUIAutomation/CUIAutomation8 and MIDL_INTERFACE IUIAutomation/IUIAutomation2.
	uiaClass  = windows.GUID{Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201, Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	uiaClass8 = windows.GUID{Data1: 0xe22ad333, Data2: 0xb25f, Data3: 0x460c, Data4: [8]byte{0x83, 0xd0, 0x05, 0x81, 0x10, 0x73, 0x95, 0xc9}}
	uiaIID    = windows.GUID{Data1: 0x30cbe57d, Data2: 0xd9d0, Data3: 0x452a, Data4: [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee}}
	uiaIID2   = windows.GUID{Data1: 0x34723aff, Data2: 0x0c9d, Data3: 0x49d0, Data4: [8]byte{0x98, 0x96, 0x7a, 0xb5, 0x2d, 0xf8, 0xcd, 0x8a}}
	// GetCurrentPatternAs requests the actual pattern interface explicitly;
	// IUnknown's identity pointer need not have the pattern's vtable.
	uiaPatternInterfaces = map[int]windows.GUID{
		uiaInvokePattern:    {Data1: 0xfb377fbe, Data2: 0x8ea6, Data3: 0x46d5, Data4: [8]byte{0x9c, 0x73, 0x64, 0x99, 0x64, 0x2d, 0x30, 0x59}},
		uiaValuePattern:     {Data1: 0xa94cd8b1, Data2: 0x0844, Data3: 0x4cd6, Data4: [8]byte{0x9d, 0x2d, 0x64, 0x05, 0x37, 0xab, 0x39, 0xe9}},
		uiaTogglePattern:    {Data1: 0x94cf8058, Data2: 0x9b8d, Data3: 0x4ab9, Data4: [8]byte{0x8b, 0xfd, 0x4c, 0xd0, 0xa3, 0x3c, 0x8c, 0x70}},
		uiaSelectionPattern: {Data1: 0xa8efa66a, Data2: 0x0fda, Data3: 0x421a, Data4: [8]byte{0x91, 0x94, 0x38, 0x02, 0x1f, 0x35, 0x78, 0xea}},
		uiaExpandPattern:    {Data1: 0x619be086, Data2: 0x1f4e, Data3: 0x4ee4, Data4: [8]byte{0xba, 0xfa, 0x21, 0x01, 0x28, 0x73, 0x87, 0x30}},
		uiaScrollPattern:    {Data1: 0x88f4d42a, Data2: 0xe881, Data3: 0x459d, Data4: [8]byte{0xa7, 0x7c, 0x73, 0xbb, 0xbb, 0x7e, 0x02, 0xdc}},
	}
)

// Slots counted from the C *Vtbl declarations (including IUnknown), not the
// C++ declaration's inherited methods, in SDK 10.0.26100.0 UIAutomationClient.h.
const (
	uiaAddRef                  = 1
	uiaRelease                 = 2
	uiaElementFromHandle       = 6 // IUIAutomationVtbl
	uiaElementFromPoint        = 7
	uiaGetFocusedElement       = 8
	uiaControlViewWalker       = 14
	uiaCreatePropertyCondition = 23
	uiaConnectionTimeout       = 61 // IUIAutomation2Vtbl::put_ConnectionTimeout
	uiaTransactionTimeout      = 63
	uiaSetFocus                = 3 // IUIAutomationElementVtbl
	uiaGetRuntimeID            = 4
	uiaFindFirst               = 5
	uiaGetPatternAs            = 14
	uiaCurrentProcessID        = 20
	uiaCurrentControlType      = 21
	uiaCurrentName             = 23
	uiaCurrentFocused          = 26
	uiaCurrentFocusable        = 27
	uiaCurrentEnabled          = 28
	uiaCurrentAutomationID     = 29
	uiaCurrentPassword         = 35
	uiaCurrentHWND             = 36
	uiaCurrentOffscreen        = 38
	uiaCurrentBounds           = 43
	uiaParent                  = 3 // IUIAutomationTreeWalkerVtbl
	uiaFirstChild              = 4 // IUIAutomationTreeWalkerVtbl
	uiaNextSibling             = 6
	uiaPatternAction           = 3 // Invoke/Value/Toggle/SelectionItem/ExpandCollapse/Scroll
	uiaValueCurrent            = 4 // IUIAutomationValuePatternVtbl
	uiaValueReadOnly           = 5
	uiaToggleCurrent           = 4 // IUIAutomationTogglePatternVtbl
	uiaSelectionCurrent        = 6 // IUIAutomationSelectionItemPatternVtbl
	uiaCollapse                = 4 // IUIAutomationExpandCollapsePatternVtbl
	uiaExpandCurrent           = 5
	// Pattern/property IDs: UIAutomationClient.h; state and ScrollAmount enums:
	// UIAutomationCore.h. TreeScope_Subtree = Element|Children|Descendants = 7.
	uiaInvokePattern     = 10000
	uiaValuePattern      = 10002
	uiaScrollPattern     = 10004
	uiaExpandPattern     = 10005
	uiaSelectionPattern  = 10010
	uiaTogglePattern     = 10015
	uiaRuntimeIDProperty = 30000
	uiaTreeSubtree       = 7
)

type uiaObject struct{ vtable *[85]uintptr }

//go:uintptrescapes
func uiaCall(object *uiaObject, slot int, args ...uintptr) error {
	params := append([]uintptr{uintptr(unsafe.Pointer(object))}, args...)
	result, _, _ := syscall.SyscallN(object.vtable[slot], params...) //nolint:errcheck // COM returns HRESULT; syscall's GetLastError is unrelated.
	runtime.KeepAlive(object)
	return uiaHRESULT(result)
}

func uiaHRESULT(result uintptr) error {
	hr := uint32(result)
	if int32(hr) >= 0 {
		return nil
	}
	switch hr {
	case 0x80040201:
		return ErrDesktopElementStale // UIA_E_ELEMENTNOTAVAILABLE (UIAutomationCoreApi.h)
	case 0x80004001, 0x80004002, 0x80040204:
		return ErrDesktopActionUnsupported
	case 0x80070005:
		return ErrDesktopInputBlocked
	default:
		return fmt.Errorf("windows UI Automation HRESULT 0x%08x", hr)
	}
}

func uiaFree(object *uiaObject) {
	if object != nil {
		_, _, _ = syscall.SyscallN(object.vtable[uiaRelease], uintptr(unsafe.Pointer(object))) //nolint:errcheck // IUnknown::Release returns only a reference count; GetLastError is unrelated.
	}
}

func uiaRetain(object *uiaObject) {
	_, _, _ = syscall.SyscallN(object.vtable[uiaAddRef], uintptr(unsafe.Pointer(object))) //nolint:errcheck // IUnknown::AddRef returns a reference count; GetLastError is unrelated.
}

func uiaNew(class, iid *windows.GUID) (*uiaObject, error) {
	var object *uiaObject
	err := uiaHRESULT(hostCall(hostOLE32, "CoCreateInstance", uintptr(unsafe.Pointer(class)), 0, 1, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&object))))
	if err != nil {
		uiaFree(object)
		return nil, err
	}
	return object, nil
}

func uiaAutomation() (*uiaObject, error) {
	object, err := uiaNew(&uiaClass8, &uiaIID2)
	if err != nil {
		return uiaNew(&uiaClass, &uiaIID)
	}
	return uiaSetTimeouts(object)
}

func uiaSetTimeouts(object *uiaObject) (*uiaObject, error) {
	err := uiaCall(object, uiaConnectionTimeout, 2000)
	if err == nil {
		err = uiaCall(object, uiaTransactionTimeout, 2000)
	}
	if err != nil {
		uiaFree(object)
		return nil, err
	}
	return object, nil
}

type hostUIAJob struct {
	ctx  context.Context
	run  func(*uiaObject) error
	done chan error
}

type hostWindowsAccessibility struct {
	start    sync.Once
	shutdown sync.Once
	jobs     chan hostUIAJob
	stop     chan struct{}
	done     chan struct{}
}

func newHostDesktopAccessibilityDriver() hostDesktopAccessibilityDriver {
	return &hostWindowsAccessibility{jobs: make(chan hostUIAJob), stop: make(chan struct{}), done: make(chan struct{})}
}

func (*hostWindowsAccessibility) info() v1.DesktopAccessibilityInfo {
	return v1.DesktopAccessibilityInfo{Supported: true, Engine: "uia", BackgroundDispatch: true}
}

func (w *hostWindowsAccessibility) worker() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(w.done)
	err := uiaHRESULT(hostCall(hostOLE32, "CoInitializeEx", 0, 0)) // COINIT_MULTITHREADED
	if err == nil {
		defer hostCall(hostOLE32, "CoUninitialize")
	}
	for {
		select {
		case <-w.stop:
			return
		case job := <-w.jobs:
			job.done <- w.runJob(job, err)
		}
	}
}

func (*hostWindowsAccessibility) runJob(job hostUIAJob, initErr error) error {
	if err := job.ctx.Err(); err != nil {
		return err
	}
	if initErr != nil {
		return fmt.Errorf("%w: %w", ErrDesktopAccessibilityUnavailable, initErr)
	}
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	// Each job owns its complete COM graph. No COM pointer survives this call.
	object, err := uiaAutomation()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDesktopAccessibilityUnavailable, err)
	}
	defer uiaFree(object)
	return job.run(object)
}

func (w *hostWindowsAccessibility) call(ctx context.Context, run func(*uiaObject) error) error {
	w.start.Do(func() { go w.worker() })
	job := hostUIAJob{ctx: ctx, run: run, done: make(chan error, 1)}
	select {
	case <-w.stop:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	case w.jobs <- job:
	}
	// Keep the ownership fence until the MTA finishes, even after cancellation.
	// Provider RPCs are bounded by IUIAutomation2's two-second timeouts.
	return <-job.done
}

func (w *hostWindowsAccessibility) close() error {
	w.shutdown.Do(func() {
		// Strict queries use a scoped MTA and never need the legacy worker.
		w.start.Do(func() { close(w.done) })
		close(w.stop)
	})
	<-w.done
	return nil
}

//go:uintptrescapes
func uiaObjectResult(object *uiaObject, slot int, args ...uintptr) (*uiaObject, error) {
	var result *uiaObject
	params := append(args, uintptr(unsafe.Pointer(&result)))
	err := uiaCall(object, slot, params...)
	if err != nil {
		uiaFree(result)
		return nil, err
	}
	return result, nil
}

func uiaInt(object *uiaObject, slot int) (int32, error) {
	var value int32
	err := uiaCall(object, slot, uintptr(unsafe.Pointer(&value)))
	return value, err
}

func uiaBool(object *uiaObject, slot int) bool {
	value, err := uiaInt(object, slot)
	return err == nil && value != 0
}

func uiaString(object *uiaObject, slot, limit int) string {
	var bstr *uint16
	err := uiaCall(object, slot, uintptr(unsafe.Pointer(&bstr)))
	if bstr == nil {
		return ""
	}
	defer hostCall(hostOLEAut32, "SysFreeString", uintptr(unsafe.Pointer(bstr)))
	if err != nil {
		return ""
	}
	length := hostCall(hostOLEAut32, "SysStringLen", uintptr(unsafe.Pointer(bstr)))
	text := []rune(windows.UTF16ToString(unsafe.Slice(bstr, min(int(length), limit*2))))
	return string(text[:min(len(text), limit)])
}

func uiaSetValue(pattern *uiaObject, text string) error {
	units, err := windows.UTF16FromString(text)
	if err != nil {
		return err
	}
	bstr := hostCall(hostOLEAut32, "SysAllocString", uintptr(unsafe.Pointer(&units[0])))
	if bstr == 0 {
		return fmt.Errorf("windows UI Automation: allocate BSTR")
	}
	defer hostCall(hostOLEAut32, "SysFreeString", bstr)
	return uiaCall(pattern, uiaPatternAction, bstr)
}
