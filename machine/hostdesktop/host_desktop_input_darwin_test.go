//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// No native post, focus, permissions, or cursor queries in driver tests.
type darwinTestOutput struct {
	events              []darwinInputEvent
	flags               uint64
	checks              int
	denied              error
	displayErr          error
	beforePost          func(darwinInputEvent) error
	focusID, focusTitle string
}

func (o *darwinTestOutput) prepare(ctx context.Context) error { return ctx.Err() }

func (o *darwinTestOutput) ready(context.Context, bool) error {
	o.checks++
	return o.denied
}

func (o *darwinTestOutput) checkDisplay(v1.DesktopDisplay) error { return o.displayErr }
func (o *darwinTestOutput) modifiers() uint64                    { return o.flags }
func (*darwinTestOutput) finish()                                {}

func (o *darwinTestOutput) post(_ context.Context, e darwinInputEvent) error {
	if o.beforePost != nil {
		if err := o.beforePost(e); err != nil {
			return err
		}
	}
	o.events = append(o.events, e)
	return nil
}

func (o *darwinTestOutput) focus(_ context.Context, id, title string, batch darwinInputBatches) error {
	return batch(func() error {
		o.focusID, o.focusTitle = id, title
		return nil
	})
}

type darwinTestDriver struct {
	hostTestDriver
	input darwinInput
}

func (f *darwinTestDriver) execute(ctx context.Context, a v1.DesktopAction, display v1.DesktopDisplay, w, h int, dispatch func(func() error) error) error {
	return f.input.execute(ctx, a, display, w, h, dispatch)
}

func (f *darwinTestDriver) release() error { return f.input.release() }

func (f *darwinTestDriver) displayInvalidated() { f.input.displayInvalidated() }

func newDarwinInputTest(t *testing.T) (*HostDesktop, *darwinTestOutput) {
	t.Helper()
	o := new(darwinTestOutput)
	f := &darwinTestDriver{input: darwinInput{output: o}}
	f.customDisplays = []v1.DesktopDisplay{{ID: "secondary", X: -1920, Y: -80, Width: 1920, Height: 1080, ScaleFactor: 2}}
	d, err := newHostDesktop(t.Context(), HostDesktopOptions{Width: 960, Height: 540}, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, o
}

func TestDarwinInputActionsAndManualHold(t *testing.T) {
	d, o := newDarwinInputTest(t)
	ctx := t.Context()
	result, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "focus_window", WindowID: "42", WindowTitle: "Notes"})
	if err != nil || result.Method != "window" || o.focusID != "42" || o.focusTitle != "Notes" {
		t.Fatalf("focus = %+v, %v, %q %q", result, err, o.focusID, o.focusTitle)
	}
	if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "down", Key: "a"}); err == nil || len(o.events) != 0 {
		t.Fatalf("manual input crossed owner fence: %v", err)
	}
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	for _, a := range []v1.DesktopAction{
		{Kind: "down", Key: "Command"},
		{Kind: "down", Key: "Meta"},
		{Kind: "hotkey", Keys: []string{"C", "cmd", "c"}},
		{Kind: "down", Button: "left", CoordSpace: "normalized", X: 1, Y: 1},
		{Kind: "move", X: 240, Y: 100},
		{Kind: "up", Key: "z"},
	} {
		if err := d.ManualInput(ctx, a); err != nil {
			t.Fatalf("%+v: %v", a, err)
		}
	}
	if len(o.events) != 5 || o.events[0].key != darwinCommand || o.events[1].key != 8 || o.events[2].kind != darwinKeyUp {
		t.Fatalf("repeated/held keys: %+v", o.events)
	}
	for _, e := range o.events {
		if e.flags != darwinCommandFlag {
			t.Fatalf("missing held modifier: %+v", e)
		}
	}
	if down, move := o.events[3], o.events[4]; down.kind != darwinLeftDown || down.point != (darwinInputPoint{-1, 999}) || move.kind != darwinLeftDragged || move.point != (darwinInputPoint{-1440, 120}) {
		t.Fatalf("manual drag: %+v %+v", down, move)
	}
	if err := d.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if len(o.events) != 7 || o.events[5].kind != darwinLeftUp || o.events[5].point != o.events[4].point || o.events[6].key != darwinCommand || o.events[6].flags != 0 {
		t.Fatalf("handback did not release the held inputs: %+v", o.events)
	}
	if err := d.Key(ctx, "z"); !errors.Is(err, ErrDesktopObservationRequired) || len(o.events) != 7 {
		t.Fatalf("handback fence: %v, %+v", err, o.events)
	}
}

func TestDarwinInputPointer(t *testing.T) {
	d, o := newDarwinInputTest(t)
	for _, tc := range []struct {
		a     v1.DesktopAction
		kinds []uint32
	}{
		{v1.DesktopAction{Kind: "right_click"}, []uint32{3, 4}},
		{v1.DesktopAction{Kind: "double_click", Button: "middle"}, []uint32{25, 26, 25, 26}},
		{v1.DesktopAction{Kind: "click", ClickCount: 7}, []uint32{1, 2, 1, 2, 1, 2}},
	} {
		o.events = nil
		tc.a.Modifiers = []string{"shift", "Shift"}
		tc.a.CoordSpace, tc.a.X, tc.a.Y = "normalized_1000", 500, 500
		if _, err := d.ExecuteAction(t.Context(), tc.a); err != nil {
			t.Fatal(err)
		}
		if len(o.events) != len(tc.kinds)+2 || o.events[0].key != darwinShift || o.events[len(o.events)-1].flags != 0 {
			t.Fatalf("click modifiers: %+v", o.events)
		}
		for j, k := range tc.kinds {
			e := o.events[j+1]
			if e.kind != k || e.clicks != 1+j/2 || e.flags != darwinShiftFlag || e.point != (darwinInputPoint{-960, 460}) {
				t.Fatalf("click %d: %+v", j, e)
			}
		}
	}
	for _, tc := range []struct {
		direction string
		dx, dy    int32
	}{{"up", -2, 120}, {"down", -2, -120}, {"left", 120, 12000}, {"right", -120, 12000}} {
		a := v1.DesktopAction{Kind: "scroll", Direction: tc.direction, DeltaX: 2, DeltaY: -15000, CoordSpace: "screen", X: -20, Y: -30}
		if _, err := d.ExecuteAction(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		if e := o.events[len(o.events)-1]; e.kind != darwinScroll || e.dx != tc.dx || e.dy != tc.dy || e.point != (darwinInputPoint{-20, -30}) {
			t.Fatalf("%s scroll = %+v", tc.direction, e)
		}
	}
}

func TestDarwinInputDisplayChange(t *testing.T) {
	d, output := newDarwinInputTest(t)
	output.displayErr = errDesktopDisplayChanged
	click := v1.DesktopAction{Kind: "click", Modifiers: []string{"shift"}}
	if _, err := d.ExecuteAction(t.Context(), click); !errors.Is(err, ErrDesktopObservationRequired) || len(output.events) != 0 {
		t.Fatalf("pointer input on removed display: %v, events %v", err, output.events)
	}
	output.displayErr = nil
	if err := d.Key(t.Context(), "x"); !errors.Is(err, ErrDesktopObservationRequired) || len(output.events) != 0 {
		t.Fatalf("input crossed display change: %v, events %v", err, output.events)
	}
	if s, err := d.Snapshot(t.Context()); err != nil || s.DesktopLocked || s.ObservationNeeded {
		t.Fatalf("fresh display observation: %+v, %v", s, err)
	}
	output.beforePost = func(e darwinInputEvent) error {
		if e.kind == darwinLeftDown {
			output.displayErr = errDesktopDisplayChanged
		}
		return nil
	}
	_, err := d.ExecuteAction(t.Context(), v1.DesktopAction{Kind: "drag", EndX: 123, EndY: 456})
	if !errors.Is(err, ErrDesktopObservationRequired) || len(output.events) != 2 || output.events[1].kind != darwinLeftUp {
		t.Fatalf("drag continued after hotplug: %v, events %v", err, output.events)
	}
}

func TestDarwinInputChordPolicy(t *testing.T) {
	d, o := newDarwinInputTest(t)
	ctx := t.Context()
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	for _, keys := range [][]string{
		{"Q", "Ctrl", "Meta"},
		{"cmd", "shift", "q"},
		{"Cmd", "Option", "Shift", "Q"},
		{"Command", "alt", "esc"},
		{"ctrl", "option", "end"},
		{"ctrl", "alt", "del"},
		{"shift", "Alt", "Control", "Backspace"},
	} {
		if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "hotkey", Keys: keys}); !errors.Is(err, ErrDesktopHotkeyBlocked) || len(o.events) != 0 {
			t.Fatalf("unsafe chord %v: %v, %+v", keys, err, o.events)
		}
	}
	o.flags = darwinControlFlag
	if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "press", Key: "q", Modifiers: []string{"Cmd"}}); !errors.Is(err, ErrDesktopHotkeyBlocked) || len(o.events) != 0 {
		t.Fatalf("physical modifier: %v", err)
	}
	o.flags = 0
	for _, last := range []v1.DesktopAction{{Kind: "down", Key: "ctrl"}, {Kind: "click", Modifiers: []string{"Control"}}} {
		o.events = nil
		for _, key := range []string{"q", "os"} {
			if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "down", Key: key}); err != nil {
				t.Fatal(err)
			}
		}
		if err := d.ManualInput(ctx, last); !errors.Is(err, ErrDesktopHotkeyBlocked) || len(o.events) != 4 || o.events[2].kind != darwinKeyUp || o.events[3].kind != darwinKeyUp {
			t.Fatalf("split chord %+v: %v, %+v", last, err, o.events)
		}
	}
	for _, key := range []string{"L", "C", "Q"} {
		if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "key", Key: key, Modifiers: []string{"Command"}}); err != nil {
			t.Fatalf("ordinary Mac shortcut %s: %v", key, err)
		}
	}
}

func TestDarwinInputUnicodeAndBatchFence(t *testing.T) {
	d, o := newDarwinInputTest(t)
	text := strings.Repeat("x", 15) + "😀你好👩‍💻" + strings.Repeat("語", 256)
	for _, kind := range []string{"type", "char", "paste"} {
		o.events, o.checks = nil, 0
		a := v1.DesktopAction{Kind: kind, Text: text}
		if kind == "type" {
			if _, err := d.ExecuteAction(t.Context(), a); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := d.SetControlOwner("manual"); err != nil {
				t.Fatal(err)
			}
			if err := d.ManualInput(t.Context(), a); err != nil {
				t.Fatal(err)
			}
		}
		var got strings.Builder
		for j, e := range o.events {
			if e.kind != uint32(darwinKeyDown+j%2) || len(e.text) > 16 || e.flags != 0 {
				t.Fatalf("unicode event %d: %+v", j, e)
			}
			if e.kind == darwinKeyDown {
				got.WriteString(string(utf16.Decode(e.text)))
			}
		}
		if got.String() != text || o.checks < 2 || len(o.events)%2 != 0 {
			t.Fatalf("%s split a surrogate pair, lost text or failed to refence", kind)
		}
	}
	o.events = nil
	i := darwinInput{output: o}
	calls := 0
	err := i.execute(t.Context(), v1.DesktopAction{Kind: "paste", Text: text}, v1.DesktopDisplay{}, 0, 0, func(input func() error) error {
		calls++
		if calls == 2 {
			return ErrDesktopManualControl
		}
		return input()
	})
	if !errors.Is(err, ErrDesktopManualControl) || calls != 2 || len(o.events) != 16 || i.holding() {
		t.Fatalf("paste continued past ownership change: %v, %+v", err, o.events)
	}
}

func TestDarwinInputDragAndTakeover(t *testing.T) {
	d, o := newDarwinInputTest(t)
	a := v1.DesktopAction{Kind: "drag", Button: "middle", CoordSpace: "screen", X: -401, Y: 120, EndX: -40, EndY: -70, Modifiers: []string{"option"}}
	if _, err := d.ExecuteAction(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if len(o.events) != 16 || o.checks != 14 || o.events[14].kind != darwinOtherUp || o.events[14].point != (darwinInputPoint{-40, -70}) {
		t.Fatalf("drag: %d checks, %+v", o.checks, o.events)
	}
	var dx, dy int32
	for _, e := range o.events[2:14] {
		if e.kind != darwinOtherDragged || e.button != 2 || e.flags != darwinOptionFlag {
			t.Fatalf("unmodified or wrong-button drag: %+v", e)
		}
		dx, dy = dx+e.dx, dy+e.dy
	}
	if dx != 361 || dy != -190 {
		t.Fatalf("relative drag distance (%d, %d)", dx, dy)
	}
	o.events = nil
	started := make(chan struct{})
	o.beforePost = func(e darwinInputEvent) error {
		if e.kind == darwinOtherDown {
			close(started)
		}
		return nil
	}
	done := make(chan error, 1)
	go func() { _, err := d.ExecuteAction(t.Context(), a); done <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("drag failed to start")
	}
	d.takeDarwinControl(false)
	if err := <-done; !errors.Is(err, ErrDesktopManualControl) {
		t.Fatalf("takeover: %v", err)
	}
	n := len(o.events)
	if n < 4 || n >= 16 || o.events[n-2].kind != darwinOtherUp || o.events[n-2].point != o.events[n-3].point || o.events[n-1].kind != darwinKeyUp {
		t.Fatalf("takeover release: %+v", o.events)
	}
}

func TestDarwinInputCleanupAfterFailure(t *testing.T) {
	d, o := newDarwinInputTest(t)
	ctx := t.Context()
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	for _, a := range []v1.DesktopAction{{Kind: "down", Key: "a"}, {Kind: "down", Button: "left"}} {
		if err := d.ManualInput(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	failed := errors.New("simulated allocation failure")
	o.beforePost = func(e darwinInputEvent) error {
		if e.kind == darwinKeyUp {
			return failed
		}
		return nil
	}
	if err := d.ReleaseTrackedInputs(); !errors.Is(err, failed) || len(o.events) != 3 || o.events[2].kind != darwinLeftUp {
		t.Fatalf("partial release: %v, %+v", err, o.events)
	}
	o.beforePost = nil
	o.denied = ErrDesktopLocked
	if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "press", Key: "s"}); !errors.Is(err, ErrDesktopLocked) || len(o.events) != 3 {
		t.Fatalf("input posted to locked desktop: %v, %+v", err, o.events)
	}
	o.denied = nil
	if _, err := d.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "press", Key: "s"}); err != nil || len(o.events) != 6 || o.events[3].kind != darwinKeyUp || o.events[3].key != 0 || o.events[4].key != 1 {
		t.Fatalf("release not retried first: %v, %+v", err, o.events)
	}
	partial, cancel := context.WithCancel(ctx)
	defer cancel()
	o.beforePost = func(e darwinInputEvent) error { cancel(); return nil }
	i := darwinInput{output: o}
	err := i.execute(partial, v1.DesktopAction{Kind: "hotkey", Keys: []string{"Cmd", "x"}}, v1.DesktopDisplay{}, 0, 0, func(send func() error) error { return send() })
	if !errors.Is(err, context.Canceled) || i.holding() || len(o.events) != 8 || o.events[7].kind != darwinKeyUp || o.events[7].key != darwinCommand {
		t.Fatalf("cancelled chord cleanup: %v, %+v", err, o.events)
	}
}

func TestDarwinInputManualReleaseAndRecovery(t *testing.T) {
	o := new(darwinTestOutput)
	i := darwinInput{output: o}
	send := func(a v1.DesktopAction) {
		t.Helper()
		a.CoordSpace = "screen"
		if err := i.execute(t.Context(), a, v1.DesktopDisplay{}, 0, 0, func(f func() error) error { return f() }); err != nil {
			t.Fatal(err)
		}
	}
	send(v1.DesktopAction{Kind: "down", Key: "control"})
	send(v1.DesktopAction{Kind: "down", Button: "right"})
	send(v1.DesktopAction{Kind: "move", X: -13, Y: 14})
	send(v1.DesktopAction{Kind: "up", Button: "right", X: -13, Y: 14})
	send(v1.DesktopAction{Kind: "up", Key: "ctrl"})
	if err := i.release(); err != nil || i.holding() || len(o.events) != 5 || o.events[2].kind != darwinRightDragged || o.events[3].kind != darwinRightUp || o.events[3].flags != darwinControlFlag || o.events[4].flags != 0 {
		t.Fatalf("manual up followed by disconnect: %v, %+v", err, o.events)
	}
	send(v1.DesktopAction{Kind: "down", Key: "Option"})
	i.retryRelease()
	if len(o.events) != 6 || !i.holding() {
		t.Fatal("recovery released a new hold")
	}
	o.denied = ErrDesktopLocked
	if err := i.release(); !errors.Is(err, ErrDesktopLocked) || len(o.events) != 6 {
		t.Fatalf("posted while locked: %v, %+v", err, o.events)
	}
	o.denied = nil
	i.retryRelease()
	if i.holding() || len(o.events) != 7 || o.events[6].kind != darwinKeyUp || o.events[6].key != darwinOption {
		t.Fatalf("lost release after unlock: %+v", o.events)
	}
}

func TestDarwinManualHoldAcrossLock(t *testing.T) {
	d, output := newDarwinInputTest(t)
	ctx := t.Context()
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "down", Key: "command"}); err != nil {
		t.Fatal(err)
	}
	output.denied = ErrDesktopLocked
	d.setDesktopLocked(true)
	if len(output.events) != 1 {
		t.Fatal("sent input to a locked console")
	}
	output.denied = nil
	if _, err := d.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.ManualInput(ctx, v1.DesktopAction{Kind: "press", Key: "a"}); err != nil {
		t.Fatal(err)
	}
	if len(output.events) != 4 || output.events[1].kind != darwinKeyUp || output.events[1].key != darwinCommand || output.events[2].flags != 0 {
		t.Fatalf("input after unlock inherited an old modifier: %+v", output.events)
	}
}
