package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const maxScreenshot = 16 << 20

func browserPath(mid, id string) string { return mp(mid) + "/browsers/" + segment(id) }
func desktopPath(mid, id string) string { return mp(mid) + "/desktops/" + segment(id) }

func (c *Client) OpenBrowser(ctx context.Context, mid string) (v1.ComputerSession, error) {
	var r v1.ComputerSession
	err := c.json(ctx, "POST", mp(mid)+"/browsers", nil, &r)
	return r, err
}

func (c *Client) ListBrowsers(ctx context.Context, mid string) ([]v1.BrowserSession, error) {
	var r struct {
		Browsers []v1.BrowserSession `json:"browsers"`
	}
	err := c.json(ctx, "GET", mp(mid)+"/browsers", nil, &r)
	return r.Browsers, err
}

func (c *Client) OpenBrowserWithOptions(ctx context.Context, mid string, req v1.BrowserOpenRequest) (v1.BrowserSession, error) {
	var r v1.BrowserSession
	err := c.json(ctx, "POST", mp(mid)+"/browsers", req, &r)
	return r, err
}

func (c *Client) BrowserControl(ctx context.Context, mid, id, owner string) (v1.BrowserControlResult, error) {
	var r v1.BrowserControlResult
	err := c.json(ctx, "POST", browserPath(mid, id)+"/control", struct {
		Owner string `json:"owner"`
	}{owner}, &r)
	return r, err
}

func (c *Client) BrowserSnapshot(ctx context.Context, mid, id string) (v1.BrowserSnapshot, error) {
	var r v1.BrowserSnapshot
	err := c.json(ctx, "GET", browserPath(mid, id)+"/snapshot", nil, &r)
	return r, err
}

func (c *Client) BrowserActionResult(ctx context.Context, mid, id string, action v1.BrowserAction) (v1.BrowserActionResult, error) {
	var r v1.BrowserActionResult
	err := c.json(ctx, "POST", browserPath(mid, id)+"/actions", action, &r)
	return r, err
}

func (c *Client) CloseBrowser(ctx context.Context, mid, id string) error {
	return c.json(ctx, "DELETE", browserPath(mid, id), nil, nil)
}

func (c *Client) BrowserPage(ctx context.Context, mid, id string) (v1.BrowserPage, error) {
	var r v1.BrowserPage
	err := c.json(ctx, "GET", browserPath(mid, id)+"/page", nil, &r)
	return r, err
}

func (c *Client) BrowserAction(ctx context.Context, mid, id string, action v1.BrowserAction) error {
	return c.json(ctx, "POST", browserPath(mid, id)+"/actions", action, nil)
}

func (c *Client) BrowserScreenshot(ctx context.Context, mid, id string) ([]byte, error) {
	return c.screenshot(ctx, browserPath(mid, id)+"/screenshot")
}

func (c *Client) OpenDesktop(ctx context.Context, mid string, req v1.DesktopCreate) (v1.DesktopSession, error) {
	var r v1.DesktopSession
	err := c.json(ctx, "POST", mp(mid)+"/desktops", req, &r)
	return r, err
}

func (c *Client) CloseDesktop(ctx context.Context, mid, id string) error {
	return c.json(ctx, "DELETE", desktopPath(mid, id), nil, nil)
}

func (c *Client) ListDesktops(ctx context.Context, mid string) ([]v1.DesktopSession, error) {
	var result struct {
		Desktops []v1.DesktopSession `json:"desktops"`
	}
	err := c.json(ctx, "GET", mp(mid)+"/desktops", nil, &result)
	return result.Desktops, err
}

func (c *Client) DesktopSnapshot(ctx context.Context, mid, id string) (v1.DesktopSnapshot, error) {
	var result v1.DesktopSnapshot
	err := c.json(ctx, "GET", desktopPath(mid, id)+"/snapshot", nil, &result)
	return result, err
}

type DesktopSnapshotQuery struct {
	IncludeTree                                     bool
	WindowID, WindowTitle, Role, Name, AutomationID string
	MaxDepth, MaxElements                           int
}

func (c *Client) DesktopSnapshotWithQuery(ctx context.Context, mid, id string, query DesktopSnapshotQuery) (v1.DesktopSnapshot, error) {
	values := url.Values{}
	if query.IncludeTree {
		values.Set("includeTree", "true")
	}
	for key, value := range map[string]string{"windowId": query.WindowID, "windowTitle": query.WindowTitle, "role": query.Role, "name": query.Name, "automationId": query.AutomationID} {
		if value != "" {
			values.Set(key, value)
		}
	}
	if query.MaxDepth != 0 {
		values.Set("maxDepth", strconv.Itoa(query.MaxDepth))
	}
	if query.MaxElements != 0 {
		values.Set("maxElements", strconv.Itoa(query.MaxElements))
	}
	path := desktopPath(mid, id) + "/snapshot"
	if len(values) != 0 {
		path += "?" + values.Encode()
	}
	var result v1.DesktopSnapshot
	err := c.json(ctx, "GET", path, nil, &result)
	return result, err
}

// DesktopControl uses the mode spelling supported by host and legacy servers.
func (c *Client) DesktopControl(ctx context.Context, mid, id, owner string) (v1.DesktopControlResult, error) {
	var result v1.DesktopControlResult
	err := c.json(ctx, "POST", desktopPath(mid, id)+"/control", struct {
		Mode string `json:"mode"`
	}{owner}, &result)
	return result, err
}

func (c *Client) DesktopActionResult(ctx context.Context, mid, id string, action v1.DesktopAction) (v1.DesktopActionResult, error) {
	var result v1.DesktopActionResult
	err := c.json(ctx, "POST", desktopPath(mid, id)+"/actions", action, &result)
	return result, err
}

type DesktopScreenshotOptions struct {
	DisplayID string
	MaxWidth  int
	MaxHeight int
	Region    *v1.DesktopRect
}

type DesktopScreenshotResult struct {
	PNG           []byte
	Width         int
	Height        int
	DisplayID     string
	DisplayWidth  int
	DisplayHeight int
	ScaleFactor   float64
	Region        *v1.DesktopRect
}

func (c *Client) DesktopScreenshotWithOptions(ctx context.Context, mid, id string, opts DesktopScreenshotOptions) (DesktopScreenshotResult, error) {
	values := url.Values{}
	if opts.DisplayID != "" {
		values.Set("displayId", opts.DisplayID)
	}
	if opts.MaxWidth != 0 {
		values.Set("maxWidth", strconv.Itoa(opts.MaxWidth))
	}
	if opts.MaxHeight != 0 {
		values.Set("maxHeight", strconv.Itoa(opts.MaxHeight))
	}
	if opts.Region != nil {
		values.Set("region", fmt.Sprintf("%d,%d,%d,%d", opts.Region.X, opts.Region.Y, opts.Region.Width, opts.Region.Height))
	}
	path := desktopPath(mid, id) + "/screenshot"
	if len(values) != 0 {
		path += "?" + values.Encode()
	}
	data, header, err := c.screenshotWithHeader(ctx, path)
	if err != nil {
		return DesktopScreenshotResult{}, err
	}
	result := DesktopScreenshotResult{
		PNG:           data,
		Width:         parseOptionalIntHeader(header, "X-Desktop-Width"),
		Height:        parseOptionalIntHeader(header, "X-Desktop-Height"),
		DisplayID:     header.Get("X-Desktop-Display-Id"),
		DisplayWidth:  parseOptionalIntHeader(header, "X-Desktop-Display-Width"),
		DisplayHeight: parseOptionalIntHeader(header, "X-Desktop-Display-Height"),
		ScaleFactor:   parseOptionalFloatHeader(header, "X-Desktop-Scale-Factor"),
		Region:        parseClientDesktopRegion(header.Get("X-Desktop-Region")),
	}
	return result, nil
}

func parseOptionalIntHeader(header http.Header, key string) int {
	raw := header.Get(key)
	if raw == "" {
		return 0
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return value
}

func parseOptionalFloatHeader(header http.Header, key string) float64 {
	raw := header.Get(key)
	if raw == "" {
		return 0
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0
	}
	return value
}

func parseClientDesktopRegion(raw string) *v1.DesktopRect {
	parts := strings.Split(raw, ",")
	if len(parts) != 4 {
		return nil
	}
	var vals [4]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil
		}
		vals[i] = n
	}
	return &v1.DesktopRect{X: vals[0], Y: vals[1], Width: vals[2], Height: vals[3]}
}

func (c *Client) DesktopScreenshotDisplay(ctx context.Context, mid, id, displayID string) ([]byte, error) {
	return c.screenshot(ctx, desktopPath(mid, id)+"/screenshot?displayId="+url.QueryEscape(displayID))
}

func (c *Client) DesktopScreenshot(ctx context.Context, mid, id string) ([]byte, error) {
	return c.screenshot(ctx, desktopPath(mid, id)+"/screenshot")
}

func (c *Client) TransferDesktopControl(ctx context.Context, mid, id, mode string) (v1.DesktopControl, error) {
	var r v1.DesktopControl
	err := c.json(ctx, "POST", desktopPath(mid, id)+"/control", struct {
		Mode string `json:"mode"`
	}{mode}, &r)
	return r, err
}

func (c *Client) DesktopAction(ctx context.Context, mid, id string, action v1.DesktopAction) error {
	return c.json(ctx, "POST", desktopPath(mid, id)+"/actions", action, nil)
}

func (c *Client) screenshot(ctx context.Context, path string) ([]byte, error) {
	data, _, err := c.screenshotWithHeader(ctx, path)
	return data, err
}

func (c *Client) screenshotWithHeader(ctx context.Context, path string) (data []byte, header http.Header, err error) {
	resp, err := c.request(ctx, "GET", path, "", nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || typ != "image/png" {
		return nil, nil, errors.New("expected PNG screenshot")
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxScreenshot+1))
	if err == nil && len(data) > maxScreenshot {
		err = errors.New("screenshot exceeds limit")
	}
	return data, resp.Header, err
}
