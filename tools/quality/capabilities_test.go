package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCapabilityEvidenceRequiresActualPasses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capabilities.jsonl")
	if err := checkAcceptanceReport(path, []string{"TestDesktopService"}); err == nil {
		t.Fatal("missing capability report passed")
	}
	for _, stream := range []string{
		`{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestOther"}
{"Action":"skip","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestDesktopService"}
`,
		`{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestDesktopService"}
broken report`,
	} {
		if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkAcceptanceReport(path, []string{"TestDesktopService"}); err == nil {
			t.Fatal("missing or damaged capability evidence passed")
		}
	}
	stream := `{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/machine","Test":"TestDockerLifecycle"}
`
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkAcceptanceReport(path, []string{"github.com/orz-i/Gaoge-Agent-Machine/machine/TestDockerLifecycle"}); err != nil {
		t.Fatalf("actual capability pass rejected: %v", err)
	}
}
