//go:build windows

package hostdesktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type uiaTestWindowClass struct {
	size, style                                                        uint32
	proc                                                               uintptr
	classExtra, windowExtra                                            int32
	instance, icon, cursor, background, menuName, className, smallIcon uintptr
}

type uiaTestWindow struct {
	hwnd, button, checkbox, edit, password uintptr
	clicks                                 atomic.Int32
	clicked                                chan struct{}
	done                                   chan struct{}
}

var (
	uiaTestWindows      sync.Map
	uiaTestClassID      atomic.Uint64
	uiaTestMessages     sync.Map
	uiaTestStalePattern = syscall.NewCallback(func(_, _, _, _ uintptr) uintptr { return 0x80040201 })
	uiaTestWindowProc   = syscall.NewCallback(func(hwnd, message, wp, lp uintptr) uintptr {
		if message == 0x8001 {
			if work, ok := uiaTestMessages.LoadAndDelete(wp); ok {
				if run, valid := work.(func()); valid {
					run()
				}
			}
			return 0
		}
		switch message {
		case 0x0111: // WM_COMMAND; HIWORD(wParam)==BN_CLICKED
			if fixture, ok := uiaTestWindows.Load(hwnd); ok && wp>>16 == 0 && wp&0xffff == 101 {
				window, valid := fixture.(*uiaTestWindow)
				if valid {
					window.clicks.Add(1)
					select {
					case window.clicked <- struct{}{}:
					default:
					}
				}
			}
		case 0x0002: // WM_DESTROY
			hostCall(hostUser32, "PostQuitMessage", 0)
			return 0
		}
		return hostCall(hostUser32, "DefWindowProcW", hwnd, message, wp, lp)
	})
)

func uiaTestUTF16(text string) *uint16 {
	ptr, err := windows.UTF16PtrFromString(text)
	if err != nil {
		panic(err)
	}
	return ptr
}

func newUIATestWindow(t *testing.T) *uiaTestWindow {
	t.Helper()
	fixture := &uiaTestWindow{clicked: make(chan struct{}, 10), done: make(chan struct{})}
	ready := make(chan error, 1)
	go fixture.loop(ready)
	if err := <-ready; err != nil {
		<-fixture.done
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hostCall(hostUser32, "PostMessageW", fixture.hwnd, 0x0010, 0, 0) == 0 {
			t.Error("close native UIA fixture")
		} // WM_CLOSE
		select {
		case <-fixture.done:
		case <-time.After(5 * time.Second):
			t.Error("native UIA fixture did not stop")
		}
	})
	return fixture
}

func (fixture *uiaTestWindow) loop(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(fixture.done)
	instance := hostCall(hostKernel32, "GetModuleHandleW", 0)
	name := uiaTestUTF16(fmt.Sprintf("GAM_UIA_Test_%d", uiaTestClassID.Add(1)))
	class := uiaTestWindowClass{size: uint32(unsafe.Sizeof(uiaTestWindowClass{})), style: 8, proc: uiaTestWindowProc, instance: instance, className: uintptr(unsafe.Pointer(name))} // CS_DBLCLKS
	if hostCall(hostUser32, "RegisterClassExW", uintptr(unsafe.Pointer(&class))) == 0 {
		ready <- hostWindowsError("register UIA fixture class")
		return
	}
	defer hostCall(hostUser32, "UnregisterClassW", uintptr(unsafe.Pointer(name)), instance)
	fixture.hwnd = hostCall(hostUser32, "CreateWindowExW", 0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(uiaTestUTF16("GAM UIA native fixture"))), 0x00cf0000, 80, 80, 560, 320, 0, 0, instance, 0) // WS_OVERLAPPEDWINDOW
	if fixture.hwnd == 0 {
		ready <- hostWindowsError("create UIA fixture")
		return
	}
	uiaTestWindows.Store(fixture.hwnd, fixture)
	defer uiaTestWindows.Delete(fixture.hwnd)
	defer hostCall(hostUser32, "DestroyWindow", fixture.hwnd)
	fixture.button = fixture.child("BUTTON", "Test Invoke Button", 0, 101, 20)
	fixture.checkbox = fixture.child("BUTTON", "Test Toggle Check", 3, 102, 70)      // BS_AUTOCHECKBOX
	fixture.edit = fixture.child("EDIT", "", 0x00800080, 103, 120)                   // WS_BORDER | ES_AUTOHSCROLL
	fixture.password = fixture.child("EDIT", "SuperSecret123", 0x008000a0, 104, 170) // ES_PASSWORD
	if fixture.button == 0 || fixture.checkbox == 0 || fixture.edit == 0 || fixture.password == 0 {
		ready <- hostWindowsError("create UIA fixture controls")
		return
	}
	hostCall(hostUser32, "ShowWindow", fixture.hwnd, 4) // SW_SHOWNOACTIVATE
	hostCall(hostUser32, "UpdateWindow", fixture.hwnd)
	ready <- nil
	var message hostWinMessage
	for int32(hostCall(hostUser32, "GetMessageW", uintptr(unsafe.Pointer(&message)), 0, 0, 0)) > 0 {
		hostCall(hostUser32, "TranslateMessage", uintptr(unsafe.Pointer(&message)))
		hostCall(hostUser32, "DispatchMessageW", uintptr(unsafe.Pointer(&message)))
	}
}

func (fixture *uiaTestWindow) child(class, title string, style, id, y uintptr) uintptr {
	return hostCall(hostUser32, "CreateWindowExW", 0, uintptr(unsafe.Pointer(uiaTestUTF16(class))), uintptr(unsafe.Pointer(uiaTestUTF16(title))), 0x50010000|style, 20, y, 350, 34, fixture.hwnd, id, hostCall(hostKernel32, "GetModuleHandleW", 0), 0)
}

func uiaTestCursor(t *testing.T) hostWinPoint {
	t.Helper()
	var point hostWinPoint
	if hostCall(hostUser32, "GetCursorPos", uintptr(unsafe.Pointer(&point))) == 0 {
		t.Fatal("GetCursorPos")
	}
	return point
}

func uiaAssertNoPhysicalInput(t *testing.T, driver *hostWindowsDriver, fixture *uiaTestWindow, before hostWinPoint) {
	t.Helper()
	driver.mu.Lock()
	injected := !driver.injectedAt.IsZero()
	driver.mu.Unlock()
	if injected {
		t.Fatal("non-cursor UIA/background path unexpectedly called SendInput")
	}
	after := uiaTestCursor(t)
	if after == before {
		return
	}
	var rect hostWinRect
	if hostCall(hostUser32, "GetWindowRect", fixture.hwnd, uintptr(unsafe.Pointer(&rect))) != 0 &&
		after.x >= rect.left && after.x <= rect.right && after.y >= rect.top && after.y <= rect.bottom {
		t.Fatalf("physical cursor moved into fixture window: %+v -> %+v (rect %+v)", before, after, rect)
	}
}

func uiaTestClicked(t *testing.T, fixture *uiaTestWindow, count int32) {
	t.Helper()
	select {
	case <-fixture.clicked:
		if got := fixture.clicks.Load(); got != count {
			t.Fatalf("BN_CLICKED count %d, want %d", got, count)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing BN_CLICKED")
	}
}

func uiaTestOnWindowThread(t *testing.T, fixture *uiaTestWindow, run func()) {
	t.Helper()
	done := make(chan struct{})
	id := uintptr(uiaTestClassID.Add(1))
	uiaTestMessages.Store(id, func() { run(); close(done) })
	if hostCall(hostUser32, "PostMessageW", fixture.hwnd, 0x8001, id, 0) == 0 {
		uiaTestMessages.Delete(id)
		t.Fatal("post UI fixture work")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("UI fixture work timed out")
	}
}

// A created HWND is not yet observable by the production window enumerator or
// UI Automation. Wait for this specific fixture's message loop and native
// provider; never retry the snapshot, any input action, or the assertions.
func waitForUIATestFixture(t *testing.T, ctx context.Context, fixture *uiaTestWindow, driver *hostWindowsDriver) {
	t.Helper()
	uiaTestOnWindowThread(t, fixture, func() {
		for id, child := range map[uintptr]uintptr{101: fixture.button, 102: fixture.checkbox, 103: fixture.edit, 104: fixture.password} {
			if hostCall(hostUser32, "GetDlgItem", fixture.hwnd, id) != child {
				t.Errorf("fixture control %d is not attached to its window", id)
			}
		}
	})
	displays, err := driver.displays()
	if err != nil {
		t.Fatal(err)
	}
	uia, ok := driver.accessibility().(*hostWindowsAccessibility)
	if !ok {
		t.Fatal("expected a real Windows UIA provider")
	}
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	id := fmt.Sprintf("0x%x", fixture.hwnd)
	for {
		_, items, err := driver.windows(displays)
		if err != nil {
			t.Fatal(err)
		}
		listed := matchHostWindow(items, id, "") == fixture.hwnd
		if listed {
			err = uia.call(deadline, func(a *uiaObject) error {
				root, probeErr := uiaObjectResult(a, uiaElementFromHandle, fixture.hwnd)
				if probeErr != nil {
					return probeErr
				}
				if root == nil {
					return ErrDesktopElementNotFound
				}
				uiaFree(root)
				return nil
			})
			if err == nil {
				return
			}
			if !errors.Is(err, ErrDesktopElementNotFound) {
				t.Fatalf("UIA fixture provider %s: %v", id, err)
			}
		}
		select {
		case <-deadline.Done():
			t.Fatalf("UIA fixture %s not ready: enumerated=%t, visible=%t, windows=%d: %v", id, listed, hostCall(hostUser32, "IsWindowVisible", fixture.hwnd) != 0, len(items), deadline.Err())
		case <-tick.C:
		}
	}
}

func TestWindowsUIARealControls(t *testing.T) {
	if !HostDesktopAvailable() {
		t.Skip("no interactive Windows input desktop")
	}
	ensureHostDPI()
	fixture := newUIATestWindow(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Use the real host driver, with no emergency hotkey/physical-override monitor
	// competing with other interactive smoke tests for the same hotkey.
	driver := &hostWindowsDriver{held: make(map[hostHeldInput]struct{})}
	d, err := newHostDesktop(ctx, HostDesktopOptions{}, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	waitForUIATestFixture(t, ctx, fixture, driver)
	before := uiaTestCursor(t)
	snapshot, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true, WindowID: fmt.Sprintf("0x%x", fixture.hwnd)})
	if err != nil {
		t.Fatal(err)
	}
	uiaAssertNoPhysicalInput(t, driver, fixture, before)
	if snapshot.Accessibility == nil || !snapshot.Accessibility.Supported || snapshot.Accessibility.Engine != "uia" {
		t.Fatalf("capability: %+v", snapshot.Accessibility)
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("SuperSecret123")) {
		t.Fatal("password leaked in snapshot")
	}
	refs := make(map[string]string)
	for _, element := range snapshot.Elements {
		t.Logf("UIA role=%s name=%q id=%q password=%t actions=%v bounds=%+v", element.Role, element.Name, element.AutomationID, element.Password, element.Actions, element.Bounds)
		if element.Bounds.Width <= 0 || element.Bounds.Height <= 0 {
			continue
		}
		switch {
		case element.Name == "Test Invoke Button":
			if element.Role != DesktopRoleButton || !slices.Contains(element.Actions, "invoke") {
				t.Fatalf("button: %+v", element)
			}
			refs["button"] = element.Ref
		case element.Name == "Test Toggle Check":
			if element.Role != DesktopRoleCheckbox || !slices.Contains(element.Actions, "toggle") || element.Checked != "off" {
				t.Fatalf("checkbox: %+v", element)
			}
			refs["checkbox"] = element.Ref
		case element.Role == DesktopRoleTextbox && element.Password:
			if element.Value != "" {
				t.Fatal("password value leaked")
			}
			refs["password"] = element.Ref
		case element.Role == DesktopRoleTextbox:
			if !slices.Contains(element.Actions, "set_value") {
				t.Fatalf("edit: %+v", element)
			}
			refs["edit"] = element.Ref
		}
	}
	for _, name := range []string{"button", "checkbox", "edit", "password"} {
		if refs[name] == "" {
			t.Fatalf("missing %s in UIA tree", name)
		}
	}
	for _, tc := range []struct{ name, kind, ref, mode, text, method string }{
		{"invoke", "invoke", refs["button"], "", "", "accessibility"},
		{"toggle", "toggle", refs["checkbox"], "", "", "accessibility"},
		{"value", "set_value", refs["edit"], "", "Hello 中文", "accessibility"},
		{"background click", "click", refs["button"], "background", "", "background"},
		{"background value", "set_value", refs["edit"], "background", "Updated 中文!", "background"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := uiaTestCursor(t)
			result, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: tc.kind, Ref: tc.ref, Mode: tc.mode, Text: tc.text})
			if err != nil || !result.OK || result.Method != tc.method {
				t.Fatalf("action result %+v error %v", result, err)
			}
			switch tc.name {
			case "invoke":
				uiaTestClicked(t, fixture, 1)
			case "toggle":
				var state uintptr
				if hostCall(hostUser32, "SendMessageTimeoutW", fixture.checkbox, 0x00f0, 0, 0, 2, 2000, uintptr(unsafe.Pointer(&state))) == 0 || state != 1 {
					t.Fatalf("checkbox state: %d", state)
				} // BM_GETCHECK
			case "value", "background value":
				if got := hostWindowTitle(fixture.edit); got != tc.text {
					t.Fatalf("text %q, want %q", got, tc.text)
				}
			case "background click":
				uiaTestClicked(t, fixture, 2)
			}
			uiaAssertNoPhysicalInput(t, driver, fixture, before)
		})
	}
	// Filtering must traverse the unmatched window/container ancestors.
	before = uiaTestCursor(t)
	filtered, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{WindowID: snapshot.ElementsWindowID, Role: DesktopRoleButton, Name: "invoke"})
	if err != nil || len(filtered.Elements) != 1 || filtered.Elements[0].Name != "Test Invoke Button" {
		t.Fatalf("filtered tree: %+v %v", filtered.Elements, err)
	}
	uiaAssertNoPhysicalInput(t, driver, fixture, before)
	// Exercise deterministic path relocation for providers without RuntimeId,
	// verify identity checks, and verify destroyed controls become stale.
	target, err := d.resolveDesktopElement(filtered.Elements[0].Ref)
	if err != nil {
		t.Fatal(err)
	}
	locator, ok := target.Locator.(hostUIALocator)
	if !ok {
		t.Fatal("missing UIA locator")
	}
	locator.RuntimeID = nil
	pathTarget := *target
	pathTarget.Locator = locator
	before = uiaTestCursor(t)
	if _, err := d.a11y.performElementAction(ctx, pathTarget, v1.DesktopAction{Kind: "invoke"}); err != nil {
		t.Fatal(err)
	}
	uiaTestClicked(t, fixture, 3)
	uiaAssertNoPhysicalInput(t, driver, fixture, before)
	locator.Name = "wrong identity"
	pathTarget.Locator = locator
	if _, err := d.a11y.performElementAction(ctx, pathTarget, v1.DesktopAction{Kind: "invoke"}); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("path identity: %v", err)
	}
	before = uiaTestCursor(t)
	_, keyErr := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "key", Key: "enter", Ref: filtered.Elements[0].Ref, Mode: "background"})
	if keyErr != nil {
		t.Fatal(keyErr)
	}
	uiaAssertNoPhysicalInput(t, driver, fixture, before)
	uiaTestOnWindowThread(t, fixture, func() { hostCall(hostUser32, "DestroyWindow", fixture.button) })
	before = uiaTestCursor(t)
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "invoke", Ref: filtered.Elements[0].Ref}); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("destroyed element: %v", err)
	}
	uiaAssertNoPhysicalInput(t, driver, fixture, before)
}

func TestWindowsUIABackgroundHotkeyPolicy(t *testing.T) {
	if !HostDesktopAvailable() {
		t.Skip("no interactive Windows input desktop")
	}
	fixture := newUIATestWindow(t)
	for _, keys := range [][]string{{"ctrl", "alt"}, {"win"}} {
		key := "delete"
		if slices.Contains(keys, "win") {
			key = "l"
		}
		err := hostBackgroundKey(context.Background(), fixture.edit, v1.DesktopAction{Kind: "key", Key: key, Modifiers: keys})
		if err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Fatalf("system chord accepted: %v", err)
		}
	}
}

func TestWindowsUIAPatternFailurePreserved(t *testing.T) {
	var vtable [85]uintptr
	vtable[uiaGetPatternAs] = uiaTestStalePattern
	node := uiaObject{vtable: &vtable}
	for _, kind := range []string{"invoke", "click", "set_value", "toggle", "select", "expand", "collapse", "scroll"} {
		if err := uiaElementAction(&node, v1.DesktopAction{Kind: kind}); !errors.Is(err, ErrDesktopElementStale) {
			t.Fatalf("%s: provider failure became %v", kind, err)
		}
	}
}
