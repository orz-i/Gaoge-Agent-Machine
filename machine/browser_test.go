package machine

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestBrowserAcceptance(t *testing.T) {
	executable := os.Getenv("GAM_BROWSER_EXECUTABLE")
	if executable == "" {
		t.Skip("set GAM_BROWSER_EXECUTABLE to run a fresh browser against a local fixture")
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := w.Write([]byte(`<!doctype html>
<html><head><title>Fixture</title></head><body>
<h1>Browser fixture</h1>
<label>Name <input id="name" value=""></label>
<button id="apply" type="button" onclick="document.title='Applied'; document.getElementById('output').textContent='Hello, '+document.getElementById('name').value">Apply</button>
<p id="output">Waiting</p>
</body></html>`)); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
	profile := b.tmpDir
	if _, err := os.Stat(profile); err != nil {
		t.Fatalf("browser profile was not created: %v", err)
	}

	if err := b.Navigate(ctx, server.URL); err != nil {
		t.Fatal(err)
	}
	page, err := b.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if page.URL != server.URL+"/" || page.Title != "Fixture" || !strings.Contains(page.Text, "Browser fixture") || !strings.Contains(page.Text, "Waiting") {
		t.Fatalf("initial page: %+v", page)
	}
	if err := b.Fill(ctx, "#name", "Ada"); err != nil {
		t.Fatal(err)
	}
	if err := b.Click(ctx, "#apply"); err != nil {
		t.Fatal(err)
	}
	page, err = b.Page(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if page.Title != "Applied" || !strings.Contains(page.Text, "Hello, Ada") {
		t.Fatalf("updated page: %+v", page)
	}

	picture, err := b.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(picture) == 0 {
		t.Fatal("empty screenshot")
	}
	if _, err := png.Decode(bytes.NewReader(picture)); err != nil {
		t.Fatalf("screenshot is not PNG: %v", err)
	}

	cancelled, cancelOperation := context.WithCancel(ctx)
	cancelOperation()
	if _, err := b.Page(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Page error: %v", err)
	}
	// A cancelled queued call cannot block another active call or kill
	// the browser. Hold the gate directly to make the race deterministic.
	_, release, err := b.operation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	_, err = b.Page(queued)
	stop()
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued cancellation: %v", err)
	}
	if _, err = b.Page(ctx); err != nil {
		t.Fatalf("browser after cancelled call: %v", err)
	}
	blocked := make(chan error, 1)
	go func() { blocked <- b.Click(context.Background(), "#missing-element") }()
	deadline := time.Now().Add(time.Second)
	for len(b.gate) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-blocked:
		if err == nil {
			t.Fatal("missing element unexpectedly clicked")
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not release active call")
	}
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile still exists after Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Page(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Page after Close: %v", err)
	}
}

func TestOpenBrowserRejectsUnsupportedURL(t *testing.T) {
	if err := (&Browser{}).Navigate(context.Background(), "file:///tmp/page"); err == nil {
		t.Fatal("file URL accepted")
	}
}
