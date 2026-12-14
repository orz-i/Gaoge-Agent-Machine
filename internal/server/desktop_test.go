package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type queryTestDesktop struct {
	*mockDesktopController
	query machine.DesktopElementQuery
}

func (f *queryTestDesktop) SnapshotWithQuery(ctx context.Context, query machine.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	f.query = query
	snapshot, err := f.Snapshot(ctx)
	snapshot.Accessibility = &v1.DesktopAccessibilityInfo{Supported: true, Engine: "ax"}
	snapshot.Elements = []v1.DesktopUIElement{{Ref: "e1", Role: "button", Name: "Open 中文", Enabled: true}}
	snapshot.ElementsWindowID = "opaque:window"
	return snapshot, err
}

func TestDesktopSnapshotQueryHTTP(t *testing.T) {
	s := newLocalTestServer(t)
	f := &queryTestDesktop{mockDesktopController: newMockDesktop()}
	testDesktopSession(t, s, f)
	base := "/v1/machines/local/desktops/desktop-test/snapshot"
	values := url.Values{"includeTree": {"1"}, "windowId": {"opaque:window"}, "windowTitle": {"Window & 中文"}, "role": {"button"}, "name": {"Open 中文"}, "automationId": {"open"}, "maxDepth": {"12"}, "maxElements": {"300"}}
	response := authenticatedPreviewRequest(s, "GET", base+"?"+values.Encode(), nil)
	want := machine.DesktopElementQuery{IncludeTree: true, WindowID: "opaque:window", WindowTitle: "Window & 中文", Role: "button", Name: "Open 中文", AutomationID: "open", MaxDepth: 12, MaxElements: 300}
	if response.Code != 200 || !reflect.DeepEqual(f.query, want) {
		t.Fatalf("query %+v, response %d %s", f.query, response.Code, response.Body)
	}
	var snapshot v1.DesktopSnapshot
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Elements) != 1 || snapshot.Elements[0].Ref != "e1" || snapshot.Accessibility.Engine != "ax" {
		t.Fatalf("snapshot %+v", snapshot)
	}
	for _, query := range []string{"includeTree=maybe", "includeTree=TRUE", "includeTree=", "includeTree=1&includeTree=0", "maxDepth=no", "maxDepth=-1", "maxDepth=13", "maxDepth=", "maxElements=301", "maxElements=-1", "maxElements=1&maxElements=2", "role=button&role=textbox", "name=%zz", "name=" + strings.Repeat("x", 1025), "windowId=" + strings.Repeat("x", 129)} {
		response := authenticatedPreviewRequest(s, "GET", base+"?"+query, nil)
		if response.Code != 400 {
			t.Fatalf("accepted %s: %d %s", query, response.Code, response.Body)
		}
	}
}

func TestDesktopSnapshotQueryBooleanAndLegacy(t *testing.T) {
	for _, value := range []string{"true", "1", "false", "0"} {
		q, err := parseDesktopElementQuery(url.Values{"includeTree": {value}})
		if err != nil || q.IncludeTree != (value == "true" || value == "1") {
			t.Fatalf("%s: %+v %v", value, q, err)
		}
	}
	s := newLocalTestServer(t)
	testDesktopSession(t, s, newMockDesktop())
	base := "/v1/machines/local/desktops/desktop-test/snapshot"
	for _, tc := range []struct {
		query  string
		status int
	}{{"", 200}, {"?includeTree=false", 200}, {"?includeTree=true", 501}, {"?role=button", 501}} {
		response := authenticatedPreviewRequest(s, "GET", base+tc.query, nil)
		if response.Code != tc.status {
			t.Fatalf("legacy query %s: %d %s", tc.query, response.Code, response.Body)
		}
	}
}

func TestDesktopObservationAccessErrors(t *testing.T) {
	s := newLocalTestServer(t)
	host := &queryTestDesktop{mockDesktopController: newMockDesktop()}
	testDesktopSession(t, s, host)
	const base = "/v1/machines/local/desktops/desktop-test"
	for _, tc := range desktopAccessErrors {
		host.failure = fmt.Errorf("observe: %w", tc.err)
		route := "/screenshot"
		if errors.Is(tc.err, machine.ErrDesktopInputPermissionRequired) {
			route = "/snapshot?includeTree=true"
		}
		response := authenticatedPreviewRequest(s, "GET", base+route, nil)
		checkDesktopHTTPError(t, response, tc)
		if response.Header().Get("X-Desktop-Display-Id") != "" || response.Header().Get("Content-Type") == "image/png" {
			t.Fatalf("%s returned image metadata on denial: %v", route, response.Header())
		}
	}
}

func TestDesktopElementErrorsHTTP(t *testing.T) {
	s := newLocalTestServer(t)
	f := newMockDesktop()
	testDesktopSession(t, s, f)
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{machine.ErrDesktopElementNotFound, 404, "element_not_found"},
		{machine.ErrDesktopElementStale, 409, "element_stale"},
		{machine.ErrDesktopActionUnsupported, 409, "action_unsupported"},
		{machine.ErrDesktopAccessibilityUnavailable, 501, "accessibility_unavailable"},
	} {
		f.failure = fmt.Errorf("wrapped: %w", tc.err)
		response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/desktops/desktop-test/actions", strings.NewReader(`{"kind":"invoke","ref":"e1","mode":"auto"}`))
		if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) {
			t.Fatalf("error response %d %s", response.Code, response.Body)
		}
	}
}

type optionsScreenshotTestDesktop struct {
	*mockDesktopController
	lastOpts machine.DesktopScreenshotOptions
}

func (f *optionsScreenshotTestDesktop) ScreenshotWithOptions(_ context.Context, opts machine.DesktopScreenshotOptions) (machine.DesktopScreenshotResult, error) {
	f.lastOpts = opts
	id := opts.DisplayID
	if id == "" {
		id = "display-1"
	}
	return machine.DesktopScreenshotResult{
		PNG:           []byte("png"),
		Width:         960,
		Height:        540,
		DisplayID:     id,
		DisplayWidth:  3840,
		DisplayHeight: 2160,
		ScaleFactor:   1.5,
		Region:        opts.Region,
	}, nil
}

func TestDesktopScreenshotOptionsHTTP(t *testing.T) {
	s := newLocalTestServer(t)
	f := &optionsScreenshotTestDesktop{mockDesktopController: newMockDesktop()}
	testDesktopSession(t, s, f)
	base := "/v1/machines/local/desktops/desktop-test/screenshot"

	resp := authenticatedPreviewRequest(s, "GET", base+"?displayId=display-2&maxWidth=1920&maxHeight=1080&region=100,200,300,400", nil)
	if resp.Code != 200 {
		t.Fatalf("screenshot options HTTP %d: %s", resp.Code, resp.Body)
	}
	wantOpts := machine.DesktopScreenshotOptions{
		DisplayID: "display-2",
		MaxWidth:  1920,
		MaxHeight: 1080,
		Region:    &v1.DesktopRect{X: 100, Y: 200, Width: 300, Height: 400},
	}
	if !reflect.DeepEqual(f.lastOpts, wantOpts) {
		t.Fatalf("parsed opts %+v, want %+v", f.lastOpts, wantOpts)
	}
	for key, want := range map[string]string{
		"X-Desktop-Width":          "960",
		"X-Desktop-Height":         "540",
		"X-Desktop-Display-Id":     "display-2",
		"X-Desktop-Display-Width":  "3840",
		"X-Desktop-Display-Height": "2160",
		"X-Desktop-Scale-Factor":   "1.5",
		"X-Desktop-Region":         "100,200,300,400",
	} {
		if got := resp.Header().Get(key); got != want {
			t.Fatalf("header %s = %q, want %q", key, got, want)
		}
	}

	for _, bad := range []string{
		"maxWidth=100",
		"maxWidth=4000",
		"maxWidth=abc",
		"maxWidth=640&maxWidth=800",
		"maxHeight=100",
		"maxHeight=3000",
		"region=1,2,3",
		"region=1,2,3,4,5",
		"region=a,2,3,4",
		"region=-1,0,100,100",
		"region=0,0,0,100",
		"region=600,0,500,100",
		"region=0,600,100,500",
		"displayId=a&displayId=b",
	} {
		badResp := authenticatedPreviewRequest(s, "GET", base+"?"+bad, nil)
		if badResp.Code != 400 {
			t.Fatalf("accepted invalid screenshot query %q: %d %s", bad, badResp.Code, badResp.Body)
		}
	}
}
