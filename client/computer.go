package client

import (
	"context"
	"errors"
	"io"
	"mime"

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

func (c *Client) screenshot(ctx context.Context, path string) (data []byte, err error) {
	resp, err := c.request(ctx, "GET", path, "", nil)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || typ != "image/png" {
		return nil, errors.New("expected PNG screenshot")
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxScreenshot+1))
	if err == nil && len(data) > maxScreenshot {
		err = errors.New("screenshot exceeds limit")
	}
	return data, err
}
