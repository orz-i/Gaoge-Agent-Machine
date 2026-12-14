//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Use the production AX, Quartz and ownership paths with a local CF tree and
// a synthetic session. The input table deliberately has no posting functions.
type darwinAXTestDriver struct {
	darwinTestDriver
	api *darwinAPI
}

func (f *darwinAXTestDriver) accessibility() hostDesktopAccessibilityDriver {
	return hostDarwinAccessibility{api: f.api, input: &f.input}
}

func (*darwinAXTestDriver) windows([]v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	w := v1.DesktopWindow{ID: "9", PID: 500, Bounds: v1.DesktopRect{X: -300, Y: 75, Width: 120, Height: 30}}
	return &w, []v1.DesktopWindow{w}, nil
}

func newDarwinAXTestSession(t *testing.T) (*HostDesktop, *darwinQuartzInput) {
	t.Helper()
	a, _, _ := darwinTestAXTree(t)
	darwinTestSession(t, a)
	f := &darwinAXTestDriver{api: a}
	q := &darwinQuartzInput{darwinInputAPI: &darwinInputAPI{desktop: a}, override: &f.input.override}
	q.CGPreflightPostEventAccess = func() bool { return true }
	q.CGPreflightListenEventAccess = func() bool { return true }
	close(q.override.startup())
	f.input.output = q
	d, err := newHostDesktop(t.Context(), HostDesktopOptions{}, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, q
}

func darwinTestAXEditor(t *testing.T, d *HostDesktop) v1.DesktopAction {
	t.Helper()
	s, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{AutomationID: "search-edit"})
	if err != nil || !s.Accessibility.Supported || s.Accessibility.BackgroundDispatch || len(s.Elements) != 1 {
		t.Fatalf("AX query: %+v, %v", s, err)
	}
	return v1.DesktopAction{Kind: "set_value", Ref: s.Elements[0].Ref, Text: "new"}
}

func TestDarwinAXReadAndControlPermissions(t *testing.T) {
	d, q := newDarwinAXTestSession(t)
	q.CGPreflightListenEventAccess = func() bool { return false }
	edit := darwinTestAXEditor(t, d)
	focus := v1.DesktopAction{Kind: "focus_window", WindowID: "9"}
	checkDenied := func() {
		t.Helper()
		for _, action := range []v1.DesktopAction{edit, focus, {Kind: "click"}} {
			if _, err := d.ExecuteAction(t.Context(), action); !errors.Is(err, ErrDesktopInputPermissionRequired) {
				t.Fatalf("%s missing input permission: %v", action.Kind, err)
			}
		}
	}
	checkDenied()
	q.CGPreflightListenEventAccess = func() bool { return true }
	checkDenied() // Permissions alone do not imply a running listener.
	q.override.active.Store(true)
	q.CGPreflightPostEventAccess = func() bool { return false }
	checkDenied()
	q.CGPreflightPostEventAccess = func() bool { return true }
	q.desktop.AXIsProcessTrusted = func() bool { return false }
	checkDenied()
	if d.CachedState().Accessibility.Supported {
		t.Fatal("denied action retained revoked AX access")
	}
	s, err := d.Snapshot(t.Context())
	if err != nil || s.Accessibility.Supported || d.CachedState().Accessibility.Supported {
		t.Fatalf("snapshot retained revoked AX access: %+v, %v", s.Accessibility, err)
	}
	q.desktop.AXIsProcessTrusted = func() bool { return true }
	if _, err := d.ExecuteAction(t.Context(), edit); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("revoked ref usable after grant: %v", err)
	}
	oldRef := edit.Ref
	edit = darwinTestAXEditor(t, d)
	if _, err := d.ExecuteAction(t.Context(), v1.DesktopAction{Kind: "set_value", Ref: oldRef, Text: edit.Text}); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("previous query ref selected a new AX element: %v", err)
	}
	edit.Mode = "background"
	if _, err := d.ExecuteAction(t.Context(), edit); !errors.Is(err, ErrDesktopActionUnsupported) {
		t.Fatalf("background action: %v", err)
	}
	edit.Mode = "accessibility"
	var writes int
	q.desktop.AXUIElementSetAttributeValue = func(_, attr, value uintptr) int32 {
		if attr != q.desktop.keys["AXValue"] || q.desktop.text(value, 10) != edit.Text {
			t.Fatal("unexpected AX target or value")
		}
		writes++
		return 0
	}
	runtime.GC() // Session refs contain only copied Go data across observations.
	if r, err := d.ExecuteAction(t.Context(), edit); err != nil || r.Method != "accessibility" || writes != 1 {
		t.Fatalf("authorized AX edit: %+v, %v, writes=%d", r, err, writes)
	}
}

func TestDarwinAXLookupFence(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		want       error
	}{
		{"edit takeover", "set_value", ErrDesktopManualControl},
		{"focus takeover", "focus_window", ErrDesktopManualControl},
		{"replacement query", "set_value", ErrDesktopElementStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, q := newDarwinAXTestSession(t)
			q.override.active.Store(true)
			action := v1.DesktopAction{Kind: tc.kind, WindowID: "9"}
			if tc.kind == "set_value" {
				action = darwinTestAXEditor(t, d)
			}
			entered, resume := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(resume) })
			defer unblock()
			list := q.desktop.CGWindowListCopyWindowInfo
			q.desktop.CGWindowListCopyWindowInfo = func(opts, id uint32) uintptr {
				close(entered)
				<-resume
				return list(opts, id)
			}
			done := make(chan error, 1)
			go func() {
				_, err := d.ExecuteAction(t.Context(), action)
				done <- err
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("action skipped lookup: %v", err)
			}
			interrupted := make(chan error, 1)
			go func() {
				if errors.Is(tc.want, ErrDesktopElementStale) {
					_, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{Role: DesktopRoleCheckbox})
					interrupted <- err
					return
				}
				d.takeDarwinControl(false)
				interrupted <- nil
			}()
			select {
			case err := <-interrupted:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("native lookup blocked takeover or a replacement query")
			}
			unblock()
			if err := <-done; !errors.Is(err, tc.want) {
				t.Fatalf("prepared action: %v, want %v", err, tc.want)
			}
		})
	}
}

func TestDarwinAXRevokedDuringQuery(t *testing.T) {
	d, q := newDarwinAXTestSession(t)
	edit := darwinTestAXEditor(t, d)
	a := q.desktop
	read := a.AXUIElementCopyAttributeValue
	a.AXUIElementCopyAttributeValue = func(node, key uintptr, out *uintptr) int32 {
		a.AXIsProcessTrusted = func() bool { return false }
		return read(node, key, out)
	}
	s, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{IncludeTree: true})
	if !errors.Is(err, ErrDesktopAccessibilityUnavailable) || len(s.Elements) != 0 {
		t.Fatalf("returned a tree after AX revocation: %+v, %v", s, err)
	}
	if _, err := d.resolveDesktopElement(edit.Ref); !errors.Is(err, ErrDesktopElementStale) || d.CachedState().Accessibility.Supported {
		t.Fatalf("revoked AX retained an old reference: %v", err)
	}
}

func TestDarwinAXDisabledDuringRead(t *testing.T) {
	d, q := newDarwinAXTestSession(t)
	edit := darwinTestAXEditor(t, d)
	q.desktop.AXUIElementCopyMultipleAttributeValues = func(uintptr, uintptr, uint32, *uintptr) int32 {
		return axAPIDisabled
	}
	if _, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{IncludeTree: true}); !errors.Is(err, ErrDesktopAccessibilityUnavailable) {
		t.Fatalf("disabled AX read: %v", err)
	}
	if _, err := d.resolveDesktopElement(edit.Ref); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("disabled AX kept ref: %v", err)
	}
	if s, err := d.Snapshot(t.Context()); err != nil || s.DesktopLocked || s.ActiveWindow == nil {
		t.Fatalf("AX failure disrupted preview: %+v, %v", s, err)
	}
}

func TestDarwinAXTreeReplacement(t *testing.T) {
	d, _ := newDarwinAXTestSession(t)
	edit := darwinTestAXEditor(t, d)
	s, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{IncludeTree: true})
	if err != nil || len(s.Elements) != 4 || s.Elements[0].Ref == edit.Ref || s.Elements[1].ParentRef != s.Elements[0].Ref {
		t.Fatalf("replacement AX tree: %+v, %v", s.Elements, err)
	}
	if _, err := d.ExecuteAction(t.Context(), v1.DesktopAction{Kind: "click", Mode: "input", Ref: edit.Ref}); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("old ref routed to the new tree: %v", err)
	}
}

func TestDarwinAXPointerRequiresCurrentBounds(t *testing.T) {
	d, q := newDarwinAXTestSession(t)
	q.override.active.Store(true)
	edit := darwinTestAXEditor(t, d)
	// The editor's automation ID and identity still match, but its previous
	// center is outside the control. A semantic lookup alone would succeed.
	d.ownerMu.Lock()
	old := d.elements[edit.Ref]
	old.Element.Bounds.X += 300
	d.elements[edit.Ref] = old
	d.ownerMu.Unlock()
	click := v1.DesktopAction{Kind: "click", Ref: edit.Ref, Mode: "input"}
	if _, err := d.ExecuteAction(t.Context(), click); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("used stale pointer coordinates: %v", err)
	}
}

func TestDarwinAXRechecksBeforeWrite(t *testing.T) {
	d, q := newDarwinAXTestSession(t)
	q.override.active.Store(true)
	edit := darwinTestAXEditor(t, d)
	a := q.desktop
	settable := a.AXUIElementIsAttributeSettable
	a.AXUIElementIsAttributeSettable = func(node, key uintptr, out *bool) int32 {
		q.override.active.Store(false)
		return settable(node, key, out)
	}
	if _, err := d.ExecuteAction(t.Context(), edit); !errors.Is(err, ErrDesktopInputPermissionRequired) {
		t.Fatalf("lost listener during AX relocation: %v", err)
	}
	q.override.active.Store(true)
	a.AXUIElementIsAttributeSettable = settable
	a.CGPreflightScreenCaptureAccess = func() bool { return false }
	if _, err := d.ExecuteAction(t.Context(), edit); !errors.Is(err, ErrDesktopCapturePermissionRequired) {
		t.Fatalf("recording permission: %v", err)
	}
	a.CGPreflightScreenCaptureAccess = func() bool { return true }
	if err := d.Key(t.Context(), "a"); !errors.Is(err, ErrDesktopCapturePermissionRequired) {
		t.Fatalf("lost capture error before a new observation: %v", err)
	}
	if state := d.CachedState(); !state.ObservationNeeded || state.ActiveWindow != nil {
		t.Fatalf("stale window after recording permission was revoked: %+v", state)
	}
}

func TestDarwinFocusRechecksEachWrite(t *testing.T) {
	d, q := newDarwinAXTestSession(t)
	a := q.desktop
	var writes []string
	a.AXUIElementIsAttributeSettable = func(_, _ uintptr, out *bool) int32 { *out = true; return 0 }
	for _, stop := range []string{"AXFrontmost", "AXMain"} {
		q.override.active.Store(true)
		writes = nil
		a.AXUIElementSetAttributeValue = func(_, name, _ uintptr) int32 {
			writes = append(writes, a.text(name, 30))
			if name == a.keys[stop] {
				q.override.active.Store(false)
			}
			return 0
		}
		_, err := d.ExecuteAction(t.Context(), v1.DesktopAction{Kind: "focus_window", WindowID: "9"})
		want := []string{"AXFrontmost"}
		if stop == "AXMain" {
			want = append(want, stop)
		}
		if !errors.Is(err, ErrDesktopInputPermissionRequired) || !slices.Equal(writes, want) {
			t.Fatalf("after %s: %v, writes=%v", stop, err, writes)
		}
	}
	q.override.active.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	read := a.CGWindowListCopyWindowInfo
	a.CGWindowListCopyWindowInfo = func(opts, id uint32) uintptr { cancel(); return read(opts, id) }
	i := darwinInput{output: q}
	writes = nil
	err := i.execute(ctx, v1.DesktopAction{Kind: "focus_window", WindowID: "9"}, v1.DesktopDisplay{}, 0, 0, runDarwinTestBatch)
	if !errors.Is(err, context.Canceled) || len(writes) != 0 {
		t.Fatalf("canceled focus: %v, writes=%v", err, writes)
	}
}
