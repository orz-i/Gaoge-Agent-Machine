package machine

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkSubmitCompletedOperation(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"Empty", 0},
		{"1MiB", 1 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			req := OperationRequest{Commands: []Command{{Args: []string{"program"}}}, Input: make([]byte, tc.size)}
			store, _, receipt := seedCompletedOperation(b, "done", req)
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				got, err := store.Submit(ctx, "done", req)
				if err != nil || got.State != OperationSucceeded || !got.AcceptedAt.Equal(receipt.AcceptedAt) {
					b.Fatalf("duplicate Submit: %+v, %v", got, err)
				}
			}
		})
	}
}

func BenchmarkOperationSingleCommand(b *testing.B) {
	m, workspace := codingMachine(b, map[string]string{"output": strings.Repeat("x", MaxCommandResultOutput)})
	req := OperationRequest{Commands: []Command{batchOutput(b, filepath.Join(workspace, "output"))}}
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
