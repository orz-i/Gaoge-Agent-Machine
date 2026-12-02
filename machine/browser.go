package machine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/chromedp"
)

// BrowserPage describes the current document in an owned browser.
type BrowserPage struct {
	URL   string
	Title string
	Text  string
}

// Browser owns a fresh Chromium profile and one target. The gate serializes
// operations without preventing a caller or Close from cancelling a wait.
type Browser struct {
	ctx         context.Context
	cancel      context.CancelFunc
	allocCancel context.CancelFunc
	tmpDir      string
	process     browserProcess
	gate        chan struct{}
	done        chan struct{}
	shutdown    sync.Once
	closeErr    error
}

func OpenBrowser(ctx context.Context, executable string) (*Browser, error) {
	if ctx == nil {
		return nil, errors.New("browser context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(executable) {
		return nil, errors.New("absolute browser executable path required")
	}
	info, err := os.Stat(executable)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !browserExecutable(executable, info) {
		return nil, errors.New("browser executable must be an executable regular file")
	}
	profile, err := os.MkdirTemp("", "gam-browser-profile-")
	if err != nil {
		return nil, err
	}
	opts := []chromedp.ExecAllocatorOption{
		chromedp.ExecPath(executable),
		chromedp.Headless, chromedp.NoFirstRun, chromedp.NoDefaultBrowserCheck,
		chromedp.UserDataDir(profile),
		chromedp.Flag("remote-debugging-address", "127.0.0.1"),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-sync", true),
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("window-size", "1280,800"),
	}
	alloc, allocCancel := chromedp.NewExecAllocator(ctx, opts...)
	browser, browserCancel := chromedp.NewContext(alloc)
	if err = chromedp.Run(browser); err != nil {
		browserCancel()
		allocCancel()
		return nil, errors.Join(fmt.Errorf("start browser: %w", err), removeBrowserProfile(profile))
	}
	process, err := bindBrowserProcess(chromedp.FromContext(browser).Browser.Process())
	if err != nil {
		browserCancel()
		allocCancel()
		return nil, errors.Join(fmt.Errorf("start browser: %w", err), removeBrowserProfile(profile))
	}
	b := &Browser{ctx: browser, cancel: browserCancel, allocCancel: allocCancel, tmpDir: profile, process: process, gate: make(chan struct{}, 1), done: make(chan struct{})}
	b.gate <- struct{}{}
	go func() {
		select {
		case <-ctx.Done():
			b.Close() //nolint:errcheck // Close caches shutdown and profile cleanup errors for the owner's next Close call.
		case <-b.done:
		}
	}()
	if err = ctx.Err(); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	return b, nil
}

func (b *Browser) operation(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, errors.New("operation context required")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if b.ctx == nil {
		return nil, nil, ErrClosed
	}
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-b.ctx.Done():
		return nil, nil, ErrClosed
	case <-b.gate:
	}
	if err := ctx.Err(); err != nil {
		b.gate <- struct{}{}
		return nil, nil, err
	}
	if b.ctx.Err() != nil {
		b.gate <- struct{}{}
		return nil, nil, ErrClosed
	}
	op, cancel := context.WithCancel(b.ctx)
	stop := context.AfterFunc(ctx, cancel)
	return op, func() { stop(); cancel(); b.gate <- struct{}{} }, nil
}

func (b *Browser) run(ctx context.Context, actions ...chromedp.Action) error {
	op, done, err := b.operation(ctx)
	if err != nil {
		return err
	}
	defer done()
	err = chromedp.Run(op, actions...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (b *Browser) Navigate(ctx context.Context, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if raw != "about:blank" && (u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https")) {
		return errors.New("browser URL must use HTTP(S) without credentials or about:blank")
	}
	return b.run(ctx, chromedp.Navigate(raw))
}

func (b *Browser) Page(ctx context.Context) (BrowserPage, error) {
	var p BrowserPage
	err := b.run(ctx, chromedp.Location(&p.URL), chromedp.Title(&p.Title), chromedp.Text("body", &p.Text, chromedp.ByQuery))
	return p, err
}

func (b *Browser) Screenshot(ctx context.Context) ([]byte, error) {
	var data []byte
	err := b.run(ctx, chromedp.CaptureScreenshot(&data))
	return data, err
}

func (b *Browser) Click(ctx context.Context, selector string) error {
	if strings.TrimSpace(selector) == "" || len(selector) > 1024 {
		return errors.New("invalid browser selector")
	}
	return b.run(ctx, chromedp.Click(selector, chromedp.ByQuery))
}

func (b *Browser) Fill(ctx context.Context, selector, value string) error {
	if strings.TrimSpace(selector) == "" || len(selector) > 1024 || len(value) > 64<<10 {
		return errors.New("invalid browser input")
	}
	return b.run(ctx, chromedp.Clear(selector, chromedp.ByQuery), chromedp.SendKeys(selector, value, chromedp.ByQuery))
}

// removeBrowserProfile handles late file writes by Chromium subprocesses
// after the owned browser has exited. Do not hide persistent cleanup errors.
func removeBrowserProfile(profile string) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := os.RemoveAll(profile)
		if err == nil || !profileBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// Close requests graceful browser shutdown when idle, otherwise cancels the
// active operation before waiting for exit and removing the owned profile.
// It is safe to call concurrently.
func (b *Browser) Close() error {
	if b.ctx == nil {
		return nil
	}
	b.shutdown.Do(func() {
		// Keep the gate while attempting a bounded graceful close. An active
		// operation must still be interrupted rather than delaying shutdown.
		idle := false
		var gracefulErr error
		select {
		case <-b.gate:
			idle = true
			if b.ctx.Err() == nil {
				ctx, cancel := context.WithTimeout(b.ctx, 2*time.Second)
				gracefulErr = chromedp.Cancel(ctx)
				cancel()
			}
		default:
		}
		// Always wait for the owned allocation, even if graceful close failed.
		b.cancel()
		b.allocCancel()
		if !idle {
			<-b.gate
		}
		b.closeErr = errors.Join(gracefulErr, b.process.close(), removeBrowserProfile(b.tmpDir))
		close(b.done)
	})
	<-b.done
	return b.closeErr
}
