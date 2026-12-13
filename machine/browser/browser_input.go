package browser

import (
	"context"
	"errors"
	"math"
	"strings"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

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
