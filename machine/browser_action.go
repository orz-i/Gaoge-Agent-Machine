package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func browserJS(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return "null"
	} // Non-finite coordinates are rejected before dispatch.
	return string(data)
}

type browserActionTarget struct {
	expression string
	point      *v1.BrowserPoint
	bbox       *v1.BrowserRect
	tag        string
}

// ExecuteAction serializes target resolution with dispatch and fences all input
// across ownership changes. Only navigate can bypass the observation requirement.
func (b *Browser) ExecuteAction(ctx context.Context, req v1.BrowserAction) (v1.BrowserActionResult, error) {
	gesture := v1.BrowserGesture{ActionID: browserObservationID(), Kind: req.Kind}
	targetSent := false
	emit := func(phase string) { gesture.Phase = phase; b.emitGesture(gesture) }
	action := chromedp.ActionFunc(func(op context.Context) error {
		if err := validateBrowserAction(req); err != nil {
			return err
		}
		target, err := b.resolveActionTarget(op, req)
		if err != nil {
			return err
		}
		gesture.Point, gesture.BBox = target.point, target.bbox
		// A tag is safe even for password fields and user-generated accessible
		// names. Never put request text, selectors, values, or keys in a label.
		if req.Kind != "fill" && req.Kind != "type" && req.Kind != "select" {
			gesture.Label = string([]rune(target.tag)[:min(len([]rune(target.tag)), 60)])
		}
		if req.Kind == "navigate" {
			u, parseErr := url.Parse(req.URL)
			if parseErr != nil {
				return parseErr
			}
			gesture.Label = string([]rune(u.Hostname())[:min(len([]rune(u.Hostname())), 60)])
		}
		emit("target")
		targetSent = true
		b.ownerMu.RLock()
		err = b.checkOwnerLocked("agent", req.Kind != "navigate" && req.Kind != "wait")
		b.ownerMu.RUnlock()
		if err != nil {
			return err
		}
		emit("dispatched")
		if err = b.dispatchAction(op, req, target); err != nil {
			return err
		}
		return b.refreshPageAction().Do(op)
	})
	err := b.runControlled(ctx, "agent", req.Kind != "navigate" && req.Kind != "wait", action)
	if !targetSent {
		emit("target")
	}
	if err != nil {
		emit("failed")
	} else {
		emit("completed")
	}
	return b.actionResult(err == nil), err
}

func (b *Browser) actionResult(ok bool) v1.BrowserActionResult {
	u, title, owner, epoch, needed, viewport := b.CachedState()
	return v1.BrowserActionResult{OK: ok, URL: u, Title: title, ControlOwner: owner, ControlEpoch: epoch, ObservationNeeded: needed, Viewport: viewport}
}

func validateBrowserAction(req v1.BrowserAction) error {
	if err := validateBrowserActionLimits(req); err != nil {
		return err
	}
	if _, err := browserModifiers(req.Modifiers); err != nil {
		return err
	}
	switch req.Kind {
	case "navigate":
		return validateBrowserURL(req.URL)
	case "click":
		if err := validateBrowserClick(req); err != nil {
			return err
		}
		return requireBrowserActionTarget(req)
	case "hover", "fill", "select":
		return requireBrowserActionTarget(req)
	case "scroll":
		return validateBrowserScroll(req)
	case "wait":
		return validateBrowserWait(req)
	case "press":
		if req.Key == "" {
			return errors.New("browser press requires a key")
		}
	case "back", "forward", "reload", "type":
	default:
		return errors.New("unsupported browser action")
	}
	return nil
}

func validateBrowserActionLimits(req v1.BrowserAction) error {
	if len(req.Selector) > 1024 || len(req.Ref) > 32 || len(req.Value) > 64<<10 || len(req.Text) > 64<<10 || len(req.WaitText) > 8000 {
		return errors.New("browser action exceeds input limits")
	}
	if (req.X == nil) != (req.Y == nil) {
		return errors.New("browser action requires both x and y")
	}
	if req.X != nil {
		if err := validateBrowserMouseCoordinates(*req.X, *req.Y, req.DeltaX, req.DeltaY); err != nil {
			return err
		}
	}
	return nil
}

func requireBrowserActionTarget(req v1.BrowserAction) error {
	if req.Ref == "" && strings.TrimSpace(req.Selector) == "" && req.X == nil {
		return errors.New("browser action requires a target")
	}
	return nil
}

func validateBrowserClick(req v1.BrowserAction) error {
	if req.ClickCount < 0 || req.ClickCount > 2 {
		return errors.New("browser clickCount must be 1 or 2")
	}
	switch req.Button {
	case "", "left", "right", "middle":
		return nil
	default:
		return errors.New("invalid browser click button")
	}
}

func validateBrowserScroll(req v1.BrowserAction) error {
	if invalidBrowserNumber(req.DeltaX, -10000, 10000) || invalidBrowserNumber(req.DeltaY, -10000, 10000) {
		return errors.New("invalid browser scroll delta")
	}
	switch req.Direction {
	case "", "up", "down", "left", "right":
		return nil
	default:
		return errors.New("invalid browser scroll direction")
	}
}

func validateBrowserWait(req v1.BrowserAction) error {
	if req.WaitMs < 0 || req.WaitMs > 10000 || (req.WaitMs == 0 && req.Selector == "" && req.WaitText == "") {
		return errors.New("browser wait requires 1..10000 ms, selector, or waitText")
	}
	return nil
}

func (b *Browser) resolveActionTarget(ctx context.Context, req v1.BrowserAction) (browserActionTarget, error) {
	var target browserActionTarget
	if req.Kind == "wait" || req.Kind == "navigate" || req.Kind == "back" || req.Kind == "forward" || req.Kind == "reload" {
		return target, nil
	}
	var err error
	target, err = b.actionTargetExpression(req)
	if err != nil {
		return target, err
	}
	if target.expression == "" {
		return target, nil
	}
	return measureBrowserActionTarget(ctx, target)
}

func (b *Browser) actionTargetExpression(req v1.BrowserAction) (browserActionTarget, error) {
	var target browserActionTarget
	switch {
	case req.Ref != "":
		b.ownerMu.RLock()
		ref, ok := b.refs[req.Ref]
		b.ownerMu.RUnlock()
		if !ok {
			return target, fmt.Errorf("%w: unknown or stale browser ref", ErrObservationRequired)
		}
		target.expression = `(window.__gamSnapshot?.id === ` + browserJS(ref.observationID) + ` ? window.__gamSnapshot.nodes.get(` + browserJS(req.Ref) + `) : null)`
	case req.Selector != "":
		target.expression = `document.querySelector(` + browserJS(req.Selector) + `)`
	case req.X != nil:
		target.point = &v1.BrowserPoint{X: *req.X, Y: *req.Y}
		target.expression = `document.elementFromPoint(` + browserJS(*req.X) + `,` + browserJS(*req.Y) + `)`
		if req.Kind == "click" || req.Kind == "hover" || req.Kind == "scroll" {
			target.expression = ""
			return target, nil
		}
	case req.Kind == "type" || req.Kind == "press":
		target.expression = `document.activeElement`
	case req.Kind == "scroll":
		_, _, _, viewport := b.ControlState()
		target.point = &v1.BrowserPoint{X: float64(viewport.Width) / 2, Y: float64(viewport.Height) / 2}
		return target, nil
	}
	return target, nil
}

func measureBrowserActionTarget(ctx context.Context, target browserActionTarget) (browserActionTarget, error) {
	var rect struct {
		Found bool           `json:"found"`
		Tag   string         `json:"tag"`
		BBox  v1.BrowserRect `json:"bbox"`
	}
	script := `(() => { const el = ` + target.expression + `; if (!el || !el.isConnected) return {found:false}; el.scrollIntoView({block:'nearest',inline:'nearest'}); const r = el.getBoundingClientRect(); return {found:r.width>0 && r.height>0,tag:el.localName,bbox:{x:r.x,y:r.y,width:r.width,height:r.height}}; })()`
	if err := chromedp.Evaluate(script, &rect).Do(ctx); err != nil {
		return target, err
	}
	if !rect.Found {
		return target, errors.New("browser target is missing or not visible")
	}
	target.bbox, target.tag = &rect.BBox, rect.Tag
	if target.point == nil {
		target.point = &v1.BrowserPoint{X: rect.BBox.X + rect.BBox.Width/2, Y: rect.BBox.Y + rect.BBox.Height/2}
	}
	return target, nil
}

func (b *Browser) dispatchAction(ctx context.Context, req v1.BrowserAction, target browserActionTarget) error {
	value := req.Value
	if req.Text != "" {
		value = req.Text
	}
	switch req.Kind {
	case "navigate":
		return chromedp.Navigate(req.URL).Do(ctx)
	case "back", "forward", "reload":
		action, err := browserHistoryAction(req.Kind)
		if err != nil {
			return err
		}
		return action.Do(ctx)
	case "click", "hover", "scroll":
		return dispatchBrowserPointer(ctx, req, target)
	case "fill", "type":
		return dispatchBrowserText(ctx, req, target, value)
	case "press":
		if req.Ref != "" || req.Selector != "" || req.X != nil {
			if err := chromedp.Evaluate(`(`+target.expression+`).focus()`, nil).Do(ctx); err != nil {
				return err
			}
		}
		return browserPress(ctx, req.Key, req.Modifiers)
	case "select":
		script := `(() => { const el=` + target.expression + `; if (!el || el.localName !== 'select' || el.disabled) throw Error('browser target is not a select'); const option=Array.from(el.options).find(o=>o.value===` + browserJS(value) + ` || o.label===` + browserJS(value) + `); if (!option) throw Error('browser option not found'); el.value=option.value; el.dispatchEvent(new Event('input',{bubbles:true})); el.dispatchEvent(new Event('change',{bubbles:true})); return true; })()`
		return chromedp.Evaluate(script, nil).Do(ctx)
	case "wait":
		return waitBrowserAction(ctx, req)
	}
	return errors.New("unsupported browser action")
}

func dispatchBrowserPointer(ctx context.Context, req v1.BrowserAction, target browserActionTarget) error {
	action := "click"
	if req.Kind == "hover" {
		action = "move"
	}
	if req.Kind == "scroll" {
		action = "wheel"
	}
	dx, dy := req.DeltaX, req.DeltaY
	if action == "wheel" && dx == 0 && dy == 0 {
		switch req.Direction {
		case "up":
			dy = -500
		case "left":
			dx = -500
		case "right":
			dx = 500
		default:
			dy = 500
		}
	}
	actions, err := browserMouseActions(action, target.point.X, target.point.Y, req.Button, dx, dy, max(1, req.ClickCount), req.Modifiers)
	if err != nil {
		return err
	}
	return chromedp.Tasks(actions).Do(ctx)
}

func dispatchBrowserText(ctx context.Context, req v1.BrowserAction, target browserActionTarget, value string) error {
	shouldClear := req.Kind == "fill"
	if req.Clear != nil {
		shouldClear = *req.Clear
	}
	prepare := `(() => { const el = ` + target.expression + `; if (!el || el.disabled || el.readOnly) throw Error('browser target is not editable'); el.focus(); if (el.isContentEditable) { const r=document.createRange(); r.selectNodeContents(el); if (!` + browserJS(shouldClear) + `) r.collapse(false); const s=getSelection(); s.removeAllRanges(); s.addRange(r); } else { if (typeof el.select !== 'function') throw Error('browser target is not editable'); if (` + browserJS(shouldClear) + `) el.select(); else if (el.setSelectionRange) el.setSelectionRange(el.value.length,el.value.length); } return true; })()`
	if err := chromedp.Evaluate(prepare, nil).Do(ctx); err != nil {
		return err
	}
	if value == "" && shouldClear {
		if err := browserPress(ctx, "Backspace", nil); err != nil {
			return err
		}
	} else if err := input.InsertText(value).Do(ctx); err != nil {
		return err
	}
	if req.Submit {
		return browserPress(ctx, "Enter", req.Modifiers)
	}
	return nil
}

func browserPress(ctx context.Context, key string, modifiers []string) error {
	actions, err := browserKeyActions("press", key, "", "", modifiers)
	if err != nil {
		return err
	}
	return chromedp.Tasks(actions).Do(ctx)
}

func waitBrowserAction(ctx context.Context, req v1.BrowserAction) error {
	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if req.WaitMs > 0 {
		timer := time.NewTimer(time.Duration(req.WaitMs) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-timer.C:
		}
	}
	if req.Selector == "" && req.WaitText == "" {
		return nil
	}
	condition := `true`
	if req.Selector != "" {
		condition += ` && !!document.querySelector(` + browserJS(req.Selector) + `)`
	}
	if req.WaitText != "" {
		condition += ` && (document.body?.innerText || '').includes(` + browserJS(req.WaitText) + `)`
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var ready bool
		if err := chromedp.Evaluate(condition, &ready).Do(waitCtx); err != nil {
			return err
		}
		if ready {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-ticker.C:
		}
	}
}
