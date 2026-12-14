package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestBrowserControlOwnerGuardsAgentAndManualInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	browser := &Browser{ctx: ctx, gate: make(chan struct{}, 1)}
	browser.gate <- struct{}{}
	if got := browser.ControlOwner(); got != "agent" {
		t.Fatalf("default owner = %q, want agent", got)
	}
	if err := browser.SetControlOwner("invalid"); err == nil {
		t.Fatal("invalid owner accepted")
	}
	if err := browser.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if got := browser.ControlOwner(); got != "manual" {
		t.Fatalf("owner after takeover = %q, want manual", got)
	}
	for name, action := range map[string]func() error{
		"navigate": func() error { return browser.Navigate(ctx, "https://example.test") },
		"click":    func() error { return browser.Click(ctx, "#button") },
		"fill":     func() error { return browser.Fill(ctx, "#input", "value") },
	} {
		if err := action(); !errors.Is(err, ErrManualControl) {
			t.Errorf("agent %s under takeover = %v, want ErrManualControl", name, err)
		}
	}
	if err := browser.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if got := browser.ControlOwner(); got != "agent" {
		t.Fatalf("owner after handback = %q, want agent", got)
	}
	if err := browser.ManualMouse(ctx, "move", 1, 2, "", 0, 0); err == nil {
		t.Fatal("manual mouse input was accepted while agent owns the browser")
	}
	if err := browser.ManualKey(ctx, "down", "Enter", ""); err == nil {
		t.Fatal("manual key input was accepted while agent owns the browser")
	}
}

type browserCDPCommand struct {
	method string
	params any
}
type browserCDPStub struct {
	mu       sync.Mutex
	commands []browserCDPCommand
	evaluate func(string) any
	fail     string
}

func (s *browserCDPStub) Execute(_ context.Context, method string, params, result any) error {
	s.mu.Lock()
	s.commands = append(s.commands, browserCDPCommand{method, params})
	fail := s.fail == method
	s.mu.Unlock()
	if fail {
		return errors.New("fixture CDP failure")
	}
	if method == "Runtime.evaluate" {
		evaluation, ok := params.(*cdpruntime.EvaluateParams)
		if !ok {
			return fmt.Errorf("unexpected evaluate params %T", params)
		}
		expression := evaluation.Expression
		var value any = true
		switch {
		case strings.Contains(expression, "window.__gamSnapshot ="):
			value = v1.BrowserSnapshot{URL: "https://example.test/", Title: "Fixture", Viewport: v1.BrowserViewport{Width: 1280, Height: 800}, Elements: []v1.BrowserSnapshotElement{{Ref: "e1", Tag: "input", Name: "Name", BBox: v1.BrowserRect{X: 10, Y: 20, Width: 100, Height: 30}}}}
		case strings.Contains(expression, "found:r.width"):
			value = map[string]any{"found": true, "tag": "input", "bbox": v1.BrowserRect{X: 10, Y: 20, Width: 100, Height: 30}}
		case expression == "document.title":
			value = "Fixture"
		case strings.Contains(expression, "document.location"):
			value = "https://example.test/"
		case strings.Contains(expression, "document.body ?"):
			value = "Fixture body"
		}
		if s.evaluate != nil {
			if override := s.evaluate(expression); override != nil {
				value = override
			}
		}
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		kind := cdpruntime.TypeObject
		switch value.(type) {
		case string:
			kind = cdpruntime.TypeString
		case bool:
			kind = cdpruntime.TypeBoolean
		}
		returns, ok := result.(*cdpruntime.EvaluateReturns)
		if !ok {
			return fmt.Errorf("unexpected evaluate result %T", result)
		}
		returns.Result = &cdpruntime.RemoteObject{Type: kind, Value: data}
	}
	if method == "Page.captureScreenshot" {
		return json.Unmarshal([]byte(`{"data":"cG5n"}`), result)
	}
	if method == "Page.getNavigationHistory" {
		return json.Unmarshal([]byte(`{"currentIndex":1,"entries":[{"id":1,"url":"https://previous.test/","title":"Previous"},{"id":2,"url":"https://example.test/","title":"Fixture"}]}`), result)
	}
	return nil
}

func newControlledBrowser(t *testing.T) (*Browser, *browserCDPStub) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stub := &browserCDPStub{}
	b := &Browser{ctx: ctx, gate: make(chan struct{}, 1)}
	b.gate <- struct{}{}
	b.execute = func(ctx context.Context, actions ...chromedp.Action) error {
		return chromedp.Tasks(actions).Do(cdp.WithExecutor(ctx, stub))
	}
	return b, stub
}

func TestBrowserOperationKeepsExecutorAndHonorsCallerCancellation(t *testing.T) {
	b, executor := newControlledBrowser(t)
	b.ctx = cdp.WithExecutor(b.ctx, executor)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	op, done, err := b.operation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if cdp.ExecutorFromContext(op) != executor {
		t.Fatal("operation lost the browser executor")
	}
	cancel()
	select {
	case <-op.Done():
	case <-time.After(time.Second):
		t.Fatal("caller cancellation did not interrupt the operation")
	}
	if b.ctx.Err() != nil {
		t.Fatal("caller cancellation closed the browser")
	}
}

func TestBrowserControlEpochAndFreshObservations(t *testing.T) {
	b, _ := newControlledBrowser(t)
	owner, epoch, needed, viewport := b.ControlState()
	if owner != "agent" || epoch != 1 || needed || viewport.Width != 1280 || viewport.Height != 800 {
		t.Fatalf("initial state: %s %d %v %+v", owner, epoch, needed, viewport)
	}
	b.refs = map[string]browserElementRef{"e1": {}}
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	_, epoch, needed, _ = b.ControlState()
	if epoch != 2 || !needed || len(b.refs) != 0 {
		t.Fatalf("takeover: epoch=%d needed=%v refs=%v", epoch, needed, b.refs)
	}
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	_, epoch, _, _ = b.ControlState()
	if epoch != 2 {
		t.Fatal("idempotent owner update changed epoch")
	}
	if _, err := b.Page(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _, needed, _ = b.ControlState()
	if !needed {
		t.Fatal("manual observation cleared handback requirement")
	}
	if err := b.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	_, epoch, needed, _ = b.ControlState()
	if epoch != 3 || !needed {
		t.Fatal("handback did not fence agent input")
	}
	for _, kind := range []string{"click", "fill", "type", "press", "scroll", "hover", "select", "back", "forward", "reload"} {
		_, err := b.ExecuteAction(context.Background(), v1.BrowserAction{Kind: kind, Selector: "#name", Key: "Enter"})
		if !errors.Is(err, ErrObservationRequired) {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if _, err := b.PageInfo(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _, needed, _ = b.ControlState()
	if !needed {
		t.Fatal("PageInfo acknowledged an observation")
	}
	if _, err := b.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _, needed, _ = b.ControlState()
	if needed {
		t.Fatal("snapshot did not acknowledge observation")
	}
	if _, err := b.ExecuteAction(context.Background(), v1.BrowserAction{Kind: "fill", Ref: "e1", Value: "value"}); err != nil {
		t.Fatal(err)
	}
	for _, observe := range []func() error{
		func() error { _, err := b.Page(context.Background()); return err },
		func() error { _, err := b.Screenshot(context.Background()); return err },
	} {
		if err := b.SetControlOwner("manual"); err != nil {
			t.Fatal(err)
		}
		if err := b.SetControlOwner("agent"); err != nil {
			t.Fatal(err)
		}
		if err := observe(); err != nil {
			t.Fatal(err)
		}
		_, _, needed, _ = b.ControlState()
		if needed {
			t.Fatal("fresh observation did not unblock actions")
		}
	}
}

func TestBrowserTakeoverDoesNotWaitForGate(t *testing.T) {
	b, _ := newControlledBrowser(t)
	<-b.gate
	done := make(chan error, 1)
	go func() { done <- b.SetControlOwner("manual") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("takeover blocked on gate")
	}
	b.gate <- struct{}{}
	if err := b.runOwned(context.Background(), "agent"); !errors.Is(err, ErrManualControl) {
		t.Fatal(err)
	}
	if err := b.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if err := b.runControlled(context.Background(), "agent", false); err != nil {
		t.Fatalf("explicit navigation should bypass fresh observation: %v", err)
	}
	started := make(chan struct{})
	done = make(chan error, 1)
	go func() {
		done <- b.runControlled(context.Background(), "agent", false, chromedp.ActionFunc(func(ctx context.Context) error { close(started); <-ctx.Done(); return ctx.Err() }))
	}()
	<-started
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrManualControl) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("takeover did not cancel active input")
	}
}

func TestBrowserObservationCannotClearConcurrentHandback(t *testing.T) {
	b, _ := newControlledBrowser(t)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- b.observe(context.Background(), chromedp.ActionFunc(func(context.Context) error { close(started); <-release; return nil }))
	}()
	<-started
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := b.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_, _, needed, _ := b.ControlState()
	if !needed {
		t.Fatal("stale observation cleared concurrent handback")
	}
}

func TestBrowserManualRichInput(t *testing.T) {
	b, stub := newControlledBrowser(t)
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := b.ManualKeyWithOptions(ctx, "char", "a", "KeyA", "a", []string{"alt", "ctrl", "meta", "shift"}); err != nil {
		t.Fatal(err)
	}
	key, ok := stub.commands[0].params.(*input.DispatchKeyEventParams)
	if !ok {
		t.Fatalf("key params: %T", stub.commands[0].params)
	}
	if key.Text != "a" || key.Key != "a" || key.Code != "KeyA" || key.Modifiers != 15 {
		t.Fatalf("char event: %+v", key)
	}
	if err := b.ManualKey(ctx, "char", "a", "a"); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualKeyWithOptions(ctx, "press", "Enter", "Enter", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualPaste(ctx, "你好 world"); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualMouseWithOptions(ctx, "click", 10, 20, "left", 0, 0, 99, []string{"shift"}); err != nil {
		t.Fatal(err)
	}
	last, ok := stub.commands[len(stub.commands)-1].params.(*input.DispatchMouseEventParams)
	if !ok {
		t.Fatal("last command is not a mouse event")
	}
	if last.ClickCount != 3 || last.Modifiers != 8 || last.Type != input.MouseReleased {
		t.Fatalf("mouse options: %+v", last)
	}
	for _, call := range []func() error{
		func() error { return b.ManualPaste(ctx, strings.Repeat("x", (16<<10)+1)) },
		func() error { return b.ManualKey(ctx, "char", "a", "") },
		func() error { return b.ManualKey(ctx, "down", "Enter", "text") },
		func() error { return b.ManualKeyWithOptions(ctx, "press", "a", "", "", []string{"bad"}) },
		func() error { return b.ManualMouse(ctx, "move", math.NaN(), 1, "", 0, 0) },
		func() error { return b.ManualHistory(ctx, "invalid") },
		func() error { return b.ResizeViewport(ctx, 319, 800) },
	} {
		if err := call(); err == nil {
			t.Fatal("invalid manual input accepted")
		}
	}
	if err := b.ResizeViewport(ctx, 1920, 1080); err != nil {
		t.Fatal(err)
	}
	_, _, _, viewport := b.ControlState()
	if viewport.Width != 1920 || viewport.Height != 1080 {
		t.Fatalf("viewport=%+v", viewport)
	}
}

func TestBrowserActionGesturesDoNotContainSensitiveText(t *testing.T) {
	b, stub := newControlledBrowser(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gestures, _ := b.SubscribeEvents(ctx)
	for _, kind := range []string{"fill", "type", "click", "hover", "press", "scroll", "select", "wait"} {
		req := v1.BrowserAction{Kind: kind, Selector: "#secret", Text: "secret-password-123", Key: "Enter", WaitMs: 1}
		result, err := b.ExecuteAction(ctx, req)
		if err != nil || !result.OK {
			t.Fatalf("%s: %+v %v", kind, result, err)
		}
		var actionID string
		for _, phase := range []string{"target", "dispatched", "completed"} {
			select {
			case gesture := <-gestures:
				data, err := json.Marshal(gesture)
				if err != nil {
					t.Fatal(err)
				}
				if gesture.Phase != phase || strings.Contains(string(data), "secret") || len([]rune(gesture.Label)) > 60 {
					t.Fatalf("unsafe or invalid gesture: %s", data)
				}
				if actionID == "" {
					actionID = gesture.ActionID
				}
				if actionID != gesture.ActionID || gesture.Timestamp == "" {
					t.Fatal("gesture identity missing")
				}
				if phase == "target" && kind != "wait" && (gesture.Point == nil || gesture.BBox == nil) {
					t.Fatal("target geometry missing")
				}
			case <-time.After(time.Second):
				t.Fatal("missing gesture")
			}
		}
	}
	stub.fail = "Input.insertText"
	if _, err := b.ExecuteAction(ctx, v1.BrowserAction{Kind: "fill", Selector: "#secret", Value: "sensitive"}); err == nil {
		t.Fatal("CDP failure ignored")
	}
	for _, phase := range []string{"target", "dispatched", "failed"} {
		if gesture := <-gestures; gesture.Phase != phase {
			t.Fatalf("failure phase=%s", gesture.Phase)
		}
	}
}

func TestBrowserSnapshotRefsInvalidateOnNavigationAndControl(t *testing.T) {
	b, _ := newControlledBrowser(t)
	snapshot, err := b.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.ObservationID == "" || len(snapshot.Elements) != 1 || b.refs["e1"].observationID != snapshot.ObservationID {
		t.Fatalf("snapshot=%+v refs=%v", snapshot, b.refs)
	}
	b.handlePageEvent(&page.EventFrameNavigated{Frame: &cdp.Frame{ID: "main", URL: "https://next.test/"}})
	if len(b.refs) != 0 {
		t.Fatal("navigation retained refs")
	}
	if _, err := b.ExecuteAction(context.Background(), v1.BrowserAction{Kind: "click", Ref: "e1"}); !errors.Is(err, ErrObservationRequired) {
		t.Fatal(err)
	}
	u, _, _, _, _, _ := b.CachedState()
	if u != "https://next.test/" {
		t.Fatal("URL cache not updated")
	}
	b.handlePageEvent(&page.EventNavigatedWithinDocument{FrameID: "main", URL: "https://next.test/#hash"})
	u, _, _, _, _, _ = b.CachedState()
	if u != "https://next.test/#hash" {
		t.Fatal("same-document URL not cached")
	}
}

type browserQueuedContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *browserQueuedContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func TestBrowserQueuedInputRechecksOwnerAndEpoch(t *testing.T) {
	for _, handback := range []bool{false, true} {
		t.Run(map[bool]string{false: "takeover", true: "handback"}[handback], func(t *testing.T) {
			b, _ := newControlledBrowser(t)
			<-b.gate
			ctx := &browserQueuedContext{Context: context.Background(), waiting: make(chan struct{})}
			done := make(chan error, 1)
			go func() {
				done <- b.runControlled(ctx, "agent", false, chromedp.ActionFunc(func(context.Context) error { t.Error("queued action dispatched after ownership changed"); return nil }))
			}()
			<-ctx.waiting
			if err := b.SetControlOwner("manual"); err != nil {
				t.Fatal(err)
			}
			want := ErrManualControl
			if handback {
				if err := b.SetControlOwner("agent"); err != nil {
					t.Fatal(err)
				}
				want = ErrObservationRequired
			}
			b.gate <- struct{}{}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("queued error=%v want=%v", err, want)
				}
			case <-time.After(time.Second):
				t.Fatal("queued action remained blocked")
			}
		})
	}
}

func TestBrowserActionValidationAndWaitBounds(t *testing.T) {
	x := 1.0
	for _, req := range []v1.BrowserAction{
		{Kind: "unknown"},
		{Kind: "click"},
		{Kind: "click", Selector: "#button", ClickCount: 3},
		{Kind: "click", Selector: "#button", Button: "invalid"},
		{Kind: "click", X: &x},
		{Kind: "fill", Selector: strings.Repeat("x", 1025)},
		{Kind: "type", Text: strings.Repeat("x", (64<<10)+1)},
		{Kind: "scroll", DeltaY: math.Inf(1)},
		{Kind: "scroll", Direction: "invalid"},
		{Kind: "press"},
		{Kind: "press", Key: "Enter", Modifiers: []string{"unknown"}},
		{Kind: "wait"},
		{Kind: "wait", WaitMs: -1},
		{Kind: "wait", WaitMs: 10001},
		{Kind: "navigate", URL: "file:///private"},
	} {
		if err := validateBrowserAction(req); err == nil {
			t.Errorf("accepted invalid action %+v", req)
		}
	}
	b, stub := newControlledBrowser(t)
	stub.fail = "Page.captureScreenshot"
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := b.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Screenshot(context.Background()); err == nil {
		t.Fatal("screenshot failure ignored")
	}
	_, _, needed, _ := b.ControlState()
	if !needed {
		t.Fatal("failed observation cleared requirement")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitBrowserAction(ctx, v1.BrowserAction{Kind: "wait", WaitMs: 10000}); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait cancellation=%v", err)
	}
}

type browserHistoryStub struct {
	index int
	calls []string
}

func (s *browserHistoryStub) Execute(_ context.Context, method string, params, result any) error {
	s.calls = append(s.calls, method)
	switch method {
	case "Page.getNavigationHistory":
		data, err := json.Marshal(map[string]any{"currentIndex": s.index, "entries": []map[string]any{{"id": 1, "url": "https://first.test/", "title": "First"}, {"id": 2, "url": "https://second.test/", "title": "Second"}}})
		if err != nil {
			return err
		}
		return json.Unmarshal(data, result)
	case "Page.navigateToHistoryEntry":
		navigation, ok := params.(*page.NavigateToHistoryEntryParams)
		if !ok {
			return fmt.Errorf("unexpected history params %T", params)
		}
		s.index = int(navigation.EntryID) - 1
	case "Runtime.evaluate":
		returns, ok := result.(*cdpruntime.EvaluateReturns)
		if !ok {
			return fmt.Errorf("unexpected evaluate result %T", result)
		}
		returns.Result = &cdpruntime.RemoteObject{Type: cdpruntime.TypeBoolean, Value: []byte("true")}
	}
	return nil
}

func TestBrowserHistoryRestorationWithoutNetworkResponse(t *testing.T) {
	stub := &browserHistoryStub{index: 1}
	ctx := cdp.WithExecutor(context.Background(), stub)
	back, err := browserHistoryAction("back")
	if err != nil {
		t.Fatal(err)
	}
	if err := back.Do(ctx); err != nil || stub.index != 0 {
		t.Fatalf("back: index=%d error=%v", stub.index, err)
	}
	if err := back.Do(ctx); err == nil {
		t.Fatal("back beyond history accepted")
	}
	forward, err := browserHistoryAction("forward")
	if err != nil {
		t.Fatal(err)
	}
	if err := forward.Do(ctx); err != nil || stub.index != 1 {
		t.Fatalf("forward: index=%d error=%v", stub.index, err)
	}
	if err := forward.Do(ctx); err == nil {
		t.Fatal("forward beyond history accepted")
	}
	if len(stub.calls) == 0 {
		t.Fatal("history did not dispatch CDP commands")
	}
}
