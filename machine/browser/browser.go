package browser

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

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

var (
	ErrManualControl       = control.ErrManualControl
	ErrObservationRequired = control.ErrObservationRequired
	browserControlErrors   = control.Errors{
		Manual:      ErrManualControl,
		Observation: ErrObservationRequired,
		NotManual:   "browser is not under manual control",
	}
)

// BrowserPage describes the current document in an owned browser.
type BrowserPage = v1.BrowserPage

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

	lease                         control.Lease
	viewportWidth, viewportHeight int
	cachedURL, cachedTitle        string
	frameID                       cdp.FrameID
	documentEpoch                 uint64
	refs                          map[string]browserElementRef
	// execute is nil in production; tests may supply a deterministic CDP runner.
	execute func(context.Context, ...chromedp.Action) error
	events  control.EventHub[v1.BrowserGesture]
	screencastHub
	castLifecycle sync.Mutex
	castCancel    context.CancelFunc
	castDone      chan struct{}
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
		chromedp.Flag("headless", "new"), chromedp.NoFirstRun, chromedp.NoDefaultBrowserCheck,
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
	b := &Browser{ctx: browser, cancel: browserCancel, allocCancel: allocCancel, tmpDir: profile, process: process, gate: make(chan struct{}, 1), done: make(chan struct{}), viewportWidth: 1280, viewportHeight: 800, cachedURL: "about:blank"}
	b.gate <- struct{}{}
	chromedp.ListenTarget(browser, b.handlePageEvent)
	if err = b.ResizeViewport(ctx, 1280, 800); err != nil {
		return nil, errors.Join(err, b.Close())
	}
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
	return control.Operation(ctx, b.ctx, b.gate, control.InheritLifetime)
}

func (b *Browser) run(ctx context.Context, actions ...chromedp.Action) error {
	op, done, err := b.operation(ctx)
	if err != nil {
		return err
	}
	defer done()
	err = b.runActions(op, actions...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (b *Browser) runOwned(ctx context.Context, owner string, actions ...chromedp.Action) error {
	return b.runControlled(ctx, owner, owner == "agent", actions...)
}

func (b *Browser) runActions(ctx context.Context, actions ...chromedp.Action) error {
	if b.execute != nil {
		return b.execute(ctx, actions...)
	}
	return chromedp.Run(ctx, actions...)
}

// Explicit navigation may start a fresh page after handback. Other agent
// mutations require an observation; all agent input is fenced by the epoch.
func (b *Browser) runControlled(ctx context.Context, owner string, needsObservation bool, actions ...chromedp.Action) error {
	b.lease.RLock()
	epoch := b.lease.EpochLocked()
	err := b.checkOwnerLocked(owner, needsObservation)
	b.lease.RUnlock()
	if err != nil {
		return err
	}
	op, done, err := b.operation(ctx)
	if err != nil {
		return err
	}
	defer done()
	b.lease.Lock()
	err = b.checkOwnerLocked(owner, needsObservation)
	if err == nil && epoch != b.lease.EpochLocked() {
		err = errors.New("browser control changed while input was queued")
		if owner == "agent" {
			err = ErrObservationRequired
		}
	}
	ownedCtx, cancel := context.WithCancel(op)
	if err == nil {
		b.lease.SetActiveLocked(cancel)
	}
	b.lease.Unlock()
	if err != nil {
		cancel()
		return err
	}
	defer func() {
		cancel()
		b.lease.Lock()
		b.lease.SetActiveLocked(nil)
		b.lease.Unlock()
	}()
	err = b.runActions(ownedCtx, actions...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.lease.RLock()
	defer b.lease.RUnlock()
	if ownerErr := b.checkOwnerLocked(owner, false); ownerErr != nil {
		return ownerErr
	}
	if epoch != b.lease.EpochLocked() && owner == "agent" {
		return ErrObservationRequired
	}
	return err
}

func (b *Browser) checkOwnerLocked(owner string, observation bool) error {
	return b.lease.CheckLocked(owner, owner == "agent" && observation, nil, browserControlErrors)
}

func (b *Browser) viewportLocked() v1.BrowserViewport {
	w, h := b.viewportWidth, b.viewportHeight
	if w == 0 {
		w = 1280
	}
	if h == 0 {
		h = 800
	}
	return v1.BrowserViewport{Width: w, Height: h}
}

// ControlOwner reports which operator currently owns input.
func (b *Browser) ControlOwner() string { return b.lease.Owner() }

func (b *Browser) ControlState() (string, uint64, bool, v1.BrowserViewport) {
	b.lease.RLock()
	defer b.lease.RUnlock()
	owner, epoch, needed := b.lease.StateLocked()
	return owner, epoch, needed, b.viewportLocked()
}

func (b *Browser) CachedState() (string, string, string, uint64, bool, v1.BrowserViewport) {
	b.lease.RLock()
	defer b.lease.RUnlock()
	owner, epoch, needed := b.lease.StateLocked()
	return b.cachedURL, b.cachedTitle, owner, epoch, needed, b.viewportLocked()
}

// SetControlOwner transfers browser input between the agent and manual operator.
func (b *Browser) SetControlOwner(owner string) error {
	return b.lease.Transfer(b.ctx, "browser", owner, func() error {
		b.refs = nil
		return nil
	}, b.events.NotifyState)
}

func (b *Browser) Navigate(ctx context.Context, raw string) error {
	if b.ControlOwner() == "manual" {
		return ErrManualControl
	}
	if err := validateBrowserURL(raw); err != nil {
		return err
	}
	return b.runControlled(ctx, "agent", false, chromedp.Navigate(raw), b.refreshPageAction())
}

func (b *Browser) Page(ctx context.Context) (BrowserPage, error) {
	var p BrowserPage
	err := b.observe(ctx, chromedp.Location(&p.URL), chromedp.Title(&p.Title), chromedp.Evaluate(`document.body ? document.body.innerText : ""`, &p.Text), b.cachePageAction(&p))
	return p, err
}

// PageInfo returns only the current URL and title without reading document text.
func (b *Browser) PageInfo(ctx context.Context) (BrowserPage, error) {
	var p BrowserPage
	err := b.run(ctx, chromedp.Location(&p.URL), chromedp.Title(&p.Title), b.cachePageAction(&p))
	return p, err
}

func (b *Browser) Screenshot(ctx context.Context) ([]byte, error) {
	var data []byte
	err := b.observe(ctx, chromedp.CaptureScreenshot(&data), b.refreshPageAction())
	return data, err
}

func (b *Browser) Click(ctx context.Context, selector string) error {
	if b.ControlOwner() == "manual" {
		return ErrManualControl
	}
	if strings.TrimSpace(selector) == "" || len(selector) > 1024 {
		return errors.New("invalid browser selector")
	}
	return b.runOwned(ctx, "agent", chromedp.Click(selector, chromedp.ByQuery))
}

func (b *Browser) Fill(ctx context.Context, selector, value string) error {
	if b.ControlOwner() == "manual" {
		return ErrManualControl
	}
	if strings.TrimSpace(selector) == "" || len(selector) > 1024 || len(value) > 64<<10 {
		return errors.New("invalid browser input")
	}
	return b.runOwned(ctx, "agent", chromedp.Clear(selector, chromedp.ByQuery), chromedp.SendKeys(selector, value, chromedp.ByQuery))
}

// ManualNavigate navigates only while the operator owns browser input.
func (b *Browser) ManualNavigate(ctx context.Context, rawURL string) error {
	if err := validateBrowserURL(rawURL); err != nil {
		return err
	}
	return b.runOwned(ctx, "manual", chromedp.Navigate(rawURL), b.refreshPageAction())
}

func (b *Browser) cachePageAction(p *BrowserPage) chromedp.Action {
	return chromedp.ActionFunc(func(context.Context) error {
		b.lease.Lock()
		b.cachedURL, b.cachedTitle = p.URL, p.Title
		b.lease.Unlock()
		b.events.NotifyState()
		return nil
	})
}

func (b *Browser) refreshPageAction() chromedp.Action {
	var p BrowserPage
	return chromedp.Tasks{chromedp.Location(&p.URL), chromedp.Title(&p.Title), b.cachePageAction(&p)}
}

func (b *Browser) handlePageEvent(event any) {
	b.lease.Lock()
	switch e := event.(type) {
	case *page.EventFrameNavigated:
		if e.Frame == nil || e.Frame.ParentID != "" {
			b.lease.Unlock()
			return
		}
		b.frameID, b.cachedURL, b.cachedTitle = e.Frame.ID, e.Frame.URL, ""
	case *page.EventNavigatedWithinDocument:
		if e.FrameID != b.frameID {
			b.lease.Unlock()
			return
		}
		b.cachedURL = e.URL
	case *page.EventDomContentEventFired:
		b.lease.Unlock()
		// Manual clicks can navigate without a Navigate/Page call. Refresh
		// metadata once per loaded document, outside the synchronous listener.
		go func() {
			ctx, cancel := context.WithTimeout(b.ctx, 3*time.Second)
			defer cancel()
			_ = b.run(ctx, b.refreshPageAction()) //nolint:errcheck // Metadata refresh is best effort; navigation may already have replaced the document.
		}()
		return
	default:
		b.lease.Unlock()
		return
	}
	b.documentEpoch++
	b.refs = nil
	b.lease.Unlock()
	b.events.NotifyState()
}

// observe acknowledges only an observation captured in the same control and
// document epoch. A concurrent takeover can never be cleared by a stale read.
func (b *Browser) observe(ctx context.Context, actions ...chromedp.Action) error {
	var epoch, document uint64
	start := chromedp.ActionFunc(func(context.Context) error {
		b.lease.RLock()
		epoch, document = b.lease.EpochLocked(), b.documentEpoch
		b.lease.RUnlock()
		return nil
	})
	finish := chromedp.ActionFunc(func(context.Context) error {
		b.lease.Lock()
		if b.documentEpoch == document {
			b.lease.AcknowledgeLocked(epoch)
		}
		b.lease.Unlock()
		b.events.NotifyState()
		return nil
	})
	return b.run(ctx, append(append([]chromedp.Action{start}, actions...), finish)...)
}

func (b *Browser) ResizeViewport(ctx context.Context, width, height int) error {
	if width < 320 || width > 2560 || height < 240 || height > 1600 {
		return errors.New("browser viewport must be 320..2560 wide and 240..1600 high")
	}
	return b.run(ctx, emulation.SetDeviceMetricsOverride(int64(width), int64(height), 1, false), chromedp.ActionFunc(func(context.Context) error {
		b.lease.Lock()
		b.viewportWidth, b.viewportHeight = width, height
		b.refs = nil
		b.lease.Unlock()
		b.events.NotifyState()
		return nil
	}))
}

func browserHistoryAction(action string) (chromedp.Action, error) {
	switch action {
	case "back":
		return browserHistoryStep(-1), nil
	case "forward":
		return browserHistoryStep(1), nil
	case "reload":
		return chromedp.Reload(), nil
	default:
		return nil, errors.New("unsupported browser history action")
	}
}

// Chromium's back/forward cache restores documents without a network response.
// chromedp.NavigateBack/Forward wait for that response and can hang indefinitely;
// dispatch the same CDP history command and wait for the entry and DOM instead.
func browserHistoryStep(delta int64) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		current, entries, err := page.GetNavigationHistory().Do(ctx)
		if err != nil {
			return err
		}
		next := current + delta
		if next < 0 || next >= int64(len(entries)) {
			return errors.New("no browser history entry in that direction")
		}
		entry := entries[next]
		if err := page.NavigateToHistoryEntry(entry.ID).Do(ctx); err != nil {
			return err
		}
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			index, history, err := page.GetNavigationHistory().Do(ctx)
			if err != nil {
				return err
			}
			if index >= 0 && index < int64(len(history)) && history[index].ID == entry.ID {
				var ready bool
				if err := chromedp.Evaluate(`location.href === `+browserJS(entry.URL)+` && (document.readyState === 'interactive' || document.readyState === 'complete')`, &ready).Do(ctx); err != nil {
					return err
				}
				if ready {
					return nil
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
	})
}

func (b *Browser) ManualHistory(ctx context.Context, action string) error {
	history, err := browserHistoryAction(action)
	if err != nil {
		return err
	}
	return b.runOwned(ctx, "manual", history, b.refreshPageAction())
}

func validateBrowserURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if raw != "about:blank" && (u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https")) {
		return errors.New("browser URL must use HTTP(S) without credentials or about:blank")
	}
	return nil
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
