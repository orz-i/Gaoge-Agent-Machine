package management

import (
	"strings"
	"testing"
	"time"
)

func TestDecodeCompatibleStatus(t *testing.T) {
	report, err := Decode(strings.NewReader(`{
      "service": {"state":"running"},
      "local_api": "connected",
      "tunnel": {"state":"disconnected"},
      "last_error": "server detail must not be rendered",
      "last_error_at": "2026-12-10T10:11:12Z"
    }`))
	if err != nil {
		t.Fatal(err)
	}
	if report.Process != "running" || report.LocalAPI != "connected" || report.Tunnel != "disconnected" || !report.HasError {
		t.Fatalf("decoded report = %+v", report)
	}
	if want := time.Date(2026, 12, 10, 10, 11, 12, 0, time.UTC); !report.LastErrorAt.Equal(want) {
		t.Fatalf("last error time = %s, want %s", report.LastErrorAt, want)
	}
}

func TestDecodeRejectsUnsupportedShape(t *testing.T) {
	for _, input := range []string{"", "[]", "{}", `{"tunnel":"new-future-state"}`, `{"last_error":null}`} {
		if _, err := Decode(strings.NewReader(input)); err == nil {
			t.Errorf("Decode(%q) accepted unsupported shape", input)
		}
	}
}
