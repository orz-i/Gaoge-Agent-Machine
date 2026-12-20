package client

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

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
	data, err = io.ReadAll(io.LimitReader(resp.Body, v1.MaxScreenshotBytes+1))
	if err == nil && len(data) > v1.MaxScreenshotBytes {
		err = errors.New("screenshot exceeds limit")
	}
	return data, resp.Header, err
}
