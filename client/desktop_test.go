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

func TestDesktopSDKWireContracts(t *testing.T) {
	ctx := context.Background()
	session := v1.DesktopSession{ComputerSession: v1.ComputerSession{ID: "session", MachineID: "local", Kind: "desktop"}, Control: v1.DesktopControl{Mode: "agent", Token: "lease"}, ControlOwner: "agent", ControlEpoch: 1, DisplayID: "display-1", Width: 1280, Height: 720}
	control := v1.DesktopControlResult{ID: "session", Mode: "manual", ControlOwner: "manual", ControlEpoch: 2, ObservationNeeded: true, Token: "lease"}
	snapshot := v1.DesktopSnapshot{ObservationID: "observation-1", ControlOwner: "agent", ControlEpoch: 3, DisplayID: "display-1", Width: 1280, Height: 720, Displays: []v1.DesktopDisplay{}, Windows: []v1.DesktopWindow{}}
	result := v1.DesktopActionResult{OK: true, ControlOwner: "agent", ControlEpoch: 3, DisplayID: "display-1", Width: 1280, Height: 720}
	for _, tc := range []struct {
		name, method, path string
		response           any
		call               func(*Client) (any, error)
		want               any
	}{
		{"list", "GET", "/v1/machines/local/desktops", map[string]any{"desktops": []v1.DesktopSession{session}}, func(c *Client) (any, error) { return c.ListDesktops(ctx, "local") }, []v1.DesktopSession{session}},
		{"open", "POST", "/v1/machines/local/desktops", session, func(c *Client) (any, error) { return c.OpenDesktop(ctx, "local", v1.DesktopCreate{}) }, session},
		{"snapshot", "GET", "/v1/machines/local/desktops/session/snapshot", snapshot, func(c *Client) (any, error) { return c.DesktopSnapshot(ctx, "local", "session") }, snapshot},
		{"control", "POST", "/v1/machines/local/desktops/session/control", control, func(c *Client) (any, error) { return c.DesktopControl(ctx, "local", "session", "manual") }, control},
		{"legacy transfer", "POST", "/v1/machines/local/desktops/session/control", control, func(c *Client) (any, error) { return c.TransferDesktopControl(ctx, "local", "session", "manual") }, v1.DesktopControl{Mode: "manual", Token: "lease"}},
		{"action", "POST", "/v1/machines/local/desktops/session/actions", result, func(c *Client) (any, error) {
			return c.DesktopActionResult(ctx, "local", "session", v1.DesktopAction{Kind: "click"})
		}, result},
		{"legacy action accepts host result", "POST", "/v1/machines/local/desktops/session/actions", result, func(c *Client) (any, error) {
			return nil, c.DesktopAction(ctx, "local", "session", v1.DesktopAction{Kind: "click"})
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != tc.method || req.URL.Path != tc.path {
					t.Fatalf("request: %s %s", req.Method, req.URL.Path)
				}
				if req.Body != nil {
					var body map[string]any
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if strings.HasSuffix(tc.path, "/control") && body["mode"] != "manual" {
						t.Fatalf("mode: %v", body)
					}
					if strings.HasSuffix(tc.path, "/actions") {
						if _, exists := body["control_token"]; exists {
							t.Fatalf("unnecessary legacy token: %v", body)
						}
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
				t.Fatalf("got %+v %v, want %+v", got, err, tc.want)
			}
		})
	}
}

func TestDesktopSnapshotQueryWireContract(t *testing.T) {
	for _, query := range []DesktopSnapshotQuery{{}, {IncludeTree: true, WindowID: "opaque:window", WindowTitle: "Window & 中文", Role: "button", Name: "Open 中文", AutomationID: "open/id", MaxDepth: 12, MaxElements: 300}} {
		c := &Client{base: "http://127.0.0.1", http: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method != "GET" || req.URL.Path != "/v1/machines/local/desktops/session/snapshot" {
				t.Fatalf("request %s %s", req.Method, req.URL)
			}
			q := req.URL.Query()
			if query.IncludeTree {
				if q.Get("includeTree") != "true" || q.Get("windowId") != query.WindowID || q.Get("windowTitle") != query.WindowTitle || q.Get("role") != query.Role || q.Get("name") != query.Name || q.Get("automationId") != query.AutomationID || q.Get("maxDepth") != "12" || q.Get("maxElements") != "300" {
					t.Fatalf("query %v", q)
				}
			} else if req.URL.RawQuery != "" {
				t.Fatalf("empty query changed existing snapshot URL: %s", req.URL)
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"accessibility":{"supported":true,"engine":"uia","backgroundDispatch":true},"elements":[{"ref":"e1","role":"button","enabled":true,"depth":1,"bounds":{"x":10,"y":20,"width":30,"height":40}}],"elementsWindowId":"opaque:window"}`))}, nil
		})}}
		snapshot, err := c.DesktopSnapshotWithQuery(context.Background(), "local", "session", query)
		if err != nil || snapshot.Accessibility == nil || snapshot.Accessibility.Engine != "uia" || len(snapshot.Elements) != 1 || snapshot.Elements[0].Role != "button" {
			t.Fatalf("snapshot %+v error %v", snapshot, err)
		}
	}
}
