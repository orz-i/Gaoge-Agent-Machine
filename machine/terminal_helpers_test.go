package machine

import (
	"io"
	"testing"
)

func closeTerminalTestResource(t *testing.T, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil {
		t.Errorf("close terminal test resource: %v", err)
	}
}
