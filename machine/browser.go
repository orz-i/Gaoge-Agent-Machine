package machine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var (
	ErrManualControl       = errors.New("browser is under manual control")
	ErrObservationRequired = errors.New("browser page changed; capture a fresh snapshot or screenshot before acting")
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
	ctx                           context.Context
	cancel                        context.CancelFunc
	allocCancel                   context.CancelFunc
	tmpDir                        string
	process                       browserProcess
	gate                          chan struct{}
	done                          chan struct{}
	shutdown                      sync.Once
	closeErr                      error
	ownerMu                       sync.RWMutex
	owner                         string
	controlEpoch                  uint64
	observationNeeded             bool
	viewportWidth, viewportHeight int
	cachedURL, cachedTitle        string
	frameID                       cdp.FrameID
	documentEpoch                 uint64
	refs                          map[string]browserElementRef
	activeCancel                  context.CancelFunc
	// execute is nil in production; tests may supply a deterministic CDP runner.
	execute          func(context.Context, ...chromedp.Action) error
	eventMu          sync.Mutex
	eventSubscribers map[*browserEventSubscription]struct{}
	castMu           sync.Mutex
	castLifecycle    sync.Mutex
	castSubscribers  map[chan browserCastFrame]struct{}
	castCancel       context.CancelFunc
	castDone         chan struct{}
	castLast         *browserCastFrame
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
	b := &Browser{ctx: browser, cancel: browserCancel, allocCancel: allocCancel, tmpDir: profile, process: process, gate: make(chan struct{}, 1), done: make(chan struct{}), owner: "agent", controlEpoch: 1, viewportWidth: 1280, viewportHeight: 800, cachedURL: "about:blank"}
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
	b.ownerMu.RLock()
	epoch := b.epochLocked()
	err := b.checkOwnerLocked(owner, needsObservation)
	b.ownerMu.RUnlock()
	if err != nil {
		return err
	}
	op, done, err := b.operation(ctx)
	if err != nil {
		return err
	}
	defer done()
	b.ownerMu.Lock()
	err = b.checkOwnerLocked(owner, needsObservation)
	if err == nil && epoch != b.epochLocked() {
		err = errors.New("browser control changed while input was queued")
		if owner == "agent" {
			err = ErrObservationRequired
		}
	}
	ownedCtx, cancel := context.WithCancel(op)
	if err == nil {
		b.activeCancel = cancel
	}
	b.ownerMu.Unlock()
	if err != nil {
		cancel()
		return err
	}
	defer func() {
		cancel()
		b.ownerMu.Lock()
		b.activeCancel = nil
		b.ownerMu.Unlock()
	}()
	err = b.runActions(ownedCtx, actions...)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.ownerMu.RLock()
	defer b.ownerMu.RUnlock()
	if ownerErr := b.checkOwnerLocked(owner, false); ownerErr != nil {
		return ownerErr
	}
	if epoch != b.epochLocked() && owner == "agent" {
		return ErrObservationRequired
	}
	return err
}

func (b *Browser) checkOwnerLocked(owner string, observation bool) error {
	if b.ownerLocked() != owner {
		if owner == "agent" {
			return ErrManualControl
		}
		return errors.New("browser is not under manual control")
	}
	if owner == "agent" && observation && b.observationNeeded {
		return ErrObservationRequired
	}
	return nil
}

func (b *Browser) ownerLocked() string {
	if b.owner == "" {
		return "agent"
	}
	return b.owner
}

func (b *Browser) epochLocked() uint64 {
	if b.controlEpoch == 0 {
		return 1
	}
	return b.controlEpoch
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

func (b *Browser) ControlState() (string, uint64, bool, v1.BrowserViewport) {
	b.ownerMu.RLock()
	defer b.ownerMu.RUnlock()
	return b.ownerLocked(), b.epochLocked(), b.observationNeeded, b.viewportLocked()
}

func (b *Browser) CachedState() (string, string, string, uint64, bool, v1.BrowserViewport) {
	b.ownerMu.RLock()
	defer b.ownerMu.RUnlock()
	return b.cachedURL, b.cachedTitle, b.ownerLocked(), b.epochLocked(), b.observationNeeded, b.viewportLocked()
}

// ControlOwner reports which operator currently owns browser input.
func (b *Browser) ControlOwner() string {
	b.ownerMu.RLock()
	defer b.ownerMu.RUnlock()
	return b.ownerLocked()
}

// SetControlOwner transfers browser input between the agent and manual operator.
func (b *Browser) SetControlOwner(owner string) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("browser control owner must be agent or manual")
	}
	if b.ctx == nil {
		return ErrClosed
	}
	if b.ctx.Err() != nil {
		return ErrClosed
	}
	b.ownerMu.Lock()
	if b.ownerLocked() == owner {
		b.ownerMu.Unlock()
		return nil
	}
	b.controlEpoch = b.epochLocked() + 1
	b.owner = owner
	b.observationNeeded = true
	b.refs = nil
	if b.activeCancel != nil {
		b.activeCancel()
	}
	b.ownerMu.Unlock()
	b.notifyState()
	return nil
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
		b.ownerMu.Lock()
		b.cachedURL, b.cachedTitle = p.URL, p.Title
		b.ownerMu.Unlock()
		b.notifyState()
		return nil
	})
}

func (b *Browser) refreshPageAction() chromedp.Action {
	var p BrowserPage
	return chromedp.Tasks{chromedp.Location(&p.URL), chromedp.Title(&p.Title), b.cachePageAction(&p)}
}

func (b *Browser) handlePageEvent(event any) {
	b.ownerMu.Lock()
	switch e := event.(type) {
	case *page.EventFrameNavigated:
		if e.Frame == nil || e.Frame.ParentID != "" {
			b.ownerMu.Unlock()
			return
		}
		b.frameID, b.cachedURL, b.cachedTitle = e.Frame.ID, e.Frame.URL, ""
	case *page.EventNavigatedWithinDocument:
		if e.FrameID != b.frameID {
			b.ownerMu.Unlock()
			return
		}
		b.cachedURL = e.URL
	case *page.EventDomContentEventFired:
		b.ownerMu.Unlock()
		// Manual clicks can navigate without a Navigate/Page call. Refresh
		// metadata once per loaded document, outside the synchronous listener.
		go func() {
			ctx, cancel := context.WithTimeout(b.ctx, 3*time.Second)
			defer cancel()
			_ = b.run(ctx, b.refreshPageAction()) //nolint:errcheck // Metadata refresh is best effort; navigation may already have replaced the document.
		}()
		return
	default:
		b.ownerMu.Unlock()
		return
	}
	b.documentEpoch++
	b.refs = nil
	b.ownerMu.Unlock()
	b.notifyState()
}

// observe acknowledges only an observation captured in the same control and
// document epoch. A concurrent takeover can never be cleared by a stale read.
func (b *Browser) observe(ctx context.Context, actions ...chromedp.Action) error {
	var epoch, document uint64
	start := chromedp.ActionFunc(func(context.Context) error {
		b.ownerMu.RLock()
		epoch, document = b.epochLocked(), b.documentEpoch
		b.ownerMu.RUnlock()
		return nil
	})
	finish := chromedp.ActionFunc(func(context.Context) error {
		b.ownerMu.Lock()
		if b.ownerLocked() == "agent" && b.epochLocked() == epoch && b.documentEpoch == document {
			b.observationNeeded = false
		}
		b.ownerMu.Unlock()
		b.notifyState()
		return nil
	})
	return b.run(ctx, append(append([]chromedp.Action{start}, actions...), finish)...)
}

func (b *Browser) ResizeViewport(ctx context.Context, width, height int) error {
	if width < 320 || width > 2560 || height < 240 || height > 1600 {
		return errors.New("browser viewport must be 320..2560 wide and 240..1600 high")
	}
	return b.run(ctx, emulation.SetDeviceMetricsOverride(int64(width), int64(height), 1, false), chromedp.ActionFunc(func(context.Context) error {
		b.ownerMu.Lock()
		b.viewportWidth, b.viewportHeight = width, height
		b.refs = nil
		b.ownerMu.Unlock()
		b.notifyState()
		return nil
	}))
}

// ManualMouse dispatches a bounded CDP mouse or wheel event.
func (b *Browser) ManualMouse(ctx context.Context, action string, x, y float64, button string, deltaX, deltaY float64) error {
	return b.ManualMouseWithOptions(ctx, action, x, y, button, deltaX, deltaY, 1, nil)
}

func (b *Browser) ManualMouseWithOptions(ctx context.Context, action string, x, y float64, button string, deltaX, deltaY float64, clickCount int, modifiers []string) error {
	if err := validateBrowserMouseCoordinates(x, y, deltaX, deltaY); err != nil {
		return err
	}
	actions, err := browserMouseActions(action, x, y, button, deltaX, deltaY, min(max(clickCount, 1), 3), modifiers)
	if err != nil {
		return err
	}
	return b.runOwned(ctx, "manual", actions...)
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

func browserMouseActions(action string, x, y float64, button string, deltaX, deltaY float64, clickCount int, modifiers []string) ([]chromedp.Action, error) {
	mouseType, buttonType, err := browserMouseEvent(action, button)
	if err != nil {
		return nil, err
	}
	mask, err := browserModifiers(modifiers)
	if err != nil {
		return nil, err
	}
	params := input.DispatchMouseEvent(mouseType, x, y).WithButton(buttonType).WithButtons(browserButtonMask(buttonType, action)).WithModifiers(mask)
	if action == "wheel" {
		params = params.WithDeltaX(deltaX).WithDeltaY(deltaY)
	}
	if action == "click" || action == "down" || action == "up" {
		params = params.WithClickCount(int64(clickCount))
	}
	actions := []chromedp.Action{params}
	if action == "click" {
		actions = nil
		for count := 1; count <= clickCount; count++ {
			actions = append(actions, params.WithClickCount(int64(count)), input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(buttonType).WithButtons(0).WithClickCount(int64(count)).WithModifiers(mask))
		}
	}
	return actions, nil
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
	return b.ManualKeyWithOptions(ctx, action, key, "", text, nil)
}

func browserModifiers(modifiers []string) (input.Modifier, error) {
	var mask input.Modifier
	for _, modifier := range modifiers {
		switch strings.ToLower(modifier) {
		case "alt":
			mask |= 1
		case "ctrl":
			mask |= 2
		case "meta":
			mask |= 4
		case "shift":
			mask |= 8
		default:
			return 0, errors.New("unsupported browser modifier")
		}
	}
	return mask, nil
}

func browserKeyActions(action, key, code, text string, modifiers []string) ([]chromedp.Action, error) {
	if err := validateBrowserKeyInput(action, key, code, text); err != nil {
		return nil, err
	}
	mask, err := browserModifiers(modifiers)
	if err != nil {
		return nil, err
	}
	mapping := browserKeyMapping(key, code)
	if action == "press" && text == "" && mapping != nil && mask&7 == 0 {
		text = mapping.Text
	}
	keyEvent := func(kind input.KeyType) *input.DispatchKeyEventParams {
		params := input.DispatchKeyEvent(kind).WithKey(key).WithModifiers(mask)
		if mapping != nil {
			params = params.WithWindowsVirtualKeyCode(mapping.Windows).WithNativeVirtualKeyCode(mapping.Native).WithCode(mapping.Code)
		}
		if code != "" {
			params = params.WithCode(code)
		}
		return params
	}
	switch action {
	case "down":
		return []chromedp.Action{keyEvent(input.KeyDown)}, nil
	case "up":
		return []chromedp.Action{keyEvent(input.KeyUp)}, nil
	case "char":
		return []chromedp.Action{keyEvent(input.KeyChar).WithText(text)}, nil
	default: // validateBrowserKeyInput has restricted this to press.
		actions := []chromedp.Action{keyEvent(input.KeyDown)}
		if text != "" {
			actions = append(actions, keyEvent(input.KeyChar).WithText(text))
		}
		return append(actions, keyEvent(input.KeyUp)), nil
	}
}

func browserKeyMapping(key, code string) *kb.Key {
	for _, candidate := range kb.Keys {
		if candidate.Key == key && (code == "" || candidate.Code == code) {
			return candidate
		}
	}
	return nil
}

func validateBrowserKeyInput(action, key, code, text string) error {
	if len(key) > 64 || len(code) > 64 || len(text) > 4096 {
		return errors.New("browser key input exceeds limit")
	}
	switch action {
	case "down", "up":
		if key == "" || text != "" {
			return errors.New("key down/up requires a key only")
		}
	case "char":
		if text == "" {
			return errors.New("character input requires text")
		}
	case "press":
		if key == "" {
			return errors.New("key press requires a key")
		}
	default:
		return errors.New("unsupported browser key action")
	}
	return nil
}

func (b *Browser) ManualKeyWithOptions(ctx context.Context, action, key, code, text string, modifiers []string) error {
	actions, err := browserKeyActions(action, key, code, text, modifiers)
	if err != nil {
		return err
	}
	return b.runOwned(ctx, "manual", actions...)
}

// ManualPaste inserts composed text without synthesizing physical key events.
func (b *Browser) ManualPaste(ctx context.Context, text string) error {
	if len(text) > 16<<10 {
		return errors.New("browser paste exceeds 16 KiB")
	}
	return b.runOwned(ctx, "manual", input.InsertText(text))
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
