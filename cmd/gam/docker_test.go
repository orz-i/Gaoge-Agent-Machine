package main

import (
	"context"
	"io"
	"strings"
	"testing"
)

func TestContainerArgumentValidationBeforeDockerSetup(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"missing command", []string{"run"}, "command required"},
		{"missing path", []string{"ls"}, "workspace path required"},
		{"unexpected argument", []string{"info", "extra"}, "unexpected positional arguments"},
		{"container timeout", []string{"run", "--timeout", "-1s"}, "timeout must be nonnegative"},
		{"operation IDs", []string{"op-query"}, "machine ID and operation ID required"},
		{"operation timeout", []string{"op-query", "--id", "machine", "--operation-id", "operation", "--timeout", "-1s"}, "timeout must be nonnegative"},
		{"operation argument", []string{"op-query", "--id", "machine", "--operation-id", "operation", "extra"}, "unexpected positional arguments"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// An invalid host would fail client setup if validation ran too late.
			args := append([]string{tt.args[0], "--docker-host", "://invalid"}, tt.args[1:]...)
			err := runContainer(context.Background(), args, strings.NewReader(""), io.Discard, io.Discard)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("container error %v, want %q", err, tt.want)
			}
		})
	}
}
