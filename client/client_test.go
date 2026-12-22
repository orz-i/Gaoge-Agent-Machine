package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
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
		{name: "management status", data: `{"operation_revision":2,"version":1,"instance_id":"instance","pid":1,"process_running":true,"local_api":{"listening":false},"tunnel_state":"stopped","started_at":"2026-12-10T10:11:12Z","updated_at":"2026-12-10T10:11:12Z"}`, call: func(c *Client) error { _, err := c.ManagementStatus(context.Background()); return err }},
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

func TestOperationLargeReceiptResults(t *testing.T) {
	t.Parallel()
	code := 7
	want := v1.OperationReceipt{ID: "batch", State: v1.OperationFailed, ExitCode: &code}
	for i := range 16 {
		want.Results = append(want.Results, v1.CommandResult{
			Index: i, State: v1.OperationFailed, ExitCode: &code,
			Stdout: strings.Repeat("\x00", 16<<10), Stderr: strings.Repeat("\x00", 16<<10),
			StdoutTruncated: true, StderrTruncated: true,
		})
	}
	for _, mode := range []string{"query", "error receipt", "receipt event"} {
		t.Run(mode, func(t *testing.T) {
			var payload any = want
			status, contentType := http.StatusOK, "application/json"
			switch mode {
			case "error receipt":
				status = http.StatusUnprocessableEntity
				payload = v1.Error{Code: "operation_failed", Message: "failure", Receipt: &want}
			case "receipt event":
				contentType = "text/event-stream"
				payload = v1.OutputEvent{Stream: "receipt", Receipt: &want}
			}
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if len(data) <= 1<<20 {
				t.Fatal("fixture does not exercise a receipt larger than 1 MiB")
			}
			if mode == "receipt event" {
				data = append(append([]byte("event: receipt\ndata: "), data...), '\n', '\n')
			}
			body := &responseBody{Reader: bytes.NewReader(data)}
			c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {contentType}}, Body: body}, nil
			})}}
			var got v1.OperationReceipt
			if mode == "receipt event" {
				stream, err := c.Events(context.Background(), "local", want.ID, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				event, readErr := stream.Next()
				if err := stream.Close(); err != nil {
					t.Fatal(err)
				}
				if readErr != nil || event.Receipt == nil || event.Stream != "receipt" {
					t.Fatalf("large receipt event: %v", readErr)
				}
				got = *event.Receipt
			} else {
				got, err = c.QueryOperation(context.Background(), "local", want.ID)
				var apiErr *APIError
				if mode == "error receipt" {
					if !errors.As(err, &apiErr) || apiErr.Detail.Code != "operation_failed" || !reflect.DeepEqual(apiErr.Detail.Receipt, &want) {
						t.Fatalf("large error receipt lost: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(got, want) || !body.closed {
				t.Fatalf("large receipt lost fields or body remained open: %d results, closed=%t", len(got.Results), body.closed)
			}
		})
	}
}

func TestManagementStatusUsesAuthenticatedFormalEndpoint(t *testing.T) {
	status := v1.ConnectStatus{
		OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: "instance-1", PID: 42, ProcessRunning: true,
		LocalAPI:    v1.LocalAPIStatus{Listening: true, Address: "127.0.0.1:43123"},
		TunnelState: v1.TunnelConnected,
	}
	body, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{base: "http://127.0.0.1", token: "secret", http: &http.Client{Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/management/status" {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Fatalf("authorization = %q", got)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}}

	got, err := c.ManagementStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != status {
		t.Fatalf("status = %+v, want %+v", got, status)
	}
}

func TestManagementStatusReturnsAPIError(t *testing.T) {
	c := &Client{base: "http://127.0.0.1", token: "secret", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(`{"code":"not_found","message":"status unavailable"}`))}, nil
	})}}
	_, err := c.ManagementStatus(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound || apiErr.Detail.Code != "not_found" {
		t.Fatalf("error = %v, want APIError 404", err)
	}
}

func TestManagementStatusRejectsInvalidFormalResponse(t *testing.T) {
	for _, body := range []string{
		`{"operation_revision":2,"version":1,"instance_id":"instance","pid":1,"process_running":true,"local_api":{"listening":true,"address":"127.0.0.1:1234"},"tunnel_state":"connected","started_at":"2026-12-10T10:11:12Z"}`,
		`{"operation_revision":2,"version":1,"instance_id":"instance","pid":1,"process_running":true,"local_api":{"listening":false,"address":null},"tunnel_state":"stopped","started_at":"2026-12-10T10:11:12Z","updated_at":"2026-12-10T10:11:12Z"}`,
		`{"operation_revision":2,"version":1,"instance_id":"instance","pid":1,"process_running":"true","local_api":{"listening":false},"tunnel_state":"stopped","started_at":"2026-12-10T10:11:12Z","updated_at":"2026-12-10T10:11:12Z"}`,
	} {
		c := &Client{base: "http://127.0.0.1", token: "secret", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
		if _, err := c.ManagementStatus(context.Background()); err == nil {
			t.Fatalf("invalid management response was accepted: %s", body)
		}
	}
}

func TestManagementStatusToleratesAdditiveFieldsButRequiresKnownFields(t *testing.T) {
	const body = `{"operation_revision":2,"version":1,"instance_id":"instance","pid":1,"process_running":false,"local_api":{"listening":false,"future_listener":{"state":"idle"}},"tunnel_state":"stopped","started_at":"2026-12-10T10:11:12Z","updated_at":"2026-12-10T10:11:12Z","future_status":[1,{"ok":true}]}`
	c := &Client{base: "http://127.0.0.1", token: "secret", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}}
	status, err := c.ManagementStatus(context.Background())
	if err != nil || status.Version != 1 || status.InstanceID != "instance" || status.PID != 1 || status.ProcessRunning || status.LocalAPI.Listening || status.TunnelState != v1.TunnelStopped || status.StartedAt.IsZero() || status.UpdatedAt.IsZero() {
		t.Fatalf("additive response = %+v, %v", status, err)
	}
	for _, field := range []string{"operation_revision", "version", "instance_id", "pid", "process_running", "local_api", "tunnel_state", "started_at", "updated_at"} {
		t.Run(field, func(t *testing.T) {
			var wire map[string]json.RawMessage
			if err := json.Unmarshal([]byte(body), &wire); err != nil {
				t.Fatal(err)
			}
			delete(wire, field)
			data, err := json.Marshal(wire)
			if err != nil {
				t.Fatal(err)
			}
			c.http.Transport = roundTripperFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})
			if _, err := c.ManagementStatus(context.Background()); err == nil {
				t.Fatal("additive fields masked a missing required field")
			}
		})
	}
}
