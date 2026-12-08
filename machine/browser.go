package machine

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

var ErrManualControl = errors.New("browser is under manual control")

// BrowserPage describes the current document in an owned browser.
type BrowserPage struct {
	URL   string
	Title string
	Text  string
}

// Browser owns a fresh Chromium profile and one target. The gate serializes
// operations without preventing a caller or Close from cancelling a wait.
type Browser struct {
	ctx            context.Context
	cancel         context.CancelFunc
	allocCancel    context.CancelFunc
	tmpDir         string
	process        browserProcess
	gate           chan struct{}
	done           chan struct{}
	shutdown       sync.Once
	closeErr       error
	ownerMu        sync.RWMutex
	owner          string
	screencastGate chan struct{}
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
	b := &Browser{ctx: browser, cancel: browserCancel, allocCancel: allocCancel, tmpDir: profile, process: process, gate: make(chan struct{}, 1), done: make(chan struct{}), screencastGate: make(chan struct{}, 1)}
	b.gate <- struct{}{}
	b.screencastGate <- struct{}{}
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

func (b *Browser) runOwned(ctx context.Context, owner string, actions ...chromedp.Action) error {
	op, done, err := b.operation(ctx)
	if err != nil {
		return err
	}
	defer done()
	if b.ControlOwner() != owner {
		if owner == "agent" {
			return ErrManualControl
		}
		return errors.New("browser is not under manual control")
	}
	err = chromedp.Run(op, actions...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// ControlOwner reports which operator currently owns browser input.
func (b *Browser) ControlOwner() string {
	b.ownerMu.RLock()
	defer b.ownerMu.RUnlock()
	if b.owner == "" {
		return "agent"
	}
	return b.owner
}

// SetControlOwner transfers browser input between the agent and manual operator.
func (b *Browser) SetControlOwner(owner string) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("browser control owner must be agent or manual")
	}
	if b.ctx == nil {
		return ErrClosed
	}
	select {
	case <-b.ctx.Done():
		return ErrClosed
	case <-b.gate:
	}
	defer func() { b.gate <- struct{}{} }()
	if b.ctx.Err() != nil {
		return ErrClosed
	}
	b.ownerMu.Lock()
	b.owner = owner
	b.ownerMu.Unlock()
	return nil
}

func (b *Browser) Navigate(ctx context.Context, raw string) error {
	if b.ControlOwner() == "manual" {
		return ErrManualControl
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if raw != "about:blank" && (u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https")) {
		return errors.New("browser URL must use HTTP(S) without credentials or about:blank")
	}
	return b.runOwned(ctx, "agent", chromedp.Navigate(raw))
}

func (b *Browser) Page(ctx context.Context) (BrowserPage, error) {
	var p BrowserPage
	err := b.run(ctx, chromedp.Location(&p.URL), chromedp.Title(&p.Title), chromedp.Text("body", &p.Text, chromedp.ByQuery))
	return p, err
}

// PageInfo returns only the current URL and title without reading document text.
func (b *Browser) PageInfo(ctx context.Context) (BrowserPage, error) {
	var p BrowserPage
	err := b.run(ctx, chromedp.Location(&p.URL), chromedp.Title(&p.Title))
	return p, err
}

func (b *Browser) Screenshot(ctx context.Context) ([]byte, error) {
	var data []byte
	err := b.run(ctx, chromedp.CaptureScreenshot(&data))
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
	return b.runOwned(ctx, "manual", chromedp.Navigate(rawURL))
}

// ManualMouse dispatches a bounded CDP mouse or wheel event.
func (b *Browser) ManualMouse(ctx context.Context, action string, x, y float64, button string, deltaX, deltaY float64) error {
	if err := validateBrowserMouseCoordinates(x, y, deltaX, deltaY); err != nil {
		return err
	}
	mouseType, buttonType, err := browserMouseEvent(action, button)
	if err != nil {
		return err
	}
	if action == "click" {
		return b.manualClick(ctx, mouseType, buttonType, x, y)
	}
	params := input.DispatchMouseEvent(mouseType, x, y).WithButton(buttonType).WithButtons(browserButtonMask(buttonType, action))
	if action == "wheel" {
		params = params.WithDeltaX(deltaX).WithDeltaY(deltaY)
	}
	return b.runOwned(ctx, "manual", chromedp.ActionFunc(func(ctx context.Context) error { return params.Do(ctx) }))
}

func validateBrowserMouseCoordinates(x, y, deltaX, deltaY float64) error {
	if invalidBrowserNumber(x, 0, 10000) || invalidBrowserNumber(y, 0, 10000) || invalidBrowserNumber(deltaX, -10000, 10000) || invalidBrowserNumber(deltaY, -10000, 10000) {
		return errors.New("invalid browser mouse coordinates")
	}
	return nil
}

func invalidBrowserNumber(value, minValue, maxValue float64) bool {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return true
	}
	return value < minValue || value > maxValue
}

func (b *Browser) manualClick(ctx context.Context, mouseType input.MouseType, button input.MouseButton, x, y float64) error {
	return b.runOwned(ctx, "manual", chromedp.ActionFunc(func(ctx context.Context) error {
		press := input.DispatchMouseEvent(mouseType, x, y).WithButton(button).WithButtons(browserButtonMask(button, "click")).WithClickCount(1)
		if err := press.Do(ctx); err != nil {
			return err
		}
		release := input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(button).WithButtons(0).WithClickCount(1)
		return release.Do(ctx)
	}))
}

func browserMouseEvent(action, button string) (input.MouseType, input.MouseButton, error) {
	buttons := map[string]input.MouseButton{
		"left": input.Left, "middle": input.Middle, "right": input.Right,
		"back": input.Back, "forward": input.Forward,
	}
	switch action {
	case "click":
		value, ok := buttons[nonemptyBrowserButton(button)]
		if ok {
			return input.MousePressed, value, nil
		}
	case "move":
		return input.MouseMoved, input.None, nil
	case "down":
		value, ok := buttons[button]
		if ok {
			return input.MousePressed, value, nil
		}
	case "up":
		value, ok := buttons[button]
		if ok {
			return input.MouseReleased, value, nil
		}
	case "wheel":
		return input.MouseWheel, input.None, nil
	}
	return "", "", errors.New("unsupported browser mouse action or button")
}

func nonemptyBrowserButton(button string) string {
	if button == "" {
		return "left"
	}
	return button
}

func browserButtonMask(button input.MouseButton, action string) int64 {
	if action == "up" {
		return 0
	}
	switch button {
	case input.Left:
		return 1
	case input.Right:
		return 2
	case input.Middle:
		return 4
	case input.Back:
		return 8
	case input.Forward:
		return 16
	default:
		return 0
	}
}

// ManualKey dispatches a CDP keyboard event while manual control is active.
func (b *Browser) ManualKey(ctx context.Context, action, key, text string) error {
	if len(key) > 64 || len(text) > 4096 {
		return errors.New("browser key input exceeds limit")
	}
	var params *input.DispatchKeyEventParams
	switch action {
	case "down":
		if key == "" || text != "" {
			return errors.New("key down requires a key only")
		}
		params = input.DispatchKeyEvent(input.KeyDown).WithKey(key)
	case "up":
		if key == "" || text != "" {
			return errors.New("key up requires a key only")
		}
		params = input.DispatchKeyEvent(input.KeyUp).WithKey(key)
	case "char":
		if text == "" || key != "" {
			return errors.New("character input requires text only")
		}
		params = input.DispatchKeyEvent(input.KeyChar).WithText(text)
	default:
		return errors.New("unsupported browser key action")
	}
	return b.runOwned(ctx, "manual", chromedp.ActionFunc(func(ctx context.Context) error { return params.Do(ctx) }))
}

// StartScreencast streams JPEG frames with one unacknowledged frame at a time.
func (b *Browser) StartScreencast(ctx context.Context, quality int, maxWidth, maxHeight int, onFrame func(data []byte, width, height int) error) (retErr error) {
	if ctx == nil || onFrame == nil {
		return errors.New("screencast context and frame handler are required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.ctx == nil || b.ctx.Err() != nil {
		return ErrClosed
	}
	quality, maxWidth, maxHeight = normalizeScreencastBounds(quality, maxWidth, maxHeight)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.ctx.Done():
		return ErrClosed
	case <-b.screencastGate:
	}
	defer func() { b.screencastGate <- struct{}{} }()
	streamCtx, cancel := context.WithCancel(b.ctx)
	stopParent := context.AfterFunc(ctx, cancel)
	defer func() { stopParent(); cancel() }()
	return b.streamScreencast(ctx, streamCtx, quality, maxWidth, maxHeight, onFrame)
}

func normalizeScreencastBounds(quality, maxWidth, maxHeight int) (int, int, int) {
	quality = min(max(quality, 40), 85)
	if maxWidth <= 0 || maxWidth > 1920 {
		maxWidth = 1280
	}
	if maxHeight <= 0 || maxHeight > 1080 {
		maxHeight = 800
	}
	return quality, maxWidth, maxHeight
}

func (b *Browser) streamScreencast(ctx, streamCtx context.Context, quality, maxWidth, maxHeight int, onFrame func([]byte, int, int) error) (retErr error) {
	frames := make(chan *page.EventScreencastFrame, 1)
	chromedp.ListenTarget(streamCtx, func(event any) {
		frame, ok := event.(*page.EventScreencastFrame)
		if !ok {
			return
		}
		select {
		case frames <- frame:
		case <-streamCtx.Done():
		}
	})
	start := page.StartScreencast().WithFormat(page.ScreencastFormatJpeg).WithQuality(int64(quality)).WithMaxWidth(int64(maxWidth)).WithMaxHeight(int64(maxHeight)).WithEveryNthFrame(1)
	if err := start.Do(streamCtx); err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, page.StopScreencast().Do(b.ctx)) }()
	return b.readScreencastFrames(ctx, frames, onFrame)
}

func (b *Browser) readScreencastFrames(ctx context.Context, frames <-chan *page.EventScreencastFrame, onFrame func([]byte, int, int) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame := <-frames:
			if err := b.deliverScreencastFrame(frame, onFrame); err != nil {
				return err
			}
			if err := page.ScreencastFrameAck(frame.SessionID).Do(b.ctx); err != nil {
				return err
			}
		}
	}
}

func (b *Browser) deliverScreencastFrame(frame *page.EventScreencastFrame, onFrame func([]byte, int, int) error) error {
	data, err := base64.StdEncoding.DecodeString(frame.Data)
	if err != nil {
		return fmt.Errorf("decode browser screencast frame: %w", err)
	}
	width, height := 0, 0
	if frame.Metadata != nil {
		width, height = int(frame.Metadata.DeviceWidth), int(frame.Metadata.DeviceHeight)
	}
	return onFrame(data, width, height)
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
