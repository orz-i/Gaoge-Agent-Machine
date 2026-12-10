package app

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
)

func writeFixture(t *testing.T, w io.Writer, text string) {
	t.Helper()
	if n, err := io.WriteString(w, text); err != nil || n != len(text) {
		t.Errorf("fixture write = %d/%d bytes, %v", n, len(text), err)
	}
}

func encodeFixture(t *testing.T, w io.Writer, value any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("fixture encode: %v", err)
	}
}

func closeFixture(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Errorf("fixture close: %v", err)
	}
}
