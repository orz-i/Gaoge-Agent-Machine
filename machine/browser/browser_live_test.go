package browser

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// This opt-in check exercises actual Chromium DOM semantics and frame delivery;
// the ordinary unit suite uses deterministic CDP stubs and needs no browser.
func TestBrowserLiveEngine(t *testing.T) {
	executable := os.Getenv("GAM_BROWSER_EXECUTABLE")
	if executable == "" {
		t.Skip("set GAM_BROWSER_EXECUTABLE to run the live browser engine fixture")
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/next" {
			_, err := w.Write([]byte(`<html><head><title>Next</title></head><body><h1>Next page</h1></body></html>`))
			if err != nil {
				t.Error(err)
			}
			return
		}
		_, err := w.Write([]byte(`<!doctype html><html><head><title>Live fixture</title></head><body>
<label>Name <input id="name"></label>
<label>Password <input id="password" type="password" value="never-expose-this-password"></label>
<button id="apply" onclick="document.title='Applied';document.getElementById('output').textContent=document.getElementById('name').value">Apply</button>
<button id="double" ondblclick="document.title='Double'">Double</button>
<select id="choice"><option value="a">Alpha</option><option value="b">Beta</option></select>
<a href="/next" id="next">Next</a><p id="output">Waiting</p>
<div style="display:none"><button>Hidden</button></div>
<div style="height:2500px">Scroll space</div>
</body></html>`))
		if err != nil {
			t.Error(err)
		}
	}))
	defer fixture.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := OpenBrowser(ctx, executable)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := b.Navigate(ctx, fixture.URL); err != nil {
		t.Fatal(err)
	}
	snapshot, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Viewport.Width != 1280 || snapshot.Viewport.Height != 800 || snapshot.Title != "Live fixture" {
		t.Fatalf("snapshot: %+v", snapshot)
	}
	var nameRef string
	for _, element := range snapshot.Elements {
		if element.Name == "Hidden" {
			t.Fatal("snapshot included hidden element")
		}
		if strings.Contains(element.Value, "never-expose") {
			t.Fatal("password value leaked")
		}
		if element.Name == "Name" {
			nameRef = element.Ref
		}
	}
	if nameRef == "" {
		t.Fatalf("snapshot has no labelled input: %+v", snapshot.Elements)
	}
	act := func(req v1.BrowserAction) v1.BrowserActionResult {
		t.Helper()
		result, err := b.ExecuteAction(ctx, req)
		if err != nil || !result.OK {
			t.Fatalf("%s: result=%+v error=%v", req.Kind, result, err)
		}
		return result
	}
	act(v1.BrowserAction{Kind: "fill", Ref: nameRef, Text: "Ada"})
	act(v1.BrowserAction{Kind: "type", Ref: nameRef, Text: " Lovelace"})
	act(v1.BrowserAction{Kind: "hover", Selector: "#apply"})
	result := act(v1.BrowserAction{Kind: "click", Selector: "#apply"})
	if result.Title != "Applied" {
		t.Fatalf("action title cache=%q", result.Title)
	}
	act(v1.BrowserAction{Kind: "wait", WaitText: "Ada Lovelace", WaitMs: 1})
	act(v1.BrowserAction{Kind: "select", Selector: "#choice", Value: "b"})
	act(v1.BrowserAction{Kind: "press", Selector: "#name", Key: "Backspace"})
	act(v1.BrowserAction{Kind: "fill", Selector: "#name", Text: ""})
	var value string
	if err := b.run(ctx, chromedp.Value("#name", &value, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if value != "" {
		t.Fatalf("empty fill did not clear field: %q", value)
	}
	result = act(v1.BrowserAction{Kind: "click", Selector: "#double", ClickCount: 2})
	if result.Title != "Double" {
		t.Fatalf("double click did not dispatch: %+v", result)
	}
	act(v1.BrowserAction{Kind: "scroll", Direction: "down"})
	act(v1.BrowserAction{Kind: "scroll", Direction: "up"})
	act(v1.BrowserAction{Kind: "click", Selector: "#next"})
	act(v1.BrowserAction{Kind: "wait", WaitText: "Next page"})
	act(v1.BrowserAction{Kind: "back"})
	act(v1.BrowserAction{Kind: "forward"})
	act(v1.BrowserAction{Kind: "reload"})
	if _, err := b.ExecuteAction(ctx, v1.BrowserAction{Kind: "click", Ref: nameRef}); !errors.Is(err, ErrObservationRequired) {
		t.Fatalf("navigation retained stale ref: %v", err)
	}
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualHistory(ctx, "back"); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualHistory(ctx, "reload"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.run(ctx, chromedp.Focus("#name", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualKeyWithOptions(ctx, "char", "a", "KeyA", "a", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualPaste(ctx, "你好"); err != nil {
		t.Fatal(err)
	}
	if err := b.ManualKeyWithOptions(ctx, "press", "End", "End", "", nil); err != nil {
		t.Fatal(err)
	}
	if err := b.run(ctx, chromedp.Value("#name", &value, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(value, "a你好") {
		t.Fatalf("manual char and paste: %q", value)
	}
	if err := b.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.ExecuteAction(ctx, v1.BrowserAction{Kind: "click", Selector: "#apply"}); !errors.Is(err, ErrObservationRequired) {
		t.Fatalf("handback allowed stale input: %v", err)
	}
	if _, err := b.Screenshot(ctx); err != nil {
		t.Fatal(err)
	}
	act(v1.BrowserAction{Kind: "click", Selector: "#apply"})
	if err := b.ResizeViewport(ctx, 1600, 900); err != nil {
		t.Fatal(err)
	}
	snapshot, err = b.Snapshot(ctx)
	if err != nil || snapshot.Viewport.Width != 1600 || snapshot.Viewport.Height != 900 {
		t.Fatalf("resized snapshot: %+v %v", snapshot, err)
	}
	streamCtx, stopStreams := context.WithCancel(ctx)
	defer stopStreams()
	frames1, frames2 := make(chan struct{}, 1), make(chan struct{}, 1)
	done := make(chan error, 2)
	for _, frames := range []chan struct{}{frames1, frames2} {
		go func() {
			done <- b.StartScreencast(streamCtx, 60, 1280, 800, func(data []byte, width, height int) error {
				if len(data) == 0 || width <= 0 || height <= 0 {
					return errors.New("empty live screencast frame")
				}
				select {
				case frames <- struct{}{}:
				default:
				}
				return nil
			})
		}()
	}
	// Wait until both viewers subscribe before invalidating the page, since CDP
	// sends frames when the content changes rather than at a fixed frame rate.
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		b.castMu.Lock()
		count := len(b.castSubscribers)
		b.castMu.Unlock()
		if count == 2 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	act(v1.BrowserAction{Kind: "fill", Selector: "#name", Text: "frame update"})
	for _, frames := range []chan struct{}{frames1, frames2} {
		select {
		case <-frames:
		case err := <-done:
			t.Fatalf("live stream stopped: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("live viewer received no frames")
		}
	}
	stopStreams()
	for range 2 {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("stream shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("live stream did not stop")
		}
	}
}
