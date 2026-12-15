package machine

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkOperationSingleCommand(b *testing.B) {
	m, workspace := codingMachine(b, map[string]string{"output": strings.Repeat("x", MaxCommandResultOutput)})
	req := OperationRequest{Command: batchOutput(b, filepath.Join(workspace, "output"))}
	w := operationWorker{record: operationRecord{Request: req}}
	ctx := b.Context()
	b.ReportAllocs()
	for b.Loop() {
		out := &limitedOperationWriter{w: io.Discard, left: MaxOperationOutput}
		errOut := &limitedOperationWriter{w: io.Discard, left: MaxOperationOutput}
		result, err := w.runCommands(ctx, m, Streams{Stdout: out, Stderr: errOut})
		if err != nil || result.ExitCode != 0 || out.left != MaxOperationOutput-MaxCommandResultOutput || errOut.left != out.left {
			b.Fatalf("single command: %+v, %v, output remaining %d/%d", result, err, out.left, errOut.left)
		}
	}
}
