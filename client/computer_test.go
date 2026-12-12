package client

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestBrowserSDKWireContracts(t *testing.T) {
	ctx := context.Background()
	viewport := v1.BrowserViewport{Width: 1600, Height: 900}
	session := v1.BrowserSession{ComputerSession: v1.ComputerSession{ID: "session", MachineID: "local", Kind: "browser", ExpiresAt: "2026-12-12T12:00:00Z"}, URL: "https://example.test", Title: "Fixture", ControlOwner: "agent", ControlEpoch: 3, ObservationNeeded: true, Viewport: viewport}
	control := v1.BrowserControlResult{ID: "session", ControlOwner: "manual", ControlEpoch: 4, ObservationNeeded: true}
	snapshot := v1.BrowserSnapshot{URL: session.URL, Title: session.Title, Viewport: viewport, ObservationID: "observation-1", ControlOwner: "agent", ControlEpoch: 3, Elements: []v1.BrowserSnapshotElement{}}
	result := v1.BrowserActionResult{OK: true, URL: session.URL, Title: session.Title, Viewport: viewport, ControlOwner: "agent", ControlEpoch: 3}
	for _, tc := range []struct {
		name, method, path string
		body, response     any
		call               func(*Client) (any, error)
		want               any
	}{
		{"list", "GET", "/v1/machines/local/browsers", nil, map[string]any{"browsers": []v1.BrowserSession{session}}, func(c *Client) (any, error) { return c.ListBrowsers(ctx, "local") }, []v1.BrowserSession{session}},
		{"open options", "POST", "/v1/machines/local/browsers", v1.BrowserOpenRequest{URL: session.URL, Width: 1600, Height: 900}, session, func(c *Client) (any, error) {
			return c.OpenBrowserWithOptions(ctx, "local", v1.BrowserOpenRequest{URL: session.URL, Width: 1600, Height: 900})
		}, session},
		{"legacy open", "POST", "/v1/machines/local/browsers", nil, session, func(c *Client) (any, error) { return c.OpenBrowser(ctx, "local") }, session.ComputerSession},
		{"control", "POST", "/v1/machines/local/browsers/session/control", map[string]string{"owner": "manual"}, control, func(c *Client) (any, error) { return c.BrowserControl(ctx, "local", "session", "manual") }, control},
		{"snapshot", "GET", "/v1/machines/local/browsers/session/snapshot", nil, snapshot, func(c *Client) (any, error) { return c.BrowserSnapshot(ctx, "local", "session") }, snapshot},
		{"action result", "POST", "/v1/machines/local/browsers/session/actions", v1.BrowserAction{Kind: "click", Ref: "e1"}, result, func(c *Client) (any, error) {
			return c.BrowserActionResult(ctx, "local", "session", v1.BrowserAction{Kind: "click", Ref: "e1"})
		}, result},
		{"legacy action accepts 200", "POST", "/v1/machines/local/browsers/session/actions", v1.BrowserAction{Kind: "click", Ref: "e1"}, result, func(c *Client) (any, error) {
			return nil, c.BrowserAction(ctx, "local", "session", v1.BrowserAction{Kind: "click", Ref: "e1"})
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != tc.method || req.URL.Path != tc.path {
					t.Fatalf("request=%s %s", req.Method, req.URL.Path)
				}
				if tc.body != nil {
					var got any
					if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
						t.Fatal(err)
					}
					data, err := json.Marshal(tc.body)
					if err != nil {
						t.Fatal(err)
					}
					var want any
					if err := json.Unmarshal(data, &want); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("body=%v want=%v", got, want)
					}
				} else if req.Body != nil {
					data, err := io.ReadAll(req.Body)
					if err != nil || len(data) != 0 {
						t.Fatalf("unexpected body: %s %v", data, err)
					}
				}
				data, err := json.Marshal(tc.response)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
			})}}
			got, err := tc.call(c)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got=%+v err=%v want=%+v", got, err, tc.want)
			}
		})
	}
}
