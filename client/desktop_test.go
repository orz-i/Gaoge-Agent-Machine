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
		body               map[string]any
		response           any
		call               func(*Client) (any, error)
		want               any
	}{
		{"list", "GET", "/v1/machines/local/desktops", nil, map[string]any{"desktops": []v1.DesktopSession{session}}, func(c *Client) (any, error) { return c.ListDesktops(ctx, "local") }, []v1.DesktopSession{session}},
		{"open", "POST", "/v1/machines/local/desktops", map[string]any{}, session, func(c *Client) (any, error) { return c.OpenDesktop(ctx, "local", v1.DesktopCreate{}) }, session},
		{"snapshot", "GET", "/v1/machines/local/desktops/session/snapshot", nil, snapshot, func(c *Client) (any, error) { return c.DesktopSnapshot(ctx, "local", "session") }, snapshot},
		{"control", "POST", "/v1/machines/local/desktops/session/control", map[string]any{"owner": "manual"}, control, func(c *Client) (any, error) { return c.DesktopControl(ctx, "local", "session", "manual") }, control},
		{"legacy transfer", "POST", "/v1/machines/local/desktops/session/control", map[string]any{"mode": "manual"}, control, func(c *Client) (any, error) { return c.TransferDesktopControl(ctx, "local", "session", "manual") }, v1.DesktopControl{Mode: "manual", Token: "lease"}},
		{"action", "POST", "/v1/machines/local/desktops/session/actions", map[string]any{"kind": "click"}, result, func(c *Client) (any, error) {
			return c.DesktopActionResult(ctx, "local", "session", v1.DesktopAction{Kind: "click"})
		}, result},
		{"legacy action accepts host result", "POST", "/v1/machines/local/desktops/session/actions", map[string]any{"kind": "click"}, result, func(c *Client) (any, error) {
			return nil, c.DesktopAction(ctx, "local", "session", v1.DesktopAction{Kind: "click"})
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != tc.method || req.URL.Path != tc.path {
					t.Fatalf("request: %s %s", req.Method, req.URL.Path)
				}
				var body map[string]any
				if req.Body != nil {
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
				}
				if !reflect.DeepEqual(body, tc.body) {
					t.Fatalf("request body = %v, want %v", body, tc.body)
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

func TestDesktopScreenshotWithOptionsWireContract(t *testing.T) {
	opts := DesktopScreenshotOptions{
		DisplayID: "display-2",
		MaxWidth:  1920,
		MaxHeight: 1080,
		Region:    &v1.DesktopRect{X: 100, Y: 200, Width: 300, Height: 400},
	}
	c := &Client{base: "http://127.0.0.1", http: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != "GET" || req.URL.Path != "/v1/machines/local/desktops/session/screenshot" {
			t.Fatalf("request %s %s", req.Method, req.URL)
		}
		q := req.URL.Query()
		if q.Get("displayId") != "display-2" || q.Get("maxWidth") != "1920" || q.Get("maxHeight") != "1080" || q.Get("region") != "100,200,300,400" {
			t.Fatalf("query %v", q)
		}
		return &http.Response{
			StatusCode: 200,
			Header: http.Header{
				"Content-Type":             {"image/png"},
				"X-Desktop-Width":          {"960"},
				"X-Desktop-Height":         {"540"},
				"X-Desktop-Display-Id":     {"display-2"},
				"X-Desktop-Display-Width":  {"3840"},
				"X-Desktop-Display-Height": {"2160"},
				"X-Desktop-Scale-Factor":   {"1.5"},
				"X-Desktop-Region":         {"100,200,300,400"},
			},
			Body: io.NopCloser(strings.NewReader("png-bytes")),
		}, nil
	})}}
	res, err := c.DesktopScreenshotWithOptions(context.Background(), "local", "session", opts)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.PNG) != "png-bytes" || res.Width != 960 || res.Height != 540 || res.DisplayID != "display-2" ||
		res.DisplayWidth != 3840 || res.DisplayHeight != 2160 || res.ScaleFactor != 1.5 ||
		!reflect.DeepEqual(res.Region, opts.Region) {
		t.Fatalf("unexpected screenshot result: %+v", res)
	}

	// Empty options keeps legacy URL with no query string.
	cEmpty := &Client{base: "http://127.0.0.1", http: &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.RawQuery != "" {
			t.Fatalf("unexpected query on empty options: %s", req.URL.RawQuery)
		}
		return &http.Response{
			StatusCode: 200,
			Header:     http.Header{"Content-Type": {"image/png"}, "X-Desktop-Width": {"1280"}, "X-Desktop-Height": {"720"}, "X-Desktop-Display-Id": {"display-1"}},
			Body:       io.NopCloser(strings.NewReader("png")),
		}, nil
	})}}
	emptyRes, err := cEmpty.DesktopScreenshotWithOptions(context.Background(), "local", "session", DesktopScreenshotOptions{})
	if err != nil || emptyRes.Width != 1280 || emptyRes.Height != 720 || emptyRes.Region != nil {
		t.Fatalf("empty options result: %+v %v", emptyRes, err)
	}
}
