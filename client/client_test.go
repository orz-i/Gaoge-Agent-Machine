package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type responseBody struct {
	io.Reader
	closeErr error
	closed   bool
}

func (b *responseBody) Close() error {
	b.closed = true
	return b.closeErr
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientReturnsResponseCloseErrors(t *testing.T) {
	failure := errors.New("close failed")
	for _, tc := range []struct {
		name        string
		contentType string
		data        string
		call        func(*Client) error
	}{
		{name: "JSON", data: "[]", call: func(c *Client) error { _, err := c.ListMachines(context.Background()); return err }},
		{name: "empty response", call: func(c *Client) error { return c.StopMachine(context.Background(), "local") }},
		{name: "upload", data: `{"bytes":4}`, call: func(c *Client) error {
			_, err := c.Upload(context.Background(), "local", "file", strings.NewReader("data"))
			return err
		}},
		{name: "download", data: "data", call: func(c *Client) error {
			_, err := c.Download(context.Background(), "local", "file", io.Discard)
			return err
		}},
		{name: "screenshot", contentType: "image/png", data: "PNG", call: func(c *Client) error {
			_, err := c.BrowserScreenshot(context.Background(), "local", "browser")
			return err
		}},
		{name: "non-SSE", contentType: "text/plain", call: func(c *Client) error { _, err := c.Events(context.Background(), "local", "op", 0, 0); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &responseBody{Reader: strings.NewReader(tc.data), closeErr: failure}
			c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {tc.contentType}}, Body: body}, nil
			})}}
			if err := tc.call(c); !body.closed || !errors.Is(err, failure) {
				t.Fatalf("response close failure was lost: closed=%v err=%v", body.closed, err)
			}
		})
	}
}

func TestClientPreservesHTTPErrorWhenBodyCloseFails(t *testing.T) {
	body := &responseBody{Reader: strings.NewReader(`{"code":"denied","message":"outside policy"}`), closeErr: errors.New("close failed")}
	c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Body: body}, nil
	})}}
	_, err := c.ListMachines(context.Background())
	var apiErr *APIError
	if !body.closed || !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Detail.Code != "denied" || apiErr.Detail.Message != "outside policy" {
		t.Fatalf("HTTP error changed during cleanup: closed=%v err=%v", body.closed, err)
	}
}
