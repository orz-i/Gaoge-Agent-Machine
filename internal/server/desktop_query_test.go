package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestParseDesktopElementQuery(t *testing.T) {
	for _, test := range []struct {
		name  string
		query url.Values
		valid bool
	}{
		{name: "empty", query: url.Values{}, valid: true},
		{name: "complete", query: url.Values{"windowId": {"main"}, "includeTree": {"1"}, "maxDepth": {"2"}, "maxElements": {"20"}}, valid: true},
		{name: "false tree", query: url.Values{"windowId": {"main"}, "includeTree": {"false"}}, valid: true},
		{name: "duplicate window", query: url.Values{"windowId": {"main", "other"}}},
		{name: "duplicate tree", query: url.Values{"includeTree": {"true", "false"}}},
		{name: "invalid tree", query: url.Values{"windowId": {"main"}, "includeTree": {"yes"}}},
		{name: "duplicate depth", query: url.Values{"windowId": {"main"}, "maxDepth": {"1", "2"}}},
		{name: "invalid depth", query: url.Values{"windowId": {"main"}, "maxDepth": {"deep"}}},
		{name: "invalid elements", query: url.Values{"windowId": {"main"}, "maxElements": {"many"}}},
		{name: "depth limit", query: url.Values{"maxDepth": {"-1"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseDesktopElementQuery(test.query)
			if test.valid && err != nil {
				t.Fatalf("valid query rejected: %v", err)
			}
			if !test.valid && err == nil {
				t.Fatal("invalid query was accepted")
			}
		})
	}
}

func TestSetDesktopScreenshotResultHeaders(t *testing.T) {
	writer := httptest.NewRecorder()
	setDesktopScreenshotResultHeaders(writer, v1.DesktopScreenshotResult{
		DisplayID: "display-1", Width: 1280, Height: 720,
		DisplayWidth: 2560, DisplayHeight: 1440, ScaleFactor: 2,
		Region: &v1.DesktopRect{X: 10, Y: 20, Width: 300, Height: 200},
	})
	header := writer.Header()
	want := map[string]string{
		v1.DesktopDisplayIDHeader: "display-1", v1.DesktopWidthHeader: "1280", v1.DesktopHeightHeader: "720",
		v1.DesktopDisplayWidthHeader: "2560", v1.DesktopDisplayHeightHeader: "1440", v1.DesktopScaleFactorHeader: "2",
		v1.DesktopRegionHeader: "10,20,300,200",
	}
	for name, value := range want {
		if got := header.Get(name); got != value {
			t.Errorf("header %s = %q, want %q", name, got, value)
		}
	}
}

type failedDesktopResponseWriter struct {
	header http.Header
}

func (w *failedDesktopResponseWriter) Header() http.Header { return w.header }
func (*failedDesktopResponseWriter) WriteHeader(int)       {}
func (*failedDesktopResponseWriter) Write([]byte) (int, error) {
	return 0, errors.New("response write failed")
}
